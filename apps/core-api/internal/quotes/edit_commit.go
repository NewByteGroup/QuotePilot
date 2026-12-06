package quotes

// edit_commit.go is the write path of POST /quotes/{id}/edit (issue
// #122): everything that commits inside the tenant transaction — the
// version+1 insert, the copied lines, the supersede, the audit row and
// the staged render — split from edit.go's read and decision path.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// editStamp is the commit sequence: the version+1 DRAFT row (fresh
// number, every pin copied, recomputed totals), the copied line items
// with substituted sells, the old version's supersede and the
// quote.edited audit — one commit.
func (e *Endpoints) editStamp(
	ctx context.Context,
	tx pgx.Tx,
	orgID, userID, correlationID uuid.UUID,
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
			 cargo_cif_usd, total_cost_brl, total_cost_usd, target_margin,
			 final_price_brl, final_price_usd, fx_rates_applied_json,
			 overall_confidence, pricing_result_json)
		VALUES ($1,$2,$3,$4,'DRAFT',$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
		RETURNING id`,
		orgID, q.rfqID, number, version,
		q.quoteDate, q.pricedAt, q.inputsHash, q.offerID, q.cifBRL, q.cifUSD,
		repriced.TotalCostBRL, repriced.TotalCostUSD, q.margin,
		repriced.FinalPriceBRL, repriced.FinalPriceUSD, q.fxJSON,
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
	if e.inserter == nil {
		return errors.New("quotes: edit: job inserter not configured")
	}
	if _, err := e.inserter.InsertTx(ctx, tx, jobs.RenderArgs{
		OrganizationID: orgID,
		CorrelationID:  correlationID,
		RfqID:          q.rfqID,
		QuoteID:        newID,
	}, nil); err != nil {
		return fmt.Errorf("quotes: edit: enqueue rfq_render %s: %w", newID, err)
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
// version — every pin and cost verbatim, sell amounts and flags from the
// repriced engine lines (MANUAL_EDIT marks the substituted ones). The
// row's cost_amount_usd is read as dual-write provenance and must agree
// with the canonical envelope; drift fails the edit rather than copying
// two different truths into the new version.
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
		if !old.costUSD.Valid {
			return fmt.Errorf("quotes: edit: line %d has no cost_amount_usd", i)
		}
		if !old.costUSD.Decimal.Equal(lines[i].CostUSD) {
			return fmt.Errorf("quotes: edit: line %d cost_amount_usd drifted from the envelope", i)
		}
		// fx_rate_used is copied verbatim from the v2 source row: it is the
		// pivot-combined USD per source unit (6 dp), unlike v1 rows where
		// the column holds BRL per source unit. Provenance only; never an
		// input to pricing (see persistedLineFXRate in internal/jobs).
		if _, err := tx.Exec(ctx, `
			INSERT INTO app.quote_line_items
				(organization_id, quote_id, sort_order, category, description,
				 source_type, private_tariff_id, public_snapshot_id, carrier_offer_id,
				 original_currency, original_amount, fx_rate_used,
				 cost_amount_brl, cost_amount_usd, sell_amount_brl, sell_amount_usd,
				 line_confidence, flags)
			VALUES ($1,$2,$3,$4::app.quote_line_category,$5,$6::app.line_source_type,
			        $7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
			org, quoteID, i, old.category, old.desc,
			old.sourceType, old.tariffID, old.snapshotID, old.offerID,
			old.currency, old.origAmount, old.fxRate,
			old.costBRL, lines[i].CostUSD, lines[i].SellBRL, lines[i].SellUSD,
			old.confidence, flags); err != nil {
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
