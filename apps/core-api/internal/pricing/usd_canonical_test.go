package pricing

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shopspring/decimal"
)

// Spec 2026-12-01 D1/D2: v2 prices in USD. A mixed EUR/USD/BRL quote
// pivots every cost through the pinned PTAX rows; carrier charges take
// the safety spread on their numerator, while the USD denominator pin
// stays unspread for the transitional BRL materialization.
func TestUSDCanonical_MixedCurrenciesEnvelopeV2(t *testing.T) {
	in := fobTariffInput("950.0000")
	in.FXRates = append(in.FXRates,
		FXRate{Source: FXSourcePTAX, Currency: "EUR", Date: testPrevBD, Rate: d("6.100000")})
	for i := range in.Tariffs {
		if in.Tariffs[i].ChargeCategory == ChargeSurcharge {
			in.Tariffs[i].Currency = "EUR"
		}
	}
	in.Snapshots = []FeeBand{band("BRSSZ", "0", "100000", 5, "1400.0000")}

	out := mustComplete(t, in)
	if out.EnvelopeVersion != EnvelopeVersion2 {
		t.Fatalf("envelope version: got %d want %d", out.EnvelopeVersion, EnvelopeVersion2)
	}

	freight := requireLine(t, out.Lines, CategoryIntlFreight, "OCEAN_FREIGHT")
	requireMoneyEq(t, "freight cost USD", freight.CostUSD, d("1938.00")) // 1900 x 1.02
	requireMoneyEq(t, "freight sell USD", freight.SellUSD, d("2228.70")) // x 1.15
	requireMoneyEq(t, "freight legacy rate", freight.FXRateUsed, d("5.406"))
	requireMoneyEq(t, "freight cost BRL", freight.CostBRL, d("10271.40"))
	requireMoneyEq(t, "freight sell BRL", freight.SellBRL, d("11812.11"))

	baf := requireLine(t, out.Lines, CategorySurcharge, "BAF")
	requireMoneyEq(t, "BAF cost USD", baf.CostUSD, d("140.88")) // 120 x 6.10 x 1.02 / 5.30
	requireMoneyEq(t, "BAF sell USD", baf.SellUSD, d("140.88"))
	requireMoneyEq(t, "BAF legacy rate", baf.FXRateUsed, d("6.222"))
	requireMoneyEq(t, "BAF cost BRL", baf.CostBRL, d("746.66"))

	customs := requireLine(t, out.Lines, CategoryCustomsDispatch, "CUSTOMS_CLEARANCE")
	requireMoneyEq(t, "customs cost USD", customs.CostUSD, d("84.91")) // 450 / 5.30
	requireMoneyEq(t, "customs legacy rate", customs.FXRateUsed, d("1"))
	requireMoneyEq(t, "customs cost BRL", customs.CostBRL, d("450.02"))

	terminal := requireLine(t, out.Lines, CategoryTerminalStorage, "TERMINAL_STORAGE")
	requireMoneyEq(t, "terminal cost USD", terminal.CostUSD, d("264.15"))
	requireMoneyEq(t, "terminal cost BRL", terminal.CostBRL, d("1400.00"))

	requireMoneyEq(t, "total cost USD", out.TotalCostUSD, d("2427.94"))
	requireMoneyEq(t, "final price USD", out.FinalPriceUSD, d("2718.64"))
	requireMoneyEq(t, "total cost BRL", out.TotalCostBRL, d("12868.08"))
	requireMoneyEq(t, "final price BRL", out.FinalPriceBRL, d("14408.79"))
	assertUSDEnvelopeInvariants(t, out)
	assertCanonicalGroups(t, out)
	assertCanonicalPins(t, out)
}

func assertUSDEnvelopeInvariants(t *testing.T, out Output) {
	t.Helper()
	var costUSD, sellUSD, costBRL, sellBRL decimal.Decimal
	for _, line := range out.Lines {
		costUSD = costUSD.Add(line.CostUSD)
		sellUSD = sellUSD.Add(line.SellUSD)
		costBRL = costBRL.Add(line.CostBRL)
		sellBRL = sellBRL.Add(line.SellBRL)
	}
	requireMoneyEq(t, "sum cost_usd", costUSD, out.TotalCostUSD)
	requireMoneyEq(t, "sum sell_usd", sellUSD, out.FinalPriceUSD)
	requireMoneyEq(t, "sum cost_brl", costBRL, out.TotalCostBRL)
	requireMoneyEq(t, "sum sell_brl", sellBRL, out.FinalPriceBRL)
}

func assertCanonicalGroups(t *testing.T, out Output) {
	t.Helper()
	if len(out.Groups) != 2 {
		t.Fatalf("canonical groups collapse to payload groups in USD: %+v", out.Groups)
	}
	freight := requireGroup(t, out.Groups, GroupInternationalFreight, "USD")
	requireMoneyEq(t, "freight group cost", freight.Cost, d("1938.00"))
	requireMoneyEq(t, "freight group sell", freight.Sell, d("2228.70"))
	local := requireGroup(t, out.Groups, GroupLocalFees, "USD")
	requireMoneyEq(t, "local group cost", local.Cost, d("489.94"))
	requireMoneyEq(t, "local group sell", local.Sell, d("489.94"))
	for _, group := range out.Groups {
		if group.Currency != "USD" {
			t.Fatalf("v2 group currency must be USD: %+v", group)
		}
	}
}

func assertCanonicalPins(t *testing.T, out Output) {
	t.Helper()
	for _, pin := range out.FXApplied {
		if pin.Source != FXSourcePTAX {
			t.Fatalf("v2 pins are PTAX-only: %+v", out.FXApplied)
		}
	}
	requirePin := func(currency, spread string) {
		t.Helper()
		for _, pin := range out.FXApplied {
			if pin.Currency == currency && pin.Spread.Equal(d(spread)) {
				return
			}
		}
		t.Fatalf("missing PTAX pin %s spread %s in %+v", currency, spread, out.FXApplied)
	}
	requirePin("EUR", "0.0200")
	requirePin("USD", "0")
	requirePin("USD", "0.0200")
}

// The pinned USD-carrier interpretation (spec lines 81-89): the two
// PTAX legs cancel arithmetically, but the safety uplift still applies
// exactly once to the carrier cost before markup.
func TestUSDCanonical_USDCarrierSpreadAppliesOnce(t *testing.T) {
	out := mustComplete(t, fobTariffInput("950.0000"))
	freight := requireLine(t, out.Lines, CategoryIntlFreight, "OCEAN_FREIGHT")
	requireMoneyEq(t, "cost uplifted once", freight.CostUSD, d("1938.00"))
	requireMoneyEq(t, "sell uplifts cost before markup", freight.SellUSD, d("2228.70"))
	if !freight.CostUSD.Equal(d("1900.00").Mul(d("1.02"))) {
		t.Fatalf("USD carrier cost must equal amount x (1 + spread): %s", freight.CostUSD)
	}
}

// The FCL floor is USD-native in v2 (RFC-001 §9): min_markup_usd x
// containers compares directly with the proportional markup, with no
// conversion leg through BRL.
func TestUSDCanonical_MinMarkupFloorIsNativeUSD(t *testing.T) {
	in := fobTariffInput("800.0000")
	in.MinMarkupUSD = dp("400.00")
	out := mustComplete(t, in)
	freight := requireLine(t, out.Lines, CategoryIntlFreight, "OCEAN_FREIGHT")
	requireMoneyEq(t, "floor cost", freight.CostUSD, d("1632.00")) // 1600 x 1.02
	requireMoneyEq(t, "floor sell", freight.SellUSD, d("2432.00")) // 1632 + (400 x 2)
	if !hasFlag(t, freight, FlagMinMarkupApplied) {
		t.Fatalf("MIN_MARKUP_APPLIED required: %+v", freight.Flags)
	}
}

// Canonical lookup is anchored at priced_at: the target is the previous
// business day, rows newer than that target never apply, and the oldest
// acceptable row is exactly priced_atUTC00:00 - 14 days.
func TestUSDCanonical_PTAXWindowBoundaries(t *testing.T) {
	in := fobTariffInput("950.0000")
	in.FXRates = []FXRate{
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 11, 2), Rate: d("5.100000")},
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 11, 14), Rate: d("9.900000")},
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 11, 20), Rate: d("8.800000")},
	}
	in.Snapshots = []FeeBand{band("BRSSZ", "0", "100000", 5, "1400.0000")}
	out := mustComplete(t, in)
	for _, pin := range out.FXApplied {
		if !pin.Date.Equal(day(2026, 11, 2)) {
			t.Fatalf("the inclusive 14-day boundary row must win: %+v", out.FXApplied)
		}
	}

	in.FXRates = []FXRate{
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 11, 1), Rate: d("5.100000")},
	}
	out = mustPrice(t, in)
	if out.Status != StatusIncomplete || !hasReason(out, reasonMissingFX("USD")) {
		t.Fatalf("out-of-window PTAX must park MISSING_FX:USD: %+v", out)
	}
}

// The USD denominator is load-bearing even when every source line is
// already USD, because the transitional BRL columns derive from it.
func TestUSDCanonical_USDDenominatorRequiredForUSDOnlyQuote(t *testing.T) {
	in := fobTariffInput("950.0000")
	in.FXRates = nil
	out := mustPrice(t, in)
	if out.Status != StatusIncomplete {
		t.Fatalf("missing denominator must be INCOMPLETE: %+v", out)
	}
	if !hasReason(out, reasonMissingFX("USD")) {
		t.Fatalf("MISSING_FX:USD required: %v", out.Reasons)
	}
}

// Nothing-payable quotes remain valid zero quotes and resolve no rate.
func TestUSDCanonical_NothingPayableResolvesNoRate(t *testing.T) {
	in := fobFCLInput()
	in.Incoterm = IncotermDDP
	in.FXRates = nil
	out := mustComplete(t, in)
	if len(out.FXApplied) != 0 || len(out.Lines) != 0 {
		t.Fatalf("zero quote must carry no lines or pins: %+v", out)
	}
	requireMoneyEq(t, "zero USD total", out.FinalPriceUSD, decimal.Zero)
	requireMoneyEq(t, "zero BRL total", out.FinalPriceBRL, decimal.Zero)
}

// D4: v2 negative margin compares USD. The transitional BRL amounts are
// compatibility materializations and never steer the gate.
func TestUSDCanonical_NegativeMarginUsesUSD(t *testing.T) {
	out := Output{
		EnvelopeVersion: EnvelopeVersion2,
		TotalCostUSD:    d("100.00"),
		FinalPriceUSD:   d("99.99"),
		TotalCostBRL:    d("1.00"),
		FinalPriceBRL:   d("999.99"),
	}
	if !out.NegativeMargin() {
		t.Fatal("USD sell below USD cost must block even when BRL is positive")
	}
	out.FinalPriceUSD = d("100.00")
	if out.NegativeMargin() {
		t.Fatal("sell at cost is pass-through, not negative margin")
	}

	v1 := Output{TotalCostBRL: d("100.00"), FinalPriceBRL: d("99.99")}
	if !v1.NegativeMargin() {
		t.Fatal("a v1 reader keeps its historical BRL comparison")
	}
}

// Envelope JSON: v2 marks itself, carries canonical and transitional
// totals, omits sell_original, and rejects unknown versions loudly.
func TestUSDCanonical_EnvelopeJSONShapeAndVersionGate(t *testing.T) {
	out := mustComplete(t, fobTariffInput("950.0000"))
	raw, err := out.CanonicalJSON()
	if err != nil {
		t.Fatalf("canonical json: %v", err)
	}
	for _, key := range [][]byte{
		[]byte(`"envelope_version":2`),
		[]byte(`"total_cost_usd"`),
		[]byte(`"final_price_usd"`),
		[]byte(`"cost_usd"`),
		[]byte(`"sell_usd"`),
	} {
		if !bytes.Contains(raw, key) {
			t.Fatalf("envelope must contain %s: %s", key, raw)
		}
	}
	if bytes.Contains(raw, []byte(`"sell_original"`)) {
		t.Fatalf("sell_original is not v2 semantics and must be omitted: %s", raw)
	}

	var decoded Output
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("v2 envelope must decode: %v", err)
	}
	if decoded.EnvelopeVersion != EnvelopeVersion2 {
		t.Fatalf("decoded version: got %d", decoded.EnvelopeVersion)
	}
	if err := json.Unmarshal([]byte(`{"envelope_version":3}`), &decoded); err == nil {
		t.Fatal("unknown envelope versions must fail loudly")
	}
}

// Manual edits are USD sells in v2: store sell_usd, derive sell_brl at
// the pinned unspread PTAX USD rate, preserve costs and pins, and mark
// only the edited line.
func TestUSDCanonical_ApplySellEditsUsesPinnedUSD(t *testing.T) {
	out := mustComplete(t, fobTariffInput("950.0000"))
	freightIndex := -1
	for i, line := range out.Lines {
		if line.Category == CategoryIntlFreight && line.ChargeCode == "OCEAN_FREIGHT" {
			freightIndex = i
		}
	}
	if freightIndex < 0 {
		t.Fatalf("freight line missing: %+v", out.Lines)
	}

	edited, err := out.ApplySellEdits(map[int]decimal.Decimal{freightIndex: d("2500.00")}, testPricedAt)
	if err != nil {
		t.Fatalf("apply sell edit: %v", err)
	}
	line := edited.Lines[freightIndex]
	requireMoneyEq(t, "edited sell USD", line.SellUSD, d("2500.00"))
	requireMoneyEq(t, "edited sell BRL", line.SellBRL, d("13250.00")) // 2500 x pinned 5.30
	requireMoneyEq(t, "cost unchanged", line.CostUSD, out.Lines[freightIndex].CostUSD)
	if !hasFlag(t, &line, FlagManualEdit) {
		t.Fatalf("MANUAL_EDIT required: %+v", line.Flags)
	}
	if edited.InputsHash != out.InputsHash {
		t.Fatal("inputs hash must be preserved")
	}
	if len(edited.FXApplied) != len(out.FXApplied) {
		t.Fatalf("FX pins must be preserved: %+v vs %+v", edited.FXApplied, out.FXApplied)
	}
	assertUSDEnvelopeInvariants(t, edited)
}

// A pre-cutover v1 draft must never be edited into mixed semantics. The
// pure engine exposes a typed refusal so the endpoint can map it to 422
// validation_failed rather than crashing or silently reinterpretating.
func TestUSDCanonical_ApplySellEditsRefusesV1(t *testing.T) {
	legacy := Output{
		EnvelopeVersion: EnvelopeVersion1,
		Status:          StatusComplete,
		Lines: []Line{{
			Category: CategoryIntlFreight, Group: GroupInternationalFreight,
			ChargeCode: "OCEAN", Currency: "USD", OriginalAmount: d("1000"),
			SellOriginal: d("1150"), FXRateUsed: d("5"), CostBRL: d("5000"), SellBRL: d("5750"),
		}},
	}
	_, err := legacy.ApplySellEdits(map[int]decimal.Decimal{0: d("1200")}, testPricedAt)
	if !errors.Is(err, ErrLegacyEnvelopeEdit) {
		t.Fatalf("v1 edit must return ErrLegacyEnvelopeEdit, got %v", err)
	}
}
