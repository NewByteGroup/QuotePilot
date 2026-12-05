package jobs

// rfqrender_pricing.go — the pricing_result_json projection for the
// customer PDF (RFC-001 §5/6 and spec 2026-12-01 Lane L3). The projection
// is deliberately narrow so net cost, original-currency provenance, BRL
// materializations, FX and internal flags can never reach the document
// wire by accident. Envelope v1 keeps its frozen original-currency
// sell_original rows; envelope v2 carries only canonical USD sell_amount
// rows. Everything renderable is copied verbatim — no recomputation and
// no conversion — because rule 9 makes the pinned output the quote.

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/aiengine"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// renderPricingDocument is the sell-side slice of the pinned pricing
// output: the display blocks plus the commercial groups the template
// iterates. totalUSD is populated only on envelope v2.
type renderPricingDocument struct {
	envelopeVersion int
	status          pricing.Status
	warnings        []string
	assumptions     []string
	groups          []aiengine.RenderCommercialGroup
	totalUSD        decimal.Decimal
}

// pinnedRenderLine is the v1 wire read of one pricing.Line — only the
// fields the historical document may see. Sell is a pointer so an
// explicit zero stays valid while a missing or null amount is drift.
type pinnedRenderLine struct {
	Group       string           `json:"group"`
	Currency    string           `json:"currency"`
	Description string           `json:"description"`
	Sell        *decimal.Decimal `json:"sell_original"`
}

// pinnedRenderLineV2 is the v2 wire read of one pricing.Line. Currency
// and original_amount are intentionally absent even though the stored
// envelope carries them as provenance: customer money is sell_usd only.
type pinnedRenderLineV2 struct {
	Group       string           `json:"group"`
	Description string           `json:"description"`
	SellUSD     *decimal.Decimal `json:"sell_usd"`
}

// pinnedRenderGroup is the wire read of one pricing.GroupTotal — the
// precomputed payload-group sell subtotal. v1 keys it by currency as well;
// v2 validates that the commercial currency is USD.
type pinnedRenderGroup struct {
	Group    string           `json:"group"`
	Currency string           `json:"currency"`
	Sell     *decimal.Decimal `json:"sell"`
}

// pinnedRenderPricing is the v1 wire read of pricing_result_json for the
// render stage — a projection, not the pricing.Output type, so a cost/FX
// field can never reach the wire by accident.
type pinnedRenderPricing struct {
	Status      pricing.Status      `json:"status"`
	Warnings    []string            `json:"warnings"`
	Assumptions []string            `json:"assumptions"`
	Lines       []pinnedRenderLine  `json:"lines"`
	Groups      []pinnedRenderGroup `json:"groups"`
}

// pinnedRenderPricingV2 is the v2 projection. final_price_usd is required
// because it is the authoritative customer total the render wire echoes.
type pinnedRenderPricingV2 struct {
	Status        pricing.Status       `json:"status"`
	Warnings      []string             `json:"warnings"`
	Assumptions   []string             `json:"assumptions"`
	Lines         []pinnedRenderLineV2 `json:"lines"`
	Groups        []pinnedRenderGroup  `json:"groups"`
	FinalPriceUSD *decimal.Decimal     `json:"final_price_usd"`
}

// renderGroupKey identifies one historical (payload group, currency)
// bucket — the join between v1 pinned lines and their pinned subtotal.
type renderGroupKey struct {
	group    string
	currency string
}

// decodeRenderPricing projects pricing_result_json onto the document
// payload. lineCount is the number of persisted quote_line_items rows —
// the pinned lines must cover them one-to-one, so a truncated or stale
// output is drift, not a renderable document.
func decodeRenderPricing(raw []byte, lineCount int) (renderPricingDocument, error) {
	version, err := renderEnvelopeVersion(raw)
	if err != nil {
		return renderPricingDocument{}, err
	}
	if version == pricing.EnvelopeVersion2 {
		return decodeRenderPricingV2(raw, lineCount)
	}
	return decodeRenderPricingV1(raw, lineCount)
}

// renderEnvelopeVersion implements the stored-envelope matrix locally:
// absence means v1, 1 and 2 decode, every other shape is loud drift. The
// pricing package keeps the same rule unexported; duplicating the probe
// here preserves the narrow no-cost projection.
func renderEnvelopeVersion(raw []byte) (int, error) {
	var probe struct {
		Raw json.RawMessage `json:"envelope_version"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return 0, fmt.Errorf("decode envelope version: %w", err)
	}
	if len(probe.Raw) == 0 {
		return pricing.EnvelopeVersion1, nil
	}
	if string(probe.Raw) == "null" {
		return 0, fmt.Errorf("envelope_version null; expected integer 1 or 2")
	}
	var version int
	if err := json.Unmarshal(probe.Raw, &version); err != nil {
		return 0, fmt.Errorf("envelope_version %s; expected integer 1 or 2: %w", probe.Raw, err)
	}
	if version != pricing.EnvelopeVersion1 && version != pricing.EnvelopeVersion2 {
		return 0, fmt.Errorf("unknown envelope_version %d; expected 1 or 2", version)
	}
	return version, nil
}

// decodeRenderPricingV1 keeps the historical original-currency grouping
// semantics exactly as the pre-USD renderer consumed them.
func decodeRenderPricingV1(raw []byte, lineCount int) (renderPricingDocument, error) {
	var source pinnedRenderPricing
	if err := json.Unmarshal(raw, &source); err != nil {
		return renderPricingDocument{}, fmt.Errorf("decode v1: %w", err)
	}
	if invalidRenderShape(source.Lines, source.Groups, lineCount) {
		return renderPricingDocument{}, renderShapeError(len(source.Lines), len(source.Groups), lineCount)
	}
	lines, err := indexRenderLinesV1(source.Lines)
	if err != nil {
		return renderPricingDocument{}, err
	}
	groups, err := collectRenderGroupsV1(source.Groups, lines)
	return renderPricingDocument{
		envelopeVersion: pricing.EnvelopeVersion1,
		status:          source.Status,
		warnings:        source.Warnings,
		assumptions:     source.Assumptions,
		groups:          groups,
	}, err
}

// decodeRenderPricingV2 projects canonical USD lines into at most one
// commercial group per payload group. Provenance fields are not decoded.
func decodeRenderPricingV2(raw []byte, lineCount int) (renderPricingDocument, error) {
	var source pinnedRenderPricingV2
	if err := json.Unmarshal(raw, &source); err != nil {
		return renderPricingDocument{}, fmt.Errorf("decode v2: %w", err)
	}
	if invalidRenderShape(source.Lines, source.Groups, lineCount) {
		return renderPricingDocument{}, renderShapeError(len(source.Lines), len(source.Groups), lineCount)
	}
	if source.FinalPriceUSD == nil {
		return renderPricingDocument{}, fmt.Errorf("envelope v2 requires final_price_usd")
	}
	lines, err := indexRenderLinesV2(source.Lines)
	if err != nil {
		return renderPricingDocument{}, err
	}
	groups, err := collectRenderGroupsV2(source.Groups, lines)
	return renderPricingDocument{
		envelopeVersion: pricing.EnvelopeVersion2,
		status:          source.Status,
		warnings:        source.Warnings,
		assumptions:     source.Assumptions,
		groups:          groups,
		totalUSD:        *source.FinalPriceUSD,
	}, err
}

func invalidRenderShape[L ~[]E, G ~[]E2, E any, E2 any](lines L, groups G, lineCount int) bool {
	return lines == nil || groups == nil || len(lines) != lineCount || (lineCount == 0) != (len(groups) == 0)
}

func renderShapeError(lines, groups, lineCount int) error {
	return fmt.Errorf(
		"got %d pinned lines and %d groups, expected arrays for %d stored lines and groups only when priced lines exist",
		lines, groups, lineCount)
}

// isNothingPayableRender reports the one legitimate empty render: a
// COMPLETE pricing output with no payable charges — a DDP import
// (DDP_NOTHING_PAYABLE) or an EXW export (EXPORTER_PAYABLE_NONE) —
// backed by a zero total in the envelope's authoritative currency.
// Anything else with zero stored lines is drift, so the empty document
// is gated on the pinned status, the derived shipment terms and the
// pinned assumption marker together.
func isNothingPayableRender(q renderQuote, ship renderShipment, doc renderPricingDocument) bool {
	if doc.status != pricing.StatusComplete || !renderZeroTotal(q, doc) {
		return false
	}
	switch {
	case ship.direction == string(pricing.DirectionImport) && ship.incoterm == string(pricing.IncotermDDP):
		return slices.Contains(doc.assumptions, string(pricing.AssumptionDDPNothingPayable))
	case ship.direction == string(pricing.DirectionExport) && ship.incoterm == string(pricing.IncotermEXW):
		return slices.Contains(doc.assumptions, string(pricing.AssumptionExporterPayableNone))
	default:
		return false
	}
}

func renderZeroTotal(q renderQuote, doc renderPricingDocument) bool {
	if doc.envelopeVersion == pricing.EnvelopeVersion2 {
		return doc.totalUSD.IsZero()
	}
	return q.FinalPriceBRL.IsZero()
}

// indexRenderLinesV1 buckets the historical pinned lines by (group,
// currency), preserving the output's order inside each bucket. A line
// missing its group, currency or sell amount can never render — drift.
func indexRenderLinesV1(lines []pinnedRenderLine) (map[renderGroupKey][]aiengine.RenderCommercialLine, error) {
	byGroup := make(map[renderGroupKey][]aiengine.RenderCommercialLine)
	for i, line := range lines {
		if line.Sell == nil || line.Group == "" || line.Currency == "" {
			return nil, fmt.Errorf("pinned v1 line %d requires group, currency, and sell_original", i)
		}
		key := renderGroupKey{line.Group, line.Currency}
		byGroup[key] = append(byGroup[key], aiengine.RenderCommercialLine{
			Description:  line.Description,
			SellOriginal: line.Sell,
		})
	}
	return byGroup, nil
}

// indexRenderLinesV2 buckets canonical lines by payload group only. The
// line's original currency is provenance and intentionally never read.
func indexRenderLinesV2(lines []pinnedRenderLineV2) (map[string][]aiengine.RenderCommercialLine, error) {
	byGroup := make(map[string][]aiengine.RenderCommercialLine)
	for i, line := range lines {
		if line.SellUSD == nil || line.Group == "" {
			return nil, fmt.Errorf("pinned v2 line %d requires group and sell_usd", i)
		}
		byGroup[line.Group] = append(byGroup[line.Group], aiengine.RenderCommercialLine{
			Description: line.Description,
			SellAmount:  line.SellUSD,
		})
	}
	return byGroup, nil
}

// collectRenderGroupsV1 attaches each pinned group's lines in the output's
// group order. A group without a pinned subtotal or without matching lines
// — and lines left over without a pinned subtotal — is drift.
func collectRenderGroupsV1(groups []pinnedRenderGroup, byGroup map[renderGroupKey][]aiengine.RenderCommercialLine) ([]aiengine.RenderCommercialGroup, error) {
	result := make([]aiengine.RenderCommercialGroup, 0, len(groups))
	for _, group := range groups {
		key := renderGroupKey{group.Group, group.Currency}
		lines := byGroup[key]
		if group.Sell == nil || len(lines) == 0 {
			return nil, fmt.Errorf("pinned group %q/%q requires a sell subtotal and matching lines",
				group.Group, group.Currency)
		}
		result = append(result, aiengine.RenderCommercialGroup{
			Group:        group.Group,
			Currency:     group.Currency,
			SellOriginal: group.Sell,
			Lines:        lines,
		})
		delete(byGroup, key)
	}
	if len(byGroup) != 0 {
		return nil, fmt.Errorf("%d priced groups of lines have no pinned subtotal", len(byGroup))
	}
	return result, nil
}

// collectRenderGroupsV2 validates the canonical commercial shape: USD
// only, unique payload groups and the fixed customer-facing order. The
// pinned subtotal is copied, never recomputed from the lines.
func collectRenderGroupsV2(groups []pinnedRenderGroup, byGroup map[string][]aiengine.RenderCommercialLine) ([]aiengine.RenderCommercialGroup, error) {
	result := make([]aiengine.RenderCommercialGroup, 0, len(groups))
	previous := -1
	for _, group := range groups {
		order, err := canonicalRenderGroupOrder(group.Group)
		if err != nil {
			return nil, err
		}
		if group.Sell == nil || group.Currency != "USD" || order <= previous {
			return nil, fmt.Errorf("pinned v2 group %q/%q requires USD, a sell subtotal, and canonical unique order",
				group.Group, group.Currency)
		}
		lines := byGroup[group.Group]
		if len(lines) == 0 {
			return nil, fmt.Errorf("pinned v2 group %q requires matching lines", group.Group)
		}
		result = append(result, aiengine.RenderCommercialGroup{
			Group:      group.Group,
			Currency:   group.Currency,
			SellAmount: group.Sell,
			Lines:      lines,
		})
		delete(byGroup, group.Group)
		previous = order
	}
	if len(byGroup) != 0 {
		return nil, fmt.Errorf("%d priced v2 groups of lines have no pinned subtotal", len(byGroup))
	}
	return result, nil
}

func canonicalRenderGroupOrder(group string) (int, error) {
	switch pricing.PayloadGroup(group) {
	case pricing.GroupInternationalFreight:
		return 0, nil
	case pricing.GroupLocalFees:
		return 1, nil
	case pricing.GroupServiceTaxes:
		return 2, nil
	default:
		return 0, fmt.Errorf("unknown v2 commercial group %q", group)
	}
}
