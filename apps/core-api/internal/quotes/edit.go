package quotes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// edit.go — POST /quotes/{id}/edit (issue #122): the analyst's manual
// sell correction. One InTenantTx locks the DRAFT version, substitutes
// original-currency sells, writes version+1 as DRAFT off the same pins
// (snapshot ids, FX rates, inputs), retires the locked version to
// SUPERSEDED and audits quote.edited — the new version is unapproved and
// unsent by construction: no approval stamp, no pdf_storage_key, no
// send job.

// editAmountPattern is LineSellEdit.amount's wire shape — digits plus an
// optional fraction of at most minor-unit precision. The contract pins
// it as a pattern; the handler enforces it because oapi-codegen binds
// without validating.
var editAmountPattern = regexp.MustCompile(`^\d+(\.\d{1,2})?$`)

// editAmountCeiling is the exclusive numeric(14,2) bound on a substituted
// sell — anything at or above cannot persist faithfully, so it is a 422
// rather than a silent clamp.
var editAmountCeiling = decimal.NewFromInt(1_000_000_000_000)

// editNoteMax mirrors EditQuoteRequest.note's maxLength.
const editNoteMax = 2000

// EditQuote implements POST /quotes/{id}/edit (issue #122). The
// middleware chain (Authenticate + ResolveTenant + RequireRole(OWNER,
// PRICING_ANALYST)) has already proven identity, membership and role;
// a missing ctx pair means a mis-mounted route and answers the uniform
// 401 like approve's rule.
func (e *Endpoints) EditQuote(
	ctx context.Context,
	req authapi.EditQuoteRequestObject,
) (authapi.EditQuoteResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	userID, ok2 := platform.UserID(ctx)
	if !ok || !ok2 {
		return editUnauthenticated(), nil
	}
	edits, note, err := parseEdits(req)
	if err != nil {
		return editOutcome{kind: kindEditInvalid}.response(), nil
	}
	out, err := e.edit(ctx, orgID, userID, uuid.UUID(req.ID), edits, note)
	if err != nil {
		return nil, err
	}
	return out.response(), nil
}

// lineEdit is one validated override: the parsed line id and the new
// sell in the line's original currency (decimal — never a float, AGENTS
// rule 5).
type lineEdit struct {
	lineItemID uuid.UUID
	amount     decimal.Decimal
}

// parseEdits validates every format-level rule the tx can trust:
// ≥1 edit, well-formed line ids and amounts, no duplicate line ids, a
// bounded note. Ownership — the id belongs to THIS version — only the
// locked lookup can prove, so it validates inside the transaction.
func parseEdits(req authapi.EditQuoteRequestObject) ([]lineEdit, string, error) {
	if req.Body == nil || len(req.Body.Edits) == 0 {
		return nil, "", errors.New("quotes: edit: at least one edit is required")
	}
	seen := make(map[uuid.UUID]bool, len(req.Body.Edits))
	edits := make([]lineEdit, 0, len(req.Body.Edits))
	for _, raw := range req.Body.Edits {
		lineID, err := uuid.Parse(raw.LineItemID)
		if err != nil {
			return nil, "", fmt.Errorf("quotes: edit: line_item_id %q is not a uuid", raw.LineItemID)
		}
		if seen[lineID] {
			return nil, "", fmt.Errorf("quotes: edit: line_item_id %s is listed twice", lineID)
		}
		seen[lineID] = true
		amount, err := parseEditAmount(raw.Amount)
		if err != nil {
			return nil, "", err
		}
		edits = append(edits, lineEdit{lineItemID: lineID, amount: amount})
	}
	note := ""
	if req.Body.Note != nil {
		note = strings.TrimSpace(*req.Body.Note)
		if len([]rune(note)) > editNoteMax {
			return nil, "", fmt.Errorf("quotes: edit: note exceeds %d characters", editNoteMax)
		}
	}
	return edits, note, nil
}

// parseEditAmount accepts only the contract's decimal-string shape:
// unsigned, at most minor-unit precision, below the numeric(14,2)
// ceiling. NewFromString alone would admit exponents and sub-cent
// fractions — both are 422 here, never rounded.
func parseEditAmount(raw string) (decimal.Decimal, error) {
	if !editAmountPattern.MatchString(raw) {
		return decimal.Zero, fmt.Errorf("quotes: edit: amount %q is not a non-negative minor-unit decimal", raw)
	}
	amount, err := decimal.NewFromString(raw)
	if err != nil {
		return decimal.Zero, fmt.Errorf("quotes: edit: amount %q: %w", raw, err)
	}
	if amount.GreaterThanOrEqual(editAmountCeiling) {
		return decimal.Zero, fmt.Errorf("quotes: edit: amount %q exceeds the numeric(14,2) ceiling", raw)
	}
	return amount, nil
}

// editKind is what the tenant transaction decided; response() maps it
// onto the contract's status codes. kindEditInvalid covers both the
// pre-tx format refusals and an edit naming a line the version does not
// carry.
type editKind int

const (
	kindEdited editKind = iota
	kindEditNotFound
	kindEditSuperseded
	kindEditNotDraft
	kindEditInvalid
)

// editOutcome carries the decision plus the created version's identity
// the 201 body needs.
type editOutcome struct {
	kind        editKind
	newID       uuid.UUID
	quoteNumber string
	version     int
}

// editQuoteRow is the full header slice the new version copies —
// everything pinned at price time rides verbatim; only what the edit
// recomputes changes.
type editQuoteRow struct {
	id          uuid.UUID
	rfqID       uuid.UUID
	status      string
	quoteNumber string
	version     int
	quoteDate   *time.Time
	pricedAt    *time.Time
	inputsHash  *string
	offerID     *uuid.UUID
	cifBRL      decimal.NullDecimal
	margin      decimal.Decimal
	fxJSON      []byte
	confidence  decimal.Decimal
	pricingJSON []byte
	approvedAt  *time.Time
	createdAt   time.Time
}

// editLineItem is one quote_line_items row the new version copies; its
// sell_amount_brl and flags are the only fields the edit substitutes —
// both come from the repriced engine line, so neither is carried here.
type editLineItem struct {
	id         uuid.UUID
	category   string
	desc       string
	sourceType string
	tariffID   *uuid.UUID
	snapshotID *uuid.UUID
	offerID    *uuid.UUID
	currency   string
	origAmount decimal.Decimal
	fxRate     decimal.Decimal
	costBRL    decimal.Decimal
	confidence decimal.Decimal
}

// edit runs the whole Edit contract inside one InTenantTx: lock →
// refuse → resolve line ids → recompute → new version + lines →
// supersede → audit. Nothing enqueues — an edit never approves or sends.
func (e *Endpoints) edit(
	ctx context.Context,
	orgID, userID, quoteID uuid.UUID,
	edits []lineEdit,
	note string,
) (editOutcome, error) {
	var out editOutcome
	err := e.runner.InTenantTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		q, found, err := lockEditQuote(ctx, tx, quoteID)
		if err != nil {
			return fmt.Errorf("quotes: edit: lock %s: %w", quoteID, err)
		}
		if !found {
			out = editOutcome{kind: kindEditNotFound}
			return nil
		}
		switch {
		case q.status == statusSuperseded:
			out = editOutcome{kind: kindEditSuperseded}
			return nil
		case q.status != statusDraft || q.approvedAt != nil:
			// REJECTED/APPROVED_SENT are retired statuses; an approved
			// DRAFT is spoken for by the send worker. Only the live
			// unapproved draft is editable.
			out = editOutcome{kind: kindEditNotDraft}
			return nil
		}
		lines, err := loadEditLines(ctx, tx, quoteID)
		if err != nil {
			return fmt.Errorf("quotes: edit: lines on %s: %w", quoteID, err)
		}
		byID := make(map[uuid.UUID]int, len(lines))
		for i, l := range lines {
			byID[l.id] = i
		}
		sellEdits := make(map[int]decimal.Decimal, len(edits))
		auditLines := make([]map[string]any, 0, len(edits))
		var stored pricing.Output
		if err := json.Unmarshal(q.pricingJSON, &stored); err != nil {
			return fmt.Errorf("quotes: edit: pricing_result_json on %s: %w", quoteID, err)
		}
		if len(stored.Lines) != len(lines) {
			return fmt.Errorf("quotes: edit: %s carries %d stored lines but %d line rows", quoteID, len(stored.Lines), len(lines))
		}
		for _, ed := range edits {
			i, ok := byID[ed.lineItemID]
			if !ok {
				out = editOutcome{kind: kindEditInvalid}
				return nil
			}
			sellEdits[i] = ed.amount
			auditLines = append(auditLines, map[string]any{
				"line_item_id": ed.lineItemID.String(),
				"sort_order":   i,
				"currency":     lines[i].currency,
				"sell_before":  stored.Lines[i].SellOriginal.String(),
				"sell_after":   ed.amount.String(),
			})
		}
		pricedAt := time.Time{}
		if q.pricedAt != nil {
			pricedAt = *q.pricedAt
		}
		repriced, err := stored.ApplySellEdits(sellEdits, pricedAt)
		if err != nil {
			return fmt.Errorf("quotes: edit: reprice %s: %w", quoteID, err)
		}
		return e.editStamp(ctx, tx, orgID, userID, q, lines, repriced, auditLines, note, &out)
	})
	return out, err
}

// lockEditQuote SELECTs the full header FOR UPDATE — RLS scopes the
// lookup so an unknown or other-tenant id is the same found=false.
func lockEditQuote(ctx context.Context, tx pgx.Tx, quoteID uuid.UUID) (editQuoteRow, bool, error) {
	var q editQuoteRow
	err := tx.QueryRow(ctx, `
		SELECT id, rfq_id, status::text, quote_number, version,
		       quote_date, priced_at, inputs_hash, carrier_offer_id,
		       cargo_cif_brl, target_margin,
		       fx_rates_applied_json, overall_confidence, pricing_result_json,
		       approved_at, created_at
		FROM app.quotes WHERE id = $1 FOR UPDATE`, quoteID).
		Scan(&q.id, &q.rfqID, &q.status, &q.quoteNumber, &q.version,
			&q.quoteDate, &q.pricedAt, &q.inputsHash, &q.offerID,
			&q.cifBRL, &q.margin,
			&q.fxJSON, &q.confidence, &q.pricingJSON,
			&q.approvedAt, &q.createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return editQuoteRow{}, false, nil
	}
	return q, err == nil, err
}

// loadEditLines reads the version's line items in sort_order — the same
// order pricing_result_json.lines holds, so index i of one is line i of
// the other (insertQuoteLines writes sort_order off that index).
func loadEditLines(ctx context.Context, tx pgx.Tx, quoteID uuid.UUID) ([]editLineItem, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, category::text, description, source_type::text,
		       private_tariff_id, public_snapshot_id, carrier_offer_id,
		       original_currency, original_amount, fx_rate_used,
		       cost_amount_brl, line_confidence
		FROM app.quote_line_items
		WHERE quote_id = $1 ORDER BY sort_order`, quoteID)
	if err != nil {
		return nil, err
	}
	lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (editLineItem, error) {
		var l editLineItem
		err := row.Scan(&l.id, &l.category, &l.desc, &l.sourceType,
			&l.tariffID, &l.snapshotID, &l.offerID,
			&l.currency, &l.origAmount, &l.fxRate,
			&l.costBRL, &l.confidence)
		return l, err
	})
	if err != nil {
		return nil, err
	}
	return lines, nil
}

// editStamp is the commit sequence: the version+1 DRAFT row (fresh
// number, every pin copied, recomputed totals), the copied line items
// with substituted sells, the old version's supersede and the
// quote.edited audit — one commit.
func (e *Endpoints) editStamp(
	ctx context.Context,
	tx pgx.Tx,
	orgID, userID uuid.UUID,
	q editQuoteRow,
	oldLines []editLineItem,
	repriced pricing.Output,
	auditLines []map[string]any,
	note string,
	out *editOutcome,
) error {
	pricingJSON, err := repricedResultJSON(q.pricingJSON, repriced)
	if err != nil {
		return fmt.Errorf("quotes: edit: pricing_result_json: %w", err)
	}
	version, err := nextEditVersion(ctx, tx, q.rfqID)
	if err != nil {
		return fmt.Errorf("quotes: edit: version: %w", err)
	}
	number, err := jobs.NextQuoteNumber(ctx, tx, orgID, editNumberYear(q))
	if err != nil {
		return fmt.Errorf("quotes: edit: %w", err)
	}
	var newID uuid.UUID
	err = tx.QueryRow(ctx, `
		INSERT INTO app.quotes
			(organization_id, rfq_id, quote_number, version, status,
			 quote_date, priced_at, inputs_hash, carrier_offer_id, cargo_cif_brl,
			 total_cost_brl, target_margin, final_price_brl, fx_rates_applied_json,
			 overall_confidence, pricing_result_json)
		VALUES ($1,$2,$3,$4,'DRAFT',$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)
		RETURNING id`,
		orgID, q.rfqID, number, version,
		q.quoteDate, q.pricedAt, q.inputsHash, q.offerID, q.cifBRL,
		repriced.TotalCostBRL, q.margin, repriced.FinalPriceBRL, q.fxJSON,
		q.confidence, pricingJSON).Scan(&newID)
	if err != nil {
		return fmt.Errorf("quotes: edit: insert version: %w", err)
	}
	if err := insertEditedLines(ctx, tx, orgID, newID, oldLines, repriced.Lines); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE app.quotes SET status = 'SUPERSEDED', updated_at = now()
		WHERE id = $1`, q.id); err != nil {
		return fmt.Errorf("quotes: edit: supersede %s: %w", q.id, err)
	}
	meta := map[string]any{
		"quote_number":            number,
		"version":                 version,
		"superseded_quote_id":     q.id.String(),
		"superseded_quote_number": q.quoteNumber,
		"superseded_version":      q.version,
		"lines":                   auditLines,
	}
	if note != "" {
		meta["note"] = note
	}
	if err := audit(ctx, tx, orgID, &userID, "quote.edited", newID, meta); err != nil {
		return err
	}
	*out = editOutcome{
		kind:        kindEdited,
		newID:       newID,
		quoteNumber: number,
		version:     version,
	}
	return nil
}

// nextEditVersion is max(existing versions for the RFQ) + 1 — the same
// version-allocating rule recalculation uses (rule 9); the locked draft
// is normally the max, but max()+1 keeps the insert unique even under
// drift.
func nextEditVersion(ctx context.Context, tx pgx.Tx, rfqID uuid.UUID) (int, error) {
	var v int
	err := tx.QueryRow(ctx,
		`SELECT coalesce(max(version),0)+1 FROM app.quotes WHERE rfq_id = $1`, rfqID).Scan(&v)
	return v, err
}

// editNumberYear picks the year a new version's number embeds — the
// pricing instant first (what the engine numbered off), then the quote
// date, then the row's own creation stamp as the always-present
// fallback. Never a wall clock: the version must be reproducible.
func editNumberYear(q editQuoteRow) int {
	if q.pricedAt != nil {
		return q.pricedAt.Year()
	}
	if q.quoteDate != nil {
		return q.quoteDate.Year()
	}
	return q.createdAt.Year()
}

// insertEditedLines copies the locked version's rows onto the new
// version — every pin and cost verbatim, sell_amount_brl and flags from
// the repriced engine lines (MANUAL_EDIT marks the substituted ones).
func insertEditedLines(
	ctx context.Context,
	tx pgx.Tx,
	org, quoteID uuid.UUID,
	oldLines []editLineItem,
	lines []pricing.Line,
) error {
	for i, old := range oldLines {
		flags, err := json.Marshal(lines[i].Flags)
		if err != nil {
			return fmt.Errorf("quotes: edit: flags on line %d: %w", i, err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO app.quote_line_items
				(organization_id, quote_id, sort_order, category, description,
				 source_type, private_tariff_id, public_snapshot_id, carrier_offer_id,
				 original_currency, original_amount, fx_rate_used,
				 cost_amount_brl, sell_amount_brl, line_confidence, flags)
			VALUES ($1,$2,$3,$4::app.quote_line_category,$5,$6::app.line_source_type,
			        $7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
			org, quoteID, i, old.category, old.desc,
			old.sourceType, old.tariffID, old.snapshotID, old.offerID,
			old.currency, old.origAmount, old.fxRate,
			old.costBRL, lines[i].SellBRL, old.confidence, flags); err != nil {
			return fmt.Errorf("quotes: edit: insert line %d: %w", i, err)
		}
	}
	return nil
}

// repricedResultJSON re-serializes the recomputed output and re-attaches
// the stored blob's fallback_reason — the envelope key pricingResultJSON
// adds outside the engine struct, which an Output round-trip would drop
// (spec S3b: it is always present, null or reason).
func repricedResultJSON(stored []byte, repriced pricing.Output) ([]byte, error) {
	raw, err := repriced.CanonicalJSON()
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	// A stored blob that fails to unmarshal is already corrupt; treat it
	// like any decode error elsewhere and fail loudly rather than
	// silently dropping the fallback.
	if err := json.Unmarshal(stored, &doc); err != nil {
		return nil, err
	}
	fallback := doc["fallback_reason"]
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	doc["fallback_reason"] = fallback
	return json.Marshal(doc)
}

// response maps the decision onto the contract's status codes.
func (o editOutcome) response() authapi.EditQuoteResponseObject {
	switch o.kind {
	case kindEdited:
		return authapi.EditQuote201JSONResponse{
			ID:          o.newID.String(),
			QuoteNumber: o.quoteNumber,
			Version:     o.version,
			Status:      authapi.DRAFT,
		}
	case kindEditNotFound:
		return authapi.EditQuote404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}
	case kindEditSuperseded:
		return authapi.EditQuote409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeQuoteSuperseded)),
		}
	case kindEditNotDraft:
		return authapi.EditQuote409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeQuoteNotDraft)),
		}
	case kindEditInvalid:
		return authapi.EditQuote422JSONResponse{
			UnprocessableEntityJSONResponse: authapi.UnprocessableEntityJSONResponse(authapi.NewError(authapi.ErrorCodeValidationFailed)),
		}
	}
	return authapi.EditQuote500JSONResponse{
		InternalErrorJSONResponse: authapi.InternalErrorJSONResponse(authapi.NewError(authapi.ErrorCodeInternal)),
	}
}

// editUnauthenticated is the fail-closed answer for a mis-mounted route —
// the same body the middleware emits for a bad token.
func editUnauthenticated() authapi.EditQuoteResponseObject {
	return authapi.EditQuote401JSONResponse{
		UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
	}
}
