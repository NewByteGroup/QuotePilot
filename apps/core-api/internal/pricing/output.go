package pricing

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Output is the priced quote envelope. New writes are envelope v2:
// USD is the canonical computation and customer money space, while the
// BRL totals are transitional materializations derived line-by-line at
// the pinned PTAX USD rate (spec 2026-12-01, D1-D4). Both currency
// totals are sums of the rounded line amounts so each currency
// reconciles independently.
type Output struct {
	EnvelopeVersion int             `json:"envelope_version,omitempty"`
	Status          Status          `json:"status"`
	Reasons         []Reason        `json:"reasons"`
	Lines           []Line          `json:"lines"`
	Alternatives    []Line          `json:"alternatives"`
	Groups          []GroupTotal    `json:"groups"`
	TotalCostUSD    decimal.Decimal `json:"total_cost_usd"`
	FinalPriceUSD   decimal.Decimal `json:"final_price_usd"`
	TotalCostBRL    decimal.Decimal `json:"total_cost_brl"`
	FinalPriceBRL   decimal.Decimal `json:"final_price_brl"`
	Warnings        []string        `json:"warnings"`
	Assumptions     []Assumption    `json:"assumptions"`
	FXApplied       []FXApplied     `json:"fx_applied"`
	InputsHash      string          `json:"inputs_hash"`
	USDDisplay      *USDDisplay     `json:"usd_display,omitempty"`
}

// Line is one auditable quote line. In v2 Currency and OriginalAmount
// are provenance only: Currency is the source currency and
// OriginalAmount the unconverted source-currency net. CostUSD/SellUSD
// are authoritative cent-rounded amounts; CostBRL/SellBRL are derived
// transition values. FXRateUsed remains the legacy BRL-per-source-unit
// provenance rate (carrier spread included in its numerator when
// applicable) and must never be used to recompute canonical USD.
type Line struct {
	Category         Category        `json:"category"`
	Group            PayloadGroup    `json:"group"`
	ChargeCode       string          `json:"charge_code"`
	Description      string          `json:"description"`
	SourceType       SourceType      `json:"source_type"`
	PrivateTariffID  *uuid.UUID      `json:"private_tariff_id,omitempty"`
	PublicSnapshotID *uuid.UUID      `json:"public_snapshot_id,omitempty"`
	CarrierOfferID   *uuid.UUID      `json:"carrier_offer_id,omitempty"`
	Currency         string          `json:"currency"`
	OriginalAmount   decimal.Decimal `json:"original_amount"`
	CostUSD          decimal.Decimal `json:"cost_usd"`
	SellUSD          decimal.Decimal `json:"sell_usd"`
	CostBRL          decimal.Decimal `json:"cost_brl"`
	SellBRL          decimal.Decimal `json:"sell_brl"`
	// SellOriginal is v1-only reader state. It has no meaning in v2 and
	// is omitted from v2 wire output; the field remains so historical
	// envelopes can decode without reinterpretation.
	SellOriginal decimal.Decimal `json:"sell_original"`
	FXRateUsed   decimal.Decimal `json:"fx_rate_used"`
	Flags        []string        `json:"flags"`
}

// GroupTotal is one canonical commercial payload-group total in USD.
// Cost and Sell sum the group's payable canonical line amounts;
// alternatives never contribute. Empty payload groups are omitted.
type GroupTotal struct {
	Group    PayloadGroup    `json:"group"`
	Currency string          `json:"currency"`
	Cost     decimal.Decimal `json:"cost"`
	Sell     decimal.Decimal `json:"sell"`
}

// FXApplied is one pinned PTAX row required by the version. Spread is
// zero for non-carrier and denominator uses; the same row may appear a
// second time with the organization spread because carrier numerators
// use that multiplier. CARRIER/CUSTOMS entries are valid only when a
// historical v1 envelope is decoded.
type FXApplied struct {
	Source   string          `json:"source"`
	Currency string          `json:"currency"`
	Date     time.Time       `json:"date"`
	Rate     decimal.Decimal `json:"rate"`
	Spread   decimal.Decimal `json:"spread"`
}

// NegativeMargin reports whether the quote sells below cost. Envelope
// v2 compares the canonical USD totals (spec 2026-12-01 D4); a decoded
// v1 envelope keeps its historical BRL comparison for reproduce-only
// reads. Negative margin remains a hard block at approve and send.
func (o Output) NegativeMargin() bool {
	if o.EnvelopeVersion == EnvelopeVersion2 {
		return o.FinalPriceUSD.LessThan(o.TotalCostUSD)
	}
	return o.FinalPriceBRL.LessThan(o.TotalCostBRL)
}

// CanonicalJSON marshals the output deterministically: struct field
// order plus pre-sorted slices make the bytes stable, which is what the
// determinism test compares (spec §10). v2 wire output omits the
// v1-only sell_original member while keeping it decodable for history.
//
// Example:
//
//	b, err := out.CanonicalJSON()
//	// b is byte-identical across runs of the same Input; persist it
//	// with the quote for the audit view.
func (o Output) CanonicalJSON() ([]byte, error) {
	return json.Marshal(o)
}
