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
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// edit.go — POST /quotes/{id}/edit (issue #122): the analyst's manual
// sell correction. One InTenantTx locks the DRAFT version, substitutes
// canonical USD sells, writes version+1 as DRAFT off the same pins
// (snapshot ids, FX rates, inputs), retires the locked version to
// SUPERSEDED and audits quote.edited — the new version is unapproved and
// unsent by construction: no approval stamp, no pdf_storage_key, no
// send job. Envelope v1 is immutable history and is refused by the
// pricing engine's typed legacy-envelope error.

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
	out, err := e.edit(ctx, orgID, userID, platform.CorrelationUUID(ctx), uuid.UUID(req.ID), edits, note)
	if err != nil {
		return nil, err
	}
	return out.response(), nil
}

// lineEdit is one validated override: the parsed line id and the new
// canonical USD sell (decimal — never a float, AGENTS rule 5). The
// line's original currency is kept only as audit provenance.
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
	// kindEditLegacyEnvelope is the envelope v1 refusal. It answers the
	// same 422 validation_failed code as kindEditInvalid (the error enum
	// lives in packages/contracts and is not extended here) but carries
	// its own message so the UI can offer "reprocess" instead of "fix the
	// amount". Existing v1 drafts can no longer be edited.
	kindEditLegacyEnvelope
)

// editLegacyEnvelopeMessage is the contextual copy for kindEditLegacyEnvelope.
const editLegacyEnvelopeMessage = "this quote was priced under the legacy envelope and cannot be edited — reprocess the RFQ to create a USD-canonical version"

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
	cifUSD      decimal.NullDecimal
	margin      decimal.Decimal
	fxJSON      []byte
	confidence  decimal.Decimal
	pricingJSON []byte
	approvedAt  *time.Time
	createdAt   time.Time
}

// editLineItem is one quote_line_items row the new version copies; its
// sell amounts and flags are the only fields the edit substitutes —
// they come from the repriced engine line, so neither is carried here.
// Costs are carried as row provenance and checked against the canonical
// envelope before they are copied.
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
	costUSD    decimal.NullDecimal
	confidence decimal.Decimal
}

// edit runs the whole Edit contract inside one InTenantTx: lock →
// refuse → resolve line ids → recompute → new version + lines →
// supersede → audit → stage the replacement's render — an edit never
// approves or sends, but the new version must not sit unrendered
// forever or the approve gate could never open for it.
func (e *Endpoints) edit(
	ctx context.Context,
	orgID, userID, correlationID, quoteID uuid.UUID,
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
			// Audit key rename (USD-canonical edit): quote.edited line
			// metadata used currency/sell_before/sell_after; it now carries
			// original_currency/original_amount/sell_before_usd/
			// sell_after_usd. Audit rows written before this change keep the
			// old keys, so consumers must accept both shapes.
			auditLines = append(auditLines, map[string]any{
				"line_item_id":      ed.lineItemID.String(),
				"sort_order":        i,
				"original_currency": lines[i].currency,
				"original_amount":   lines[i].origAmount.String(),
				"sell_before_usd":   stored.Lines[i].SellUSD.String(),
				"sell_after_usd":    ed.amount.String(),
			})
		}
		pricedAt := time.Time{}
		if q.pricedAt != nil {
			pricedAt = *q.pricedAt
		}
		repriced, err := stored.ApplySellEdits(sellEdits, pricedAt)
		if errors.Is(err, pricing.ErrLegacyEnvelopeEdit) {
			// Envelope v1 versions are immutable history under the USD
			// contract. The endpoint maps the engine's typed refusal to the
			// contract's validation_failed 422 with its own message so L4
			// can render it as a user-correctable state ("reprocess")
			// instead of a server failure or a bad-amount error.
			out = editOutcome{kind: kindEditLegacyEnvelope}
			return nil
		}
		if err != nil {
			return fmt.Errorf("quotes: edit: reprice %s: %w", quoteID, err)
		}
		return e.editStamp(ctx, tx, orgID, userID, correlationID, q, lines, repriced, auditLines, note, &out)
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
		       cargo_cif_brl, cargo_cif_usd, target_margin,
		       fx_rates_applied_json, overall_confidence, pricing_result_json,
		       approved_at, created_at
		FROM app.quotes WHERE id = $1 FOR UPDATE`, quoteID).
		Scan(&q.id, &q.rfqID, &q.status, &q.quoteNumber, &q.version,
			&q.quoteDate, &q.pricedAt, &q.inputsHash, &q.offerID,
			&q.cifBRL, &q.cifUSD, &q.margin,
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
		       cost_amount_brl, cost_amount_usd, line_confidence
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
			&l.costBRL, &l.costUSD, &l.confidence)
		return l, err
	})
	if err != nil {
		return nil, err
	}
	return lines, nil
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
	case kindEditLegacyEnvelope:
		body := authapi.NewError(authapi.ErrorCodeValidationFailed)
		body.Message = editLegacyEnvelopeMessage
		return authapi.EditQuote422JSONResponse{
			UnprocessableEntityJSONResponse: authapi.UnprocessableEntityJSONResponse(body),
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
