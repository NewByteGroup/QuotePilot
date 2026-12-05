package pricing

import (
	"bytes"
	"testing"

	"github.com/shopspring/decimal"
)

// Envelope-v2 commercial payload tests (spec 2026-12-01): groups are
// canonical commercial groups in USD, original currency is provenance
// only, and sell_original is absent from the writer shape.

func findGroup(gs []GroupTotal, g PayloadGroup, ccy string) *GroupTotal {
	for i := range gs {
		if gs[i].Group == g && gs[i].Currency == ccy {
			return &gs[i]
		}
	}
	return nil
}

func requireGroup(t *testing.T, gs []GroupTotal, g PayloadGroup, ccy string) *GroupTotal {
	t.Helper()
	gt := findGroup(gs, g, ccy)
	if gt == nil {
		t.Fatalf("group total %s/%s missing in %+v", g, ccy, gs)
	}
	return gt
}

func TestPayload_PassThroughSellIsCanonicalCost(t *testing.T) {
	out := mustComplete(t, fobTariffInput("950.0000"))
	customs := requireLine(t, out.Lines, CategoryCustomsDispatch, "CUSTOMS_CLEARANCE")
	if customs.Group != GroupLocalFees {
		t.Fatalf("customs must map to LOCAL_FEES, got %s", customs.Group)
	}
	requireMoneyEq(t, "source provenance", customs.OriginalAmount, d("450"))
	requireMoneyEq(t, "canonical pass-through cost", customs.CostUSD, d("84.91"))
	requireMoneyEq(t, "canonical pass-through sell", customs.SellUSD, customs.CostUSD)
}

func TestPayload_MarkedUpFreightSellIsUSD(t *testing.T) {
	out := mustComplete(t, fobTariffInput("950.0000"))
	freight := requireLine(t, out.Lines, CategoryIntlFreight, "OCEAN_FREIGHT")
	requireMoneyEq(t, "cost USD", freight.CostUSD, d("1938.00")) // 1900 x 1.02 spread
	requireMoneyEq(t, "sell USD", freight.SellUSD, d("2228.70")) // x 1.15 markup
	requireMoneyEq(t, "derived sell BRL", freight.SellBRL, d("11812.11"))
}

func TestPayload_MinMarkupFloorIsNativeUSD(t *testing.T) {
	in := fobTariffInput("800.0000")
	in.MinMarkupUSD = dp("400.00")
	out := mustComplete(t, in)
	freight := requireLine(t, out.Lines, CategoryIntlFreight, "OCEAN_FREIGHT")
	requireMoneyEq(t, "floor sell USD", freight.SellUSD, d("2432.00")) // 1632 + 800
	requireMoneyEq(t, "derived floor sell BRL", freight.SellBRL, d("12889.60"))
}

// mixedCurrencyInput: USD freight + EUR surcharge + BRL local fees. The
// group rollup must collapse to one canonical USD total per payload
// group, never one total per original currency.
func mixedCurrencyInput() Input {
	in := fobTariffInput("950.0000")
	in.FXRates = append(in.FXRates,
		FXRate{Source: FXSourcePTAX, Currency: "EUR", Date: testPrevBD, Rate: d("6.100000")})
	for i := range in.Tariffs {
		if in.Tariffs[i].ChargeCategory == ChargeSurcharge {
			in.Tariffs[i].Currency = "EUR"
		}
	}
	return in
}

func TestPayload_GroupsAreCanonicalUSD(t *testing.T) {
	out := mustComplete(t, mixedCurrencyInput())
	want := []GroupTotal{
		{Group: GroupInternationalFreight, Currency: "USD", Cost: d("1938.00"), Sell: d("2228.70")},
		{Group: GroupLocalFees, Currency: "USD", Cost: d("489.94"), Sell: d("489.94")},
	}
	if len(out.Groups) != len(want) {
		t.Fatalf("expected %d canonical groups, got %+v", len(want), out.Groups)
	}
	for i, w := range want {
		got := out.Groups[i]
		if got.Group != w.Group || got.Currency != w.Currency {
			t.Fatalf("groups[%d] = %s/%s, want %s/%s", i, got.Group, got.Currency, w.Group, w.Currency)
		}
		requireMoneyEq(t, "group cost", got.Cost, w.Cost)
		requireMoneyEq(t, "group sell", got.Sell, w.Sell)
	}
	assertGroupSumsMatchLines(t, out)
}

// assertGroupSumsMatchLines proves every canonical GroupTotal equals
// the sum of its payable lines' canonical amounts — alternatives never
// feed it.
func assertGroupSumsMatchLines(t *testing.T, out Output) {
	t.Helper()
	for _, gt := range out.Groups {
		var cost, sell decimal.Decimal
		for _, l := range out.Lines {
			if l.Group == gt.Group {
				cost = cost.Add(l.CostUSD)
				sell = sell.Add(l.SellUSD)
			}
		}
		requireMoneyEq(t, string(gt.Group)+" cost", gt.Cost, cost)
		requireMoneyEq(t, string(gt.Group)+" sell", gt.Sell, sell)
	}
}

func TestPayload_IncompleteStillCarriesGroups(t *testing.T) {
	in := fobTariffInput("950.0000")
	in.Snapshots = nil
	out := mustPrice(t, in)
	if out.Status != StatusIncomplete {
		t.Fatalf("INCOMPLETE expected: %+v", out)
	}
	freight := requireGroup(t, out.Groups, GroupInternationalFreight, "USD")
	requireMoneyEq(t, "freight group cost", freight.Cost, d("1938.00"))
	requireMoneyEq(t, "freight group sell", freight.Sell, d("2228.70"))
	assertGroupSumsMatchLines(t, out)
}

func TestPayload_EarlyExitSerializesEmptyGroups(t *testing.T) {
	for _, name := range []string{"EXW_EXPORT", "DDP"} {
		in := fobFCLInput()
		if name == "EXW_EXPORT" {
			in.Direction = DirectionExport
			in.Incoterm = IncotermEXW
		} else {
			in.Incoterm = IncotermDDP
		}
		out := mustPrice(t, in)
		if out.Groups == nil || len(out.Groups) != 0 {
			t.Fatalf("%s: groups must be an empty slice, got %+v", name, out.Groups)
		}
		b, err := out.CanonicalJSON()
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		if !bytes.Contains(b, []byte(`"groups":[]`)) {
			t.Fatalf("%s: payload must serialize \"groups\":[]: %s", name, b)
		}
	}
}

// devinCentInput: three identical USD 1,000.03 offer freight lines. The
// canonical USD aggregate rounds once and allocates residual cents so
// the customer-visible lines sum exactly.
func devinCentInput() Input {
	in := fobFCLInput()
	in.FXRates = usdRates()
	in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
		oceanCharge("1000.03", "40HC"),
		oceanCharge("1000.03", "40HC"),
		oceanCharge("1000.03", "40HC"),
	)
	in.Tariffs = []TariffCandidate{
		tariffRow(testUUID6, testUUID2, "AGENT", ChargeCustoms, "CUSTOMS_CLEARANCE", "BRL", "450.0000"),
	}
	in.Snapshots = []FeeBand{band("BRSSZ", "0", "100000", 5, "1400.0000")}
	return in
}

func TestPayload_FreightSellUSDCentsAllocateExactly(t *testing.T) {
	out := mustComplete(t, devinCentInput())
	freight := freightLines(out.Lines)
	if len(freight) != 3 {
		t.Fatalf("three freight lines expected: %+v", out.Lines)
	}
	requireMoneyEq(t, "line0 sell", freight[0].SellUSD, d("1173.03"))
	requireMoneyEq(t, "line1 sell", freight[1].SellUSD, d("1173.04"))
	requireMoneyEq(t, "line2 sell", freight[2].SellUSD, d("1173.04"))
	var sumUSD decimal.Decimal
	for _, l := range freight {
		sumUSD = sumUSD.Add(l.SellUSD)
	}
	requireMoneyEq(t, "sum of allocated sells", sumUSD, d("3519.11"))
	group := requireGroup(t, out.Groups, GroupInternationalFreight, "USD")
	requireMoneyEq(t, "group sell", group.Sell, d("3519.11"))
}

// OriginalAmount is provenance in v2: it remains the source-currency
// net, including sub-cent source precision. Canonical rounding applies
// only to cost_usd/sell_usd materializations.
func TestPayload_SubCentNetsRemainProvenance(t *testing.T) {
	in := dapInput()
	in.Tariffs = nil
	in.FixedFees = []FixedFee{
		{ChargeCode: "FEE_A", Category: CategoryCustomsDispatch, Amount: d("10.0050"), Currency: "BRL"},
		{ChargeCode: "FEE_B", Category: CategoryCustomsDispatch, Amount: d("20.0050"), Currency: "BRL"},
	}
	out := mustComplete(t, in)
	feeA := requireLine(t, out.Lines, CategoryCustomsDispatch, "FEE_A")
	feeB := requireLine(t, out.Lines, CategoryCustomsDispatch, "FEE_B")
	requireMoneyEq(t, "fee A provenance", feeA.OriginalAmount, d("10.005"))
	requireMoneyEq(t, "fee B provenance", feeB.OriginalAmount, d("20.005"))
	requireMoneyEq(t, "fee A canonical", feeA.CostUSD, d("1.89"))
	requireMoneyEq(t, "fee B canonical", feeB.CostUSD, d("3.77"))
	group := requireGroup(t, out.Groups, GroupLocalFees, "USD")
	requireMoneyEq(t, "group canonical cost", group.Cost, feeA.CostUSD.Add(feeB.CostUSD))
}

func TestPayload_CanonicalJSONDeterministicV2Shape(t *testing.T) {
	in := exwGoldenInput()
	a, b := mustPrice(t, in), mustPrice(t, in)
	ba, _ := a.CanonicalJSON()
	bb, _ := b.CanonicalJSON()
	if !bytes.Equal(ba, bb) {
		t.Fatalf("two runs must produce byte-identical output:\n%s\n%s", ba, bb)
	}
	for _, key := range [][]byte{
		[]byte(`"envelope_version":2`),
		[]byte(`"groups":[{"group":"INTERNATIONAL_FREIGHT"`),
		[]byte(`"cost_usd"`),
		[]byte(`"sell_usd"`),
	} {
		if !bytes.Contains(ba, key) {
			t.Fatalf("canonical payload must contain %s: %s", key, ba)
		}
	}
	if bytes.Contains(ba, []byte(`"sell_original"`)) {
		t.Fatalf("v2 must omit sell_original: %s", ba)
	}
}
