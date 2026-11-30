package jobs

// rfqrender_pricing.go — the pricing_result_json projection for the
// customer PDF (RFC-001 §5/6). The document must never carry net
// original cost, BRL-converted sell, FX or internal flags, so the stage
// projects only the pinned sell-side rows: grouped original-currency
// sell_original amounts plus the warnings/assumptions the legacy wire
// still carries (internal fields — the template never prints them).
// Everything is copied verbatim — no recomputation, no
// conversion — because rule 9 makes the pinned output the quote.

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
// iterates.
type renderPricingDocument struct {
	status      pricing.Status
	warnings    []string
	assumptions []string
	groups      []aiengine.RenderCommercialGroup
}

// pinnedRenderLine is the wire read of one pricing.Line — only the
// fields the document may see. Sell is a pointer so an explicit zero
// stays valid while a missing or null amount is drift.
type pinnedRenderLine struct {
	Group       string           `json:"group"`
	Currency    string           `json:"currency"`
	Description string           `json:"description"`
	Sell        *decimal.Decimal `json:"sell_original"`
}

// pinnedRenderGroup is the wire read of one pricing.GroupTotal — the
// precomputed per-(group, currency) sell subtotal.
type pinnedRenderGroup struct {
	Group    string           `json:"group"`
	Currency string           `json:"currency"`
	Sell     *decimal.Decimal `json:"sell"`
}

// pinnedRenderPricing is the wire read of pricing_result_json for the
// render stage — a projection, not the pricing.Output type, so a
// cost/FX field can never reach the wire by accident.
type pinnedRenderPricing struct {
	Status      pricing.Status      `json:"status"`
	Warnings    []string            `json:"warnings"`
	Assumptions []string            `json:"assumptions"`
	Lines       []pinnedRenderLine  `json:"lines"`
	Groups      []pinnedRenderGroup `json:"groups"`
}

// renderGroupKey identifies one (payload group, currency) bucket — the
// join between the pinned lines and their pinned subtotal.
type renderGroupKey struct {
	group    string
	currency string
}

// decodeRenderPricing projects pricing_result_json onto the document
// payload. lineCount is the number of persisted quote_line_items rows —
// the pinned lines must cover them one-to-one, so a truncated or stale
// output is drift, not a renderable document.
func decodeRenderPricing(raw []byte, lineCount int) (renderPricingDocument, error) {
	var source pinnedRenderPricing
	if err := json.Unmarshal(raw, &source); err != nil {
		return renderPricingDocument{}, fmt.Errorf("decode: %w", err)
	}
	if source.Lines == nil || source.Groups == nil ||
		len(source.Lines) != lineCount || (lineCount == 0) != (len(source.Groups) == 0) {
		return renderPricingDocument{}, fmt.Errorf(
			"got %d pinned lines and %d groups, expected arrays for %d stored lines and groups only when priced lines exist",
			len(source.Lines), len(source.Groups), lineCount)
	}
	lines, err := indexRenderLines(source.Lines)
	if err != nil {
		return renderPricingDocument{}, err
	}
	groups, err := collectRenderGroups(source.Groups, lines)
	return renderPricingDocument{
		status:      source.Status,
		warnings:    source.Warnings,
		assumptions: source.Assumptions,
		groups:      groups,
	}, err
}

// isNothingPayableRender reports the one legitimate empty render: a
// COMPLETE pricing output with no payable charges — a DDP import
// (DDP_NOTHING_PAYABLE) or an EXW export (EXPORTER_PAYABLE_NONE) —
// backed by a zero BRL total. Anything else with zero stored lines is
// drift, so the empty document is gated on the pinned status, the
// derived shipment terms and the pinned assumption marker together.
func isNothingPayableRender(q renderQuote, ship renderShipment, doc renderPricingDocument) bool {
	if doc.status != pricing.StatusComplete || !q.FinalPriceBRL.IsZero() {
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

// indexRenderLines buckets the pinned lines by (group, currency),
// preserving the output's order inside each bucket. A line missing its
// group, currency or sell amount can never render — drift.
func indexRenderLines(lines []pinnedRenderLine) (map[renderGroupKey][]aiengine.RenderCommercialLine, error) {
	byGroup := make(map[renderGroupKey][]aiengine.RenderCommercialLine)
	for i, line := range lines {
		if line.Sell == nil || line.Group == "" || line.Currency == "" {
			return nil, fmt.Errorf("pinned line %d requires group, currency, and sell_original", i)
		}
		key := renderGroupKey{line.Group, line.Currency}
		byGroup[key] = append(byGroup[key], aiengine.RenderCommercialLine{
			Description:  line.Description,
			SellOriginal: *line.Sell,
		})
	}
	return byGroup, nil
}

// collectRenderGroups attaches each pinned group's lines in the output's
// group order. A group without a pinned subtotal or without matching
// lines — and lines left over without a pinned subtotal (duplicate
// totals consumed the same bucket twice, or an uncovered group) — is
// drift.
func collectRenderGroups(groups []pinnedRenderGroup, byGroup map[renderGroupKey][]aiengine.RenderCommercialLine) ([]aiengine.RenderCommercialGroup, error) {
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
			SellOriginal: *group.Sell,
			Lines:        lines,
		})
		delete(byGroup, key)
	}
	if len(byGroup) != 0 {
		return nil, fmt.Errorf("%d priced groups of lines have no pinned subtotal", len(byGroup))
	}
	return result, nil
}
