package webapi

// GET /v1/quotes/{quoteId} — the split-screen audit: the inbox item, the
// original email with extracted spans highlighted, the extraction list
// and the price composition, all off one InTenantReadTx snapshot.
import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// detailRow is the rfq_requests slice the audit page reads — the
// inboxRow's fields plus the email bodies and sender the list never needs.
type detailRow struct {
	inboxRow
	customerEmail string
	rawText       *string
	rawHTML       *string
}

// quoteRow is the latest version's audit slice: its id — the approve
// path's parameter — the margin triplet the composition reports and the
// pinned engine output the sections/fx come from. version, status,
// approvedAt, sentMessageID and pdfKey feed the approval block (issue
// #120): the version handle, the readiness decision and the send state.
type quoteRow struct {
	id            uuid.UUID
	version       int
	status        string
	approvedAt    *time.Time
	sentMessageID *string
	pdfKey        *string
	targetMargin  decimal.Decimal
	totalCost     decimal.Decimal
	finalPrice    decimal.Decimal
	overallConf   decimal.Decimal
	pricingJSON   []byte
}

// recalcFxThresholdPercent is a display placeholder until the pricing
// policy owns a real recalculation threshold — the contract field exists
// so the client stops depending on a mock constant.
const recalcFxThresholdPercent = "5.0"

// GetQuoteDetail implements the audit read. quoteId is the RFQ's id (the
// inbox item id, stable across quote versions); RLS makes an unknown or
// other-tenant id the same empty set, mapped to the uniform 404 like
// ResolveTenant's own rule.
func (e *Endpoints) GetQuoteDetail(ctx context.Context, req authapi.GetQuoteDetailRequestObject) (authapi.GetQuoteDetailResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetQuoteDetail401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var detail *authapi.QuoteDetail
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		d, found, err := e.quoteDetail(ctx, tx, uuid.UUID(req.QuoteID))
		if err != nil {
			return err
		}
		if found {
			detail = &d
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if detail == nil {
		return authapi.GetQuoteDetail404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}, nil
	}
	return authapi.GetQuoteDetail200JSONResponse(*detail), nil
}

// quoteDetail runs the page's four reads — RFQ row, latest quote,
// attachments, the org's inbound alias and the validity rule — then folds
// them into the contract shape.
func (e *Endpoints) quoteDetail(ctx context.Context, tx pgx.Tx, rfqID uuid.UUID) (authapi.QuoteDetail, bool, error) {
	rfq, found, err := loadDetailRfq(ctx, tx, rfqID)
	if err != nil || !found {
		return authapi.QuoteDetail{}, found, err
	}
	quote, hasQuote, err := loadLatestQuote(ctx, tx, rfqID)
	if err != nil {
		return authapi.QuoteDetail{}, false, err
	}
	var pricingOut pricing.Output
	pricingFound := false
	if hasQuote {
		// A versioned quote always carries its output envelope — a NULL
		// blob is contract drift (approve.go's negativeMargin rules the
		// same), so it errors rather than quietly reporting null pricing
		// and an unverifiable margin.
		if len(quote.pricingJSON) == 0 {
			return authapi.QuoteDetail{}, false, fmt.Errorf("webapi: detail: pricing_result_json on %s is NULL", rfqID)
		}
		pricingOut, err = decodePricing(quote.pricingJSON)
		if err != nil {
			return authapi.QuoteDetail{}, false, fmt.Errorf("webapi: detail: pricing on %s: %w", rfqID, err)
		}
		pricingFound = true
	}
	d := authapi.QuoteDetail{}
	if d.Approval, err = approvalFor(ctx, tx, rfq, quote, hasQuote, pricingOut); err != nil {
		return authapi.QuoteDetail{}, false, err
	}
	if d.Quote, err = mapDetailQuote(rfq, quote, e.now()); err != nil {
		return authapi.QuoteDetail{}, false, err
	}
	if d.Email, err = emailFor(ctx, tx, rfq); err != nil {
		return authapi.QuoteDetail{}, false, err
	}
	if d.Extraction, err = extractionList(rfq.extraction); err != nil {
		return authapi.QuoteDetail{}, false, fmt.Errorf("webapi: detail: extraction on %s: %w", rfqID, err)
	}
	if pricingFound {
		comp, err := e.priceComposition(ctx, tx, quote, pricingOut)
		if err != nil {
			return authapi.QuoteDetail{}, false, err
		}
		d.Pricing = &comp
	}
	return d, true, nil
}

// loadDetailRfq reads the audit slice off the inbox's own base set — an
// ignored or non-RFQ row is the same miss an unknown id is, consistent
// with its invisibility in the list.
func loadDetailRfq(ctx context.Context, tx pgx.Tx, rfqID uuid.UUID) (detailRow, bool, error) {
	var r detailRow
	err := tx.QueryRow(ctx, `
		SELECT id, rfq_number, coalesce(customer_name, customer_email), subject,
		       status::text, received_at, extracted_payload_json, extraction_confidence,
		       customer_email, raw_text_body, raw_html_body
		FROM app.rfq_requests
		WHERE id = $1 AND kind = 'RFQ' AND status <> 'IGNORED'`, rfqID).
		Scan(&r.id, &r.rfqNumber, &r.customerName, &r.subject,
			&r.status, &r.receivedAt, &r.extraction, &r.confidence,
			&r.customerEmail, &r.rawText, &r.rawHTML)
	if errors.Is(err, pgx.ErrNoRows) {
		return detailRow{}, false, nil
	}
	if err != nil {
		return detailRow{}, false, fmt.Errorf("webapi: detail: rfq %s: %w", rfqID, err)
	}
	return r, true, nil
}

// loadLatestQuote reads the newest version — the one the audit displays;
// SUPERSEDED predecessors stay reproducible history, not the current
// answer. found=false means the RFQ is still pre-pricing. The approval
// columns ride the same row: no second read for the action block.
func loadLatestQuote(ctx context.Context, tx pgx.Tx, rfqID uuid.UUID) (quoteRow, bool, error) {
	var q quoteRow
	err := tx.QueryRow(ctx, `
		SELECT id, version, status::text, approved_at, sent_outbound_message_id,
		       pdf_storage_key, target_margin, total_cost_brl, final_price_brl,
		       overall_confidence, pricing_result_json
		FROM app.quotes
		WHERE rfq_id = $1
		ORDER BY version DESC LIMIT 1`, rfqID).
		Scan(&q.id, &q.version, &q.status, &q.approvedAt, &q.sentMessageID,
			&q.pdfKey, &q.targetMargin, &q.totalCost, &q.finalPrice, &q.overallConf, &q.pricingJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return quoteRow{}, false, nil
	}
	if err != nil {
		return quoteRow{}, false, fmt.Errorf("webapi: detail: quote on %s: %w", rfqID, err)
	}
	return q, true, nil
}

// mapDetailQuote reuses the list's InboxQuote mapping with the latest
// version's id and pricing blob — the detail's quote member must match
// the row the inbox emitted. quote.id is uuid.Nil when the RFQ has no
// version yet, leaving the contract's null.
func mapDetailQuote(rfq detailRow, quote quoteRow, now time.Time) (authapi.InboxQuote, error) {
	row := rfq.inboxRow
	row.pricingJSON = quote.pricingJSON
	if quote.id != uuid.Nil {
		row.quoteVersionID = &quote.id
	}
	return mapInboxQuote(row, now)
}

// emailFor assembles the contract's email block: sender/received off the
// RFQ, recipient off the org's registry row (the alias the inbound
// resolver matched), paragraphs with evidence highlights, attachments off
// rfq_attachments.
func emailFor(ctx context.Context, tx pgx.Tx, rfq detailRow) (authapi.QuoteEmail, error) {
	org, found, err := platform.NewStore(tx).GetCurrentOrganization(ctx)
	if err != nil {
		return authapi.QuoteEmail{}, fmt.Errorf("webapi: detail: org row: %w", err)
	}
	if !found {
		return authapi.QuoteEmail{}, fmt.Errorf("webapi: detail: org absent inside tenant tx for rfq %s", rfq.id)
	}
	var fields extractionFields
	if len(rfq.extraction) > 0 {
		if fields, err = decodeExtraction(rfq.extraction); err != nil {
			return authapi.QuoteEmail{}, fmt.Errorf("decode extraction fields: %w", err)
		}
	}
	atts, err := emailAttachments(ctx, tx, rfq.id)
	if err != nil {
		return authapi.QuoteEmail{}, err
	}
	return authapi.QuoteEmail{
		From:        openapi_types.Email(rfq.customerEmail),
		To:          openapi_types.Email(org.InboundEmailAlias),
		ReceivedAt:  rfq.receivedAt,
		Paragraphs:  paragraphs(emailBody(rfq), bodySpans(fields)),
		Attachments: atts,
	}, nil
}

// emailBody picks the body the audit renders: the plain-text part when
// the sender supplied one, else the HTML part reduced by
// platform.HTMLToText — mail that arrives HTML-only must not render as an
// empty paragraph list.
func emailBody(rfq detailRow) *string {
	if rfq.rawText != nil && *rfq.rawText != "" {
		return rfq.rawText
	}
	if rfq.rawHTML == nil {
		return nil
	}
	text := platform.HTMLToText(*rfq.rawHTML)
	return &text
}

// emailAttachments lists the RFQ's stored attachments — metadata only;
// the bytes stay in object storage, fetched per attachment through GET
// /v1/rfqs/{rfqId}/attachments/{attachmentId}/content whose id half the
// row carries here.
func emailAttachments(ctx context.Context, tx pgx.Tx, rfqID uuid.UUID) ([]authapi.EmailAttachment, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, filename, mime_type, coalesce(size_bytes, 0)
		FROM app.rfq_attachments WHERE rfq_id = $1
		ORDER BY created_at, id`, rfqID)
	if err != nil {
		return nil, fmt.Errorf("webapi: detail: attachments on %s: %w", rfqID, err)
	}
	defer rows.Close()
	out := []authapi.EmailAttachment{}
	for rows.Next() {
		var a authapi.EmailAttachment
		if err := rows.Scan(&a.ID, &a.FileName, &a.MimeType, &a.SizeBytes); err != nil {
			return nil, fmt.Errorf("webapi: detail: attachment scan: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("webapi: detail: attachment rows: %w", err)
	}
	return out, nil
}

// extractionList renders the fields map as the audit's field rows —
// sorted keys so the response is deterministic, label humanized off the
// snake_case key. An absent payload is an empty, never null, list.
func extractionList(raw []byte) ([]authapi.ExtractedField, error) {
	out := []authapi.ExtractedField{}
	if len(raw) == 0 {
		return out, nil
	}
	fields, err := decodeExtraction(raw)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fv := fields[k]
		out = append(out, authapi.ExtractedField{
			Label:    humanizeField(k),
			Value:    fv.Value,
			Inferred: fv.Inferred,
		})
	}
	return out, nil
}

// priceComposition folds the quote row and the pinned output into the
// contract block. Money rides as decimal strings straight off the engine
// output — nothing re-rounds here.
func (e *Endpoints) priceComposition(ctx context.Context, tx pgx.Tx, q quoteRow, out pricing.Output) (authapi.PriceComposition, error) {
	lineIDs, err := loadLineItemIDs(ctx, tx, q.id)
	if err != nil {
		return authapi.PriceComposition{}, err
	}
	comp := authapi.PriceComposition{
		Sections:                 priceSections(out, lineIDs),
		TotalCost:                authapi.Money{Amount: q.totalCost.String(), Currency: "BRL"},
		MarginPercent:            q.targetMargin.Mul(decimal.NewFromInt(100)).StringFixed(2),
		Margin:                   authapi.Money{Amount: q.finalPrice.Sub(q.totalCost).String(), Currency: "BRL"},
		ConfidencePercent:        int(q.overallConf.Mul(decimal.NewFromInt(100)).Round(0).IntPart()),
		Fx:                       appliedFx(out),
		UsdDisplay:               usdDisplayFor(out.QuoteUSDDisplay()),
		RecalcFxThresholdPercent: recalcFxThresholdPercent,
	}
	if total, currency, ok := sellTotal(out.Groups); ok {
		comp.ProposalTotal = authapi.Money{Amount: total.String(), Currency: currency}
	} else {
		// A priced quote with no groups has no customer currency to name —
		// the BRL figure is the honest total then.
		comp.ProposalTotal = authapi.Money{Amount: q.finalPrice.String(), Currency: "BRL"}
	}
	if err := e.fillValidity(ctx, tx, &comp); err != nil {
		return comp, err
	}
	return comp, nil
}

// fillValidity stamps validityHours off the org's catch-all
// pricing_rules row (quote_validity_days × 24); the 7-day column default
// is the fallback when no 'ALL' rule exists.
func (e *Endpoints) fillValidity(ctx context.Context, tx pgx.Tx, comp *authapi.PriceComposition) error {
	return tx.QueryRow(ctx, `
		SELECT coalesce(max(quote_validity_days), 7) * 24
		FROM app.pricing_rules
		WHERE modal = 'ALL' AND origin_locode IS NULL AND dest_locode IS NULL`).
		Scan(&comp.ValidityHours)
}

// priceSectionTitles is the PT-BR title the mock's audit view shows per
// payload group — the enum values stay English in the contract data.
var priceSectionTitles = map[pricing.PayloadGroup]string{
	pricing.GroupInternationalFreight: "Frete internacional",
	pricing.GroupLocalFees:            "Taxas locais",
	pricing.GroupServiceTaxes:         "Serviços e impostos",
}

// loadLineItemIDs reads the persisted line rows of one quote version in
// sort order — the ids POST /quotes/{id}/edit takes. Index i of the
// result is line i of the pricing output; the two lists are written
// together, so a length mismatch is contract drift and leaves the ids
// null rather than mislabeling a line.
func loadLineItemIDs(ctx context.Context, tx pgx.Tx, quoteID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := tx.Query(ctx, `
		SELECT id FROM app.quote_line_items WHERE quote_id = $1 ORDER BY sort_order`, quoteID)
	if err != nil {
		return nil, fmt.Errorf("webapi: detail: line items on %s: %w", quoteID, err)
	}
	ids := []uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("webapi: detail: scan line item on %s: %w", quoteID, err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	return ids, rows.Err()
}

// priceSections emits one section per distinct payload group in engine
// order: out.Groups is a per-(group, currency) total, so a group priced
// in several currencies appears once and its lines sit in the same
// section — each PriceItem.Amount carries its own Currency. The
// description labels, the charge code details, and each line's
// original-currency sell are the items. lineIDs carries the persisted
// line ids for the same version — each item's edit handle (issue #122).
func priceSections(out pricing.Output, lineIDs []uuid.UUID) []authapi.PriceSection {
	display := out.QuoteUSDDisplay()
	sections := make([]authapi.PriceSection, 0, len(out.Groups))
	seen := make(map[pricing.PayloadGroup]bool, len(out.Groups))
	for _, g := range out.Groups {
		if seen[g.Group] {
			continue
		}
		seen[g.Group] = true
		title, ok := priceSectionTitles[g.Group]
		if !ok {
			title = humanizeField(strings.ToLower(string(g.Group)))
		}
		sections = append(sections, authapi.PriceSection{
			Title: title,
			Items: priceItems(out.Lines, g.Group, display, lineIDs),
		})
	}
	return sections
}

// priceItems filters the lines of one group into contract items. inferred
// is always false — engine lines are computed, never assumed; the
// extraction list carries the inference flags.
func priceItems(lines []pricing.Line, group pricing.PayloadGroup, display *pricing.USDDisplay, lineIDs []uuid.UUID) []authapi.PriceItem {
	items := []authapi.PriceItem{}
	for i, l := range lines {
		if l.Group != group {
			continue
		}
		item := authapi.PriceItem{
			Label: l.Description,
			Amount: authapi.Money{
				Amount:   l.SellOriginal.String(),
				Currency: l.Currency,
			},
		}
		if i < len(lineIDs) {
			id := openapi_types.UUID(lineIDs[i])
			item.LineItemID = &id
		}
		if l.ChargeCode != "" {
			detail := l.ChargeCode
			item.Detail = &detail
		}
		if display != nil {
			amount := usdMoney(display.SellLines[i])
			item.UsdAmount = &amount
		}
		items = append(items, item)
	}
	return items
}

func usdDisplayFor(display *pricing.USDDisplay) *authapi.UsdDisplay {
	if display == nil {
		return nil
	}
	rates := make([]authapi.UsdDisplayRate, 0, len(display.Rates))
	for _, rate := range display.Rates {
		rates = append(rates, authapi.UsdDisplayRate{
			Source:   authapi.UsdDisplayRateSourcePTAX,
			Currency: rate.Currency,
			RateDate: openapi_types.Date{Time: rate.Date},
			Rate:     rate.Rate.String(),
		})
	}
	return &authapi.UsdDisplay{
		TotalCost:     usdMoney(display.TotalCost),
		ProposalTotal: usdMoney(display.ProposalTotal),
		Margin:        usdMoney(display.Margin),
		Rates:         rates,
	}
}

// appliedFx renders the first applied rate — deduped and sorted by the
// engine, so index 0 is the canonical display. The label is source +
// currency (v1 keeps the raw source keys; the mock's "dólar armador" is
// display polish a later pass owns). Rate is the rate the engine actually
// applied — base × (1 + spread), the spread being fractional — while
// ReferenceRate is the pinned base itself, labelled by its real source:
// Source is the controlled CARRIER/PTAX/CUSTOMS enum (a PTAX row
// literally is the PTAX reference; a CARRIER row is the carrier's base).
func appliedFx(out pricing.Output) *authapi.AppliedFxRate {
	if len(out.FXApplied) == 0 {
		return nil
	}
	f := out.FXApplied[0]
	applied := f.Rate.Mul(decimal.NewFromInt(1).Add(f.Spread))
	return &authapi.AppliedFxRate{
		Label:          f.Source + " " + f.Currency,
		Rate:           applied.String(),
		ReferenceLabel: f.Source,
		ReferenceRate:  f.Rate.String(),
	}
}
