package pricing

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// Canonical FX tests (spec 2026-12-01 D2/D6): PTAX previous business
// day inside the inclusive 14-day window is the only conversion source;
// carrier spread lives on the numerator; USD is always the denominator
// pin for non-zero payable lines.

func ptaxOnlyInput() Input {
	in := fobFCLInput()
	in.FXRates = []FXRate{
		{Source: FXSourcePTAX, Currency: "USD", Date: testPrevBD, Rate: d("5.300000")},
	}
	return in
}

func TestResolve_USDCarrierSpreadCancelsPivotLegs(t *testing.T) {
	fxr := newFXResolver(ptaxOnlyInput())
	conv, flags, ok := fxr.resolve(true, "USD")
	if !ok {
		t.Fatal("carrier USD conversion must resolve")
	}
	requireMoneyEq(t, "legacy numerator", conv.legacyRate, d("5.406")) // 5.30 x 1.02
	requireMoneyEq(t, "USD amount uplifted once", conv.usd(d("100")), d("102"))
	if len(flags) != 0 {
		t.Fatalf("fresh PTAX pins must not flag: %v", flags)
	}
}

func TestResolve_NonCarrierUsesPTAXWithoutSpread(t *testing.T) {
	in := ptaxOnlyInput()
	in.FXRates = append(in.FXRates,
		FXRate{Source: FXSourcePTAX, Currency: "EUR", Date: testPrevBD, Rate: d("6.100000")})
	fxr := newFXResolver(in)
	conv, flags, ok := fxr.resolve(false, "EUR")
	if !ok {
		t.Fatal("EUR conversion must resolve")
	}
	requireMoneyEq(t, "legacy numerator", conv.legacyRate, d("6.100000"))
	requireMoneyEq(t, "pivot", conv.usd(d("120")).Round(2), d("138.11")) // 120 x 6.10 / 5.30
	if len(flags) != 0 {
		t.Fatalf("no flags expected: %v", flags)
	}
}

func TestResolve_BRLNeedsOnlyTheUSDDenominator(t *testing.T) {
	fxr := newFXResolver(ptaxOnlyInput())
	conv, _, ok := fxr.resolve(true, "BRL")
	if !ok {
		t.Fatal("BRL conversion must resolve with the USD pin")
	}
	requireMoneyEq(t, "BRL numerator", conv.legacyRate, decimal.NewFromInt(1))
	requireMoneyEq(t, "BRL pivot", conv.usd(d("530")), d("100"))
	for _, pin := range fxr.appliedRates() {
		if pin.Currency == "BRL" {
			t.Fatalf("BRL has no numerator pin: %+v", fxr.appliedRates())
		}
	}
}

func TestResolve_BRLMissingUSDDenominatorFails(t *testing.T) {
	in := ptaxOnlyInput()
	in.FXRates = nil
	fxr := newFXResolver(in)
	if _, _, ok := fxr.resolve(true, "BRL"); ok {
		t.Fatal("BRL conversion still requires the USD denominator")
	}
	miss := fxr.missingCurrencies()
	if len(miss) != 1 || miss[0] != "USD" {
		t.Fatalf("USD must be recorded missing: %v", miss)
	}
}

func TestResolve_MissingCurrencyRecorded(t *testing.T) {
	fxr := newFXResolver(ptaxOnlyInput())
	if _, _, ok := fxr.resolve(false, "EUR"); ok {
		t.Fatal("no EUR rate must fail resolution")
	}
	miss := fxr.missingCurrencies()
	if len(miss) != 1 || miss[0] != "EUR" {
		t.Fatalf("EUR must be recorded missing: %v", miss)
	}
}

func TestResolve_StaleRateFlagged(t *testing.T) {
	in := ptaxOnlyInput()
	// Wednesday 2026-11-04 is inside the 14-day window but eight business
	// days before Monday 2026-11-16, so the audit line carries STALE_FX.
	in.FXRates[0].Date = day(2026, 11, 4)
	fxr := newFXResolver(in)
	_, flags, ok := fxr.resolve(false, "USD")
	if !ok {
		t.Fatal("an in-window stale rate must still resolve")
	}
	if len(flags) != 1 || flags[0] != FlagStaleFX {
		t.Fatalf("STALE_FX expected: %v", flags)
	}
}

func TestResolve_PrevBusinessDayRateIsNeverStale(t *testing.T) {
	fxr := newFXResolver(ptaxOnlyInput())
	_, flags, ok := fxr.resolve(false, "USD")
	if !ok || len(flags) != 0 {
		t.Fatalf("prev-business-day rate must not be stale: %v", flags)
	}
}

func TestResolve_TargetAndWindowAreExact(t *testing.T) {
	in := ptaxOnlyInput()
	in.FXRates = []FXRate{
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 11, 2), Rate: d("5.100000")},  // inclusive floor
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 11, 12), Rate: d("5.200000")}, // newest valid
		{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 11, 14), Rate: d("9.900000")}, // newer than target
	}
	fxr := newFXResolver(in)
	conv, _, ok := fxr.resolve(false, "USD")
	if !ok || !conv.denominator.Equal(d("5.200000")) {
		t.Fatalf("newest row at or below prev business day must win: %+v", conv)
	}

	in.FXRates = []FXRate{{Source: FXSourcePTAX, Currency: "USD", Date: day(2026, 11, 1), Rate: d("5.100000")}}
	fxr = newFXResolver(in)
	if _, _, ok := fxr.resolve(false, "USD"); ok {
		t.Fatal("the day before the inclusive 14-day boundary must not resolve")
	}
}

func TestResolve_CarrierAndCustomsRowsNeverParticipate(t *testing.T) {
	in := ptaxOnlyInput()
	in.FXRates = []FXRate{
		{Source: FXSourceCarrier, Currency: "USD", Date: testPrevBD, Rate: d("5.400000")},
		{Source: FXSourceCustoms, Currency: "USD", Date: testPrevBD, Rate: d("5.350000")},
	}
	fxr := newFXResolver(in)
	if _, _, ok := fxr.resolve(true, "USD"); ok {
		t.Fatal("CARRIER/CUSTOMS rows must not substitute for PTAX")
	}
}

func TestPrevBusinessDay(t *testing.T) {
	cases := []struct {
		name string
		in   time.Time
		want time.Time
	}{
		{"monday->friday", day(2026, 11, 16), day(2026, 11, 13)},
		{"sunday->friday", day(2026, 11, 15), day(2026, 11, 13)},
		{"saturday->friday", day(2026, 11, 14), day(2026, 11, 13)},
		{"wednesday->tuesday", day(2026, 11, 18), day(2026, 11, 17)},
	}
	for _, tc := range cases {
		if got := prevBusinessDay(tc.in); !got.Equal(tc.want) {
			t.Fatalf("%s: got %s want %s", tc.name, got, tc.want)
		}
	}
}

func TestBusinessDaysBetween(t *testing.T) {
	if got := businessDaysBetween(day(2026, 11, 13), day(2026, 11, 16)); got != 1 {
		t.Fatalf("Fri->Mon: got %d", got)
	}
	if got := businessDaysBetween(day(2026, 11, 4), day(2026, 11, 16)); got != 8 {
		t.Fatalf("Wed->Mon: got %d", got)
	}
	if got := businessDaysBetween(testQuoteDate, testQuoteDate); got != 0 {
		t.Fatalf("same day: got %d", got)
	}
}

func TestAppliedRates_DedupedSortedAndPTAXOnly(t *testing.T) {
	fxr := newFXResolver(ptaxOnlyInput())
	if _, _, ok := fxr.resolve(true, "USD"); !ok {
		t.Fatal("carrier conversion must resolve")
	}
	if _, _, ok := fxr.resolve(false, "USD"); !ok {
		t.Fatal("non-carrier conversion must resolve")
	}
	got := fxr.appliedRates()
	if len(got) != 2 {
		t.Fatalf("spread and unspread uses of one PTAX row dedupe to 2: %+v", got)
	}
	for _, pin := range got {
		if pin.Source != FXSourcePTAX || pin.Currency != "USD" {
			t.Fatalf("unexpected pin: %+v", pin)
		}
	}
	if !got[0].Spread.IsZero() || !got[1].Spread.Equal(d("0.0200")) {
		t.Fatalf("spread-zero pin must sort before the spread pin: %+v", got)
	}
}
