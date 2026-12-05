package aiengine

// render_wire.go — the versioned core → ai-engine quote-document wire.
// Envelope v1 is frozen history: internal legacy rows ride along exactly as
// the original render contract did, and commercial rows use sell_original.
// Envelope v2 is the USD-canonical customer shape: sell_amount commercial
// rows plus total_usd, with legacy rows, BRL totals, confidence, warnings
// and assumptions deliberately absent from the JSON (spec 2026-12-01 D8).

import (
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Render wire envelope versions. They mirror the pricing envelope version
// stored in core, but stay local to this seam so the transport never imports
// the pricing package.
const (
	RenderEnvelopeVersion1 = 1
	RenderEnvelopeVersion2 = 2
)

// RenderRequest is POST /v1/render/quote — the S4 document stage.
// organization_id never crosses the wire (rule 2): the document's tenant
// arrives as display content only — org name/from_name/reply_to plus the
// verbatim branding_json blob, which is org content like any other tenant
// content the engine already sees.
type RenderRequest struct {
	CorrelationID uuid.UUID       `json:"correlation_id"`
	Quote         RenderQuoteData `json:"quote"`
	Branding      json.RawMessage `json:"branding"`
	Org           RenderOrg       `json:"org"`
}

// RenderQuoteData is the quote slice a template needs — trimmed from the
// quote row, its line items and the decoded pricing_result_json. Money
// rides as decimal (never float). Pricing internals — inputs_hash, cost
// basis, tariff pins — stay in core: the document shows sell figures.
//
// The struct is a superset so workers can inspect either version in typed
// form. MarshalJSON is the wire contract: v1 emits the frozen internal
// legacy fields, while v2 emits only commercial USD data.
type RenderQuoteData struct {
	PricingEnvelopeVersion int `json:"pricing_envelope_version"`
	QuoteNumber            string
	Version                int
	// QuoteDate/ValidUntil are IsoDate strings, omitted when the row has
	// none — quotes has no validity column yet, so valid_until is a
	// reserved slot for when it lands (flagged on the PR).
	QuoteDate         string
	ValidUntil        string
	Modal             string
	Direction         string
	Incoterm          string
	OriginLOCODE      string
	DestLOCODE        string
	EquipmentOrUnit   string
	Lines             []RenderLine
	TotalBRL          decimal.Decimal
	OverallConfidence decimal.Decimal
	Warnings          []string
	Assumptions       []string
	CommercialGroups  []RenderCommercialGroup
	TotalUSD          decimal.Decimal
}

// renderQuoteWireBase is the metadata core every envelope shares.
type renderQuoteWireBase struct {
	PricingEnvelopeVersion int                     `json:"pricing_envelope_version"`
	QuoteNumber            string                  `json:"quote_number"`
	Version                int                     `json:"version"`
	QuoteDate              string                  `json:"quote_date,omitempty"`
	ValidUntil             string                  `json:"valid_until,omitempty"`
	Modal                  string                  `json:"modal"`
	Direction              string                  `json:"direction"`
	Incoterm               string                  `json:"incoterm"`
	OriginLOCODE           string                  `json:"origin_locode"`
	DestLOCODE             string                  `json:"dest_locode"`
	EquipmentOrUnit        string                  `json:"equipment_or_unit,omitempty"`
	CommercialGroups       []RenderCommercialGroup `json:"commercial_groups"`
}

type renderQuoteV1Wire struct {
	renderQuoteWireBase
	Lines             []RenderLine    `json:"lines"`
	TotalBRL          decimal.Decimal `json:"total_brl"`
	OverallConfidence decimal.Decimal `json:"overall_confidence"`
	Warnings          []string        `json:"warnings"`
	Assumptions       []string        `json:"assumptions"`
}

type renderQuoteV2Wire struct {
	renderQuoteWireBase
	TotalUSD string `json:"total_usd"`
}

// MarshalJSON emits exactly one envelope shape. Unknown in-memory versions
// are contract drift and fail before bytes reach the engine.
func (q RenderQuoteData) MarshalJSON() ([]byte, error) {
	base := q.wireBase()
	switch q.PricingEnvelopeVersion {
	case RenderEnvelopeVersion1:
		return json.Marshal(renderQuoteV1Wire{
			renderQuoteWireBase: base,
			Lines:               orEmptySlice(q.Lines),
			TotalBRL:            q.TotalBRL,
			OverallConfidence:   q.OverallConfidence,
			Warnings:            orEmptySlice(q.Warnings),
			Assumptions:         orEmptySlice(q.Assumptions),
		})
	case RenderEnvelopeVersion2:
		return json.Marshal(renderQuoteV2Wire{
			renderQuoteWireBase: base,
			TotalUSD:            q.TotalUSD.StringFixed(2),
		})
	default:
		return nil, fmt.Errorf("aiengine: render envelope version %d; expected 1 or 2", q.PricingEnvelopeVersion)
	}
}

func (q RenderQuoteData) wireBase() renderQuoteWireBase {
	return renderQuoteWireBase{
		PricingEnvelopeVersion: q.PricingEnvelopeVersion,
		QuoteNumber:            q.QuoteNumber,
		Version:                q.Version,
		QuoteDate:              q.QuoteDate,
		ValidUntil:             q.ValidUntil,
		Modal:                  q.Modal,
		Direction:              q.Direction,
		Incoterm:               q.Incoterm,
		OriginLOCODE:           q.OriginLOCODE,
		DestLOCODE:             q.DestLOCODE,
		EquipmentOrUnit:        q.EquipmentOrUnit,
		CommercialGroups:       orEmptySlice(q.CommercialGroups),
	}
}

func orEmptySlice[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

// RenderCommercialGroup is a pinned sell-side group for the PDF. Exactly
// one amount pointer is populated: SellOriginal on v1, SellAmount on v2.
// The pointer keeps an explicit zero distinct from an absent amount.
type RenderCommercialGroup struct {
	Group        string                 `json:"group"`
	Currency     string                 `json:"currency"`
	SellOriginal *decimal.Decimal       `json:"sell_original,omitempty"`
	SellAmount   *decimal.Decimal       `json:"sell_amount,omitempty"`
	Lines        []RenderCommercialLine `json:"lines"`
}

// MarshalJSON writes v2 amounts in the contract's cent-explicit decimal
// form while leaving v1 sell_original in shopspring/decimal's legacy form.
func (g RenderCommercialGroup) MarshalJSON() ([]byte, error) {
	var sellAmount string
	if g.SellAmount != nil {
		sellAmount = g.SellAmount.StringFixed(2)
	}
	return json.Marshal(struct {
		Group        string                 `json:"group"`
		Currency     string                 `json:"currency"`
		SellOriginal *decimal.Decimal       `json:"sell_original,omitempty"`
		SellAmount   string                 `json:"sell_amount,omitempty"`
		Lines        []RenderCommercialLine `json:"lines"`
	}{
		Group:        g.Group,
		Currency:     g.Currency,
		SellOriginal: g.SellOriginal,
		SellAmount:   sellAmount,
		Lines:        orEmptySlice(g.Lines),
	})
}

// RenderCommercialLine is a sell-side document row, without costs or FX.
// Exactly one amount pointer is populated by envelope version.
type RenderCommercialLine struct {
	Description  string           `json:"description"`
	SellOriginal *decimal.Decimal `json:"sell_original,omitempty"`
	SellAmount   *decimal.Decimal `json:"sell_amount,omitempty"`
}

// MarshalJSON applies the same cent-explicit v2 amount form as groups.
func (l RenderCommercialLine) MarshalJSON() ([]byte, error) {
	var sellAmount string
	if l.SellAmount != nil {
		sellAmount = l.SellAmount.StringFixed(2)
	}
	return json.Marshal(struct {
		Description  string           `json:"description"`
		SellOriginal *decimal.Decimal `json:"sell_original,omitempty"`
		SellAmount   string           `json:"sell_amount,omitempty"`
	}{
		Description:  l.Description,
		SellOriginal: l.SellOriginal,
		SellAmount:   sellAmount,
	})
}

// RenderLine is one persisted quote_line_items row on the frozen v1 wire.
type RenderLine struct {
	Category         string          `json:"category"`
	Description      string          `json:"description"`
	OriginalCurrency string          `json:"original_currency"`
	OriginalAmount   decimal.Decimal `json:"original_amount"`
	FXRateUsed       decimal.Decimal `json:"fx_rate_used"`
	SellAmountBRL    decimal.Decimal `json:"sell_amount_brl"`
	Flags            []string        `json:"flags"`
}

// RenderOrg is the tenant's display identity for the document header —
// never an identifier (rule 2).
type RenderOrg struct {
	Name     string `json:"name"`
	FromName string `json:"from_name"`
	ReplyTo  string `json:"reply_to"`
}

// RenderResult is the validated render: the PDF already decoded from the
// wire's pdf_b64 (the adapter checked base64, %PDF magic and the size
// bound — rule 6) plus the optional email HTML. A result that reaches the
// caller is safe to persist.
type RenderResult struct {
	PDF       []byte
	EmailHTML string
}
