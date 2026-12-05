package pricing

import (
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Pricing envelope versions. Absence of envelope_version means v1; v2
// is the only shape new pricing writes use after the USD cutover.
const (
	EnvelopeVersion1 = 1
	EnvelopeVersion2 = 2
)

// MarshalJSON writes the versioned envelope shape. v1-compatible manual
// fixtures keep their historical shape; v2 omits sell_original because
// original currency is provenance only and customer sells are USD.
func (o Output) MarshalJSON() ([]byte, error) {
	if o.EnvelopeVersion != EnvelopeVersion2 {
		type outputAlias Output
		return json.Marshal(outputAlias(o))
	}
	return json.Marshal(outputV2Wire{
		EnvelopeVersion: o.EnvelopeVersion,
		Status:          o.Status,
		Reasons:         o.Reasons,
		Lines:           v2WireLines(o.Lines),
		Alternatives:    v2WireLines(o.Alternatives),
		Groups:          o.Groups,
		TotalCostUSD:    o.TotalCostUSD,
		FinalPriceUSD:   o.FinalPriceUSD,
		TotalCostBRL:    o.TotalCostBRL,
		FinalPriceBRL:   o.FinalPriceBRL,
		Warnings:        o.Warnings,
		Assumptions:     o.Assumptions,
		FXApplied:       o.FXApplied,
		InputsHash:      o.InputsHash,
		USDDisplay:      o.USDDisplay,
	})
}

// UnmarshalJSON implements the stored-envelope version matrix: absence
// or 1 decodes as v1, 2 as v2, and every other value is contract drift.
// Decoding normalizes the in-memory version to 1 for an absent key but
// never rewrites the stored bytes.
func (o *Output) UnmarshalJSON(data []byte) error {
	version, err := envelopeVersion(data)
	if err != nil {
		return err
	}
	type outputAlias Output
	var decoded outputAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return fmt.Errorf("pricing: decode envelope v%d: %w", version, err)
	}
	*o = Output(decoded)
	o.EnvelopeVersion = version
	return nil
}

func envelopeVersion(data []byte) (int, error) {
	var probe struct {
		Raw json.RawMessage `json:"envelope_version"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return 0, fmt.Errorf("pricing: decode envelope version: %w", err)
	}
	if len(probe.Raw) == 0 {
		return EnvelopeVersion1, nil
	}
	if string(probe.Raw) == "null" {
		return 0, fmt.Errorf("pricing: envelope_version null; expected integer 1 or 2")
	}
	var version int
	if err := json.Unmarshal(probe.Raw, &version); err != nil {
		return 0, fmt.Errorf("pricing: envelope_version %s; expected integer 1 or 2: %w", probe.Raw, err)
	}
	if version != EnvelopeVersion1 && version != EnvelopeVersion2 {
		return 0, fmt.Errorf("pricing: unknown envelope_version %d; expected 1 or 2", version)
	}
	return version, nil
}

type outputV2Wire struct {
	EnvelopeVersion int             `json:"envelope_version"`
	Status          Status          `json:"status"`
	Reasons         []Reason        `json:"reasons"`
	Lines           []lineV2Wire    `json:"lines"`
	Alternatives    []lineV2Wire    `json:"alternatives"`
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

// lineV2Wire is the exact v2 line shape: the v1 sell_original key is
// deliberately absent rather than zeroed, so no reader can mistake
// provenance currency for customer money.
type lineV2Wire struct {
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
	FXRateUsed       decimal.Decimal `json:"fx_rate_used"`
	Flags            []string        `json:"flags"`
}

func v2WireLines(lines []Line) []lineV2Wire {
	out := make([]lineV2Wire, len(lines))
	for i, l := range lines {
		out[i] = lineV2Wire{
			Category:         l.Category,
			Group:            l.Group,
			ChargeCode:       l.ChargeCode,
			Description:      l.Description,
			SourceType:       l.SourceType,
			PrivateTariffID:  l.PrivateTariffID,
			PublicSnapshotID: l.PublicSnapshotID,
			CarrierOfferID:   l.CarrierOfferID,
			Currency:         l.Currency,
			OriginalAmount:   l.OriginalAmount,
			CostUSD:          l.CostUSD,
			SellUSD:          l.SellUSD,
			CostBRL:          l.CostBRL,
			SellBRL:          l.SellBRL,
			FXRateUsed:       l.FXRateUsed,
			Flags:            l.Flags,
		}
	}
	return out
}
