package pricing

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Spec 2026-11-28 §AIR export weight breaks + break-even and RFC-001
// §air export formula: a party's AIR_FREIGHT rows for one charge code
// form a bracket ladder (MIN, -45, +45, +100, +300, +500, +1000); the
// bracket covering chargeable_kg prices rate x kg, the break-even check
// may re-bill at the next higher break's minimum, and the MIN row is the
// flat minimum charge. Break-less AIR rows keep whole-shipment per-kg
// pricing; an all_in winner suppresses bundled FSC/SSC lines.

var (
	airUUID7  = uid("77777777-7777-7777-7777-777777777777")
	airUUID8  = uid("88888888-8888-8888-8888-888888888888")
	airUUID9  = uid("99999999-9999-9999-9999-999999999999")
	airUUID10 = uid("10101010-1010-1010-1010-101010101010")
)

// airExportInput returns a CPT AIR export on BRSSZ -> CNSHA (blocks A+B
// open): USD rates plus one origin feeder row, so freight is the only
// group a test must cover for COMPLETE.
func airExportInput() Input {
	in := airFCAInput()
	in.Direction = DirectionExport
	in.Incoterm = IncotermCPT
	in.OriginLOCODE = "BRSSZ"
	in.DestLOCODE = "CNSHA"
	in.FXRates = usdRates()
	in.Tariffs = []TariffCandidate{
		airExportRow(testUUID3, "AGENT", ChargeOriginCharge, "THC_ORI", "USD", "250.0000"),
	}
	return in
}

// airExportRow stamps an AIR modal row on the export lane.
func airExportRow(id uuid.UUID, carrier string, cat ChargeCategory, code, ccy, net string) TariffCandidate {
	r := exportTariffRow(id, testUUID2, carrier, cat, code, ccy, net)
	r.Modal = ModalAIR
	r.EquipmentOrUnit = "AWB"
	return r
}

// airBreakRow is airExportRow for an AIR_FREIGHT ladder row.
func airBreakRow(id uuid.UUID, carrier, net, brk string) TariffCandidate {
	r := airExportRow(id, carrier, ChargeAirFreight, "AIR_FREIGHT", "USD", net)
	r.WeightBreak = brk
	return r
}

// fullLadder is one carrier's complete break ladder; the rates keep the
// applicable bracket cheaper than the next break's minimum product at
// every boundary kg in the table.
func fullLadder() []TariffCandidate {
	return []TariffCandidate{
		airBreakRow(testUUID1, "AIRLINE", "4.0000", "-45"),
		airBreakRow(testUUID4, "AIRLINE", "4.5000", "+45"),
		airBreakRow(testUUID5, "AIRLINE", "4.0000", "+100"),
		airBreakRow(testUUID6, "AIRLINE", "3.6000", "+300"),
		airBreakRow(airUUID7, "AIRLINE", "3.3000", "+500"),
		airBreakRow(airUUID8, "AIRLINE", "3.0000", "+1000"),
	}
}

// The break whose bracket covers chargeable_kg prices the shipment —
// brackets are half-open at the next break's minimum (44 < 45 <= kg,
// 100 lands on +100, the top bracket is unbounded).
func TestAirBreak_BracketCoversChargeable(t *testing.T) {
	cases := []struct {
		kg     string
		wantID uuid.UUID // the billed row
		want   string    // billed USD net
	}{
		{"44", testUUID1, "176.00"},   // -45: 44 x 4.00
		{"45", testUUID4, "202.50"},   // +45: 45 x 4.50
		{"100", testUUID5, "400.00"},  // +100: 100 x 4.00
		{"300", testUUID6, "1080.00"}, // +300: 300 x 3.60
		{"500", airUUID7, "1650.00"},  // +500: 500 x 3.30
		{"1000", airUUID8, "3000.00"}, // +1000: 1000 x 3.00
	}
	for _, tc := range cases {
		in := airExportInput()
		in.GrossKg = d(tc.kg)
		in.VolumeM3 = d("0")
		in.Tariffs = append(in.Tariffs, fullLadder()...)
		out := mustComplete(t, in)
		l := requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
		requireMoneyEq(t, "kg "+tc.kg+" billed net", l.OriginalAmount, d(tc.want))
		if l.PrivateTariffID == nil || *l.PrivateTariffID != tc.wantID {
			t.Fatalf("kg %s must pin the covering break row: %+v", tc.kg, l.PrivateTariffID)
		}
	}
}

// The operator's "pulo do gato": 92 kg bills as 100 kg when the next
// break's minimum product is cheaper — the line pins the +100 row it
// derives from and carries AIR_BREAK_EVEN.
func TestAirBreak_BreakEvenBillsAsNextBreakMin(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("92")
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs,
		airBreakRow(testUUID1, "AIRLINE", "4.2000", "+45"),
		airBreakRow(testUUID4, "AIRLINE", "3.5000", "+100"))
	out := mustComplete(t, in)
	l := requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	// 92 x 4.20 = 386.40 vs 100 x 3.50 = 350.00 -> bill as 100 kg.
	requireMoneyEq(t, "break-even net", l.OriginalAmount, d("350.00"))
	if !hasFlag(t, l, FlagAirBreakEven) {
		t.Fatalf("AIR_BREAK_EVEN required: %+v", l)
	}
	if l.PrivateTariffID == nil || *l.PrivateTariffID != testUUID4 {
		t.Fatalf("the billed amount derives from the +100 row: %+v", l.PrivateTariffID)
	}
}

// The cheaper-of-the-two rule cuts both ways: when the next break's
// minimum product costs more, the applicable bracket's own product
// bills and no flag is set.
func TestAirBreak_ApplicableWinsWhenNextBreakCostsMore(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("92")
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs,
		airBreakRow(testUUID1, "AIRLINE", "4.0000", "+45"),
		airBreakRow(testUUID4, "AIRLINE", "4.5000", "+100"))
	out := mustComplete(t, in)
	l := requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	// 92 x 4.00 = 368.00 vs 100 x 4.50 = 450.00 -> own bracket wins.
	requireMoneyEq(t, "applicable net", l.OriginalAmount, d("368.00"))
	if hasFlag(t, l, FlagAirBreakEven) {
		t.Fatalf("no break-even when the applicable product wins: %+v", l)
	}
	if l.PrivateTariffID == nil || *l.PrivateTariffID != testUUID1 {
		t.Fatalf("the +45 row must pin: %+v", l.PrivateTariffID)
	}
}

// A MIN row is the flat minimum charge: when its amount floors the
// computed charge it bills instead and carries AIR_MIN_APPLIED.
func TestAirBreak_MinRowFloorsTheCharge(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("30")
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs,
		airBreakRow(testUUID1, "AIRLINE", "400.0000", "MIN"),
		airBreakRow(testUUID4, "AIRLINE", "4.0000", "-45"),
		airBreakRow(testUUID5, "AIRLINE", "4.5000", "+45"))
	out := mustComplete(t, in)
	l := requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	// -45: 30 x 4.00 = 120; next +45 min: 202.50; the 400 MIN binds.
	requireMoneyEq(t, "min-floored net", l.OriginalAmount, d("400.00"))
	if !hasFlag(t, l, FlagAirMinApplied) {
		t.Fatalf("AIR_MIN_APPLIED required: %+v", l)
	}
	if l.PrivateTariffID == nil || *l.PrivateTariffID != testUUID1 {
		t.Fatalf("the MIN row must pin: %+v", l.PrivateTariffID)
	}
}

// A MIN-only ladder still prices: the flat minimum is the whole charge,
// and it is also the fallback when no bracket covers the weight.
func TestAirBreak_MinOnlyLadderPricesFlat(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("10")
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs, airBreakRow(testUUID1, "AIRLINE", "250.0000", "MIN"))
	out := mustComplete(t, in)
	l := requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	requireMoneyEq(t, "flat min", l.OriginalAmount, d("250.00"))

	in = airExportInput()
	in.GrossKg = d("50") // under the only bracket's range
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs,
		airBreakRow(testUUID1, "AIRLINE", "250.0000", "MIN"),
		airBreakRow(testUUID4, "AIRLINE", "4.0000", "+100"))
	out = mustComplete(t, in)
	l = requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	requireMoneyEq(t, "min fallback", l.OriginalAmount, d("250.00"))
	if !hasFlag(t, l, FlagAirMinApplied) {
		t.Fatalf("AIR_MIN_APPLIED required: %+v", l)
	}
}

// A ladder whose brackets do not cover the chargeable weight and that
// carries no MIN cannot bill: no panic, no invented price — the freight
// group reports its missing reason like any empty pool.
func TestAirBreak_MissingBracketCoverageIsGap(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("50")
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs, airBreakRow(testUUID1, "AIRLINE", "4.0000", "+100"))
	out := mustPrice(t, in)
	if out.Status != StatusIncomplete {
		t.Fatalf("INCOMPLETE expected: %+v", out)
	}
	if !hasReason(out, reasonMissingTariffGroup(string(ChargeAirFreight))) {
		t.Fatalf("MISSING_TARIFF_GROUP:AIR_FREIGHT expected: %v", out.Reasons)
	}
	if findLine(out.Lines, CategoryIntlFreight, "AIR_FREIGHT") != nil {
		t.Fatal("an uncovered ladder must emit no freight line")
	}
}

// An AIR row with no weight_break keeps the whole-shipment chargeable-kg
// pricing — the spec's fallback for break-less lanes.
func TestAirBreak_NoBreakRowKeepsWholeShipmentPricing(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("100")
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs,
		airExportRow(testUUID1, "AIRLINE", ChargeAirFreight, "AIR_FREIGHT", "USD", "3.5000"))
	out := mustComplete(t, in)
	l := requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	requireMoneyEq(t, "per-kg net", l.OriginalAmount, d("350.00"))
	if hasFlag(t, l, FlagAirBreakEven) || hasFlag(t, l, FlagAirMinApplied) {
		t.Fatalf("a break-less row carries no ladder flags: %+v", l)
	}
}

// The chargeable weight the ladder prices against is the shared
// volumetric-aware figure: 0.7 m3 x 166.67 = 116.669 kg pushes a 40 kg
// gross shipment into the +100 bracket.
func TestAirBreak_ChargeableWeightUsesVolumetric(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("40")
	in.VolumeM3 = d("0.7")
	in.Tariffs = append(in.Tariffs,
		airBreakRow(testUUID1, "AIRLINE", "4.0000", "-45"),
		airBreakRow(testUUID4, "AIRLINE", "4.0000", "+100"))
	out := mustComplete(t, in)
	l := requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	requireMoneyEq(t, "volumetric net", l.OriginalAmount, d("466.68")) // 116.669 x 4.00
	if l.PrivateTariffID == nil || *l.PrivateTariffID != testUUID4 {
		t.Fatalf("volumetric must land in +100: %+v", l.PrivateTariffID)
	}
}

// Each party's ladder prices as one option; ladders compete per charge
// code like every other group — the cheaper billed charge wins and the
// losing ladder is the audit alternative.
func TestAirBreak_LaddersCompeteAcrossCarriers(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("92")
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs,
		// A: 92 x 4.20 = 386.40 vs 100 x 3.50 = 350 -> bills 350.
		airBreakRow(testUUID1, "AIRLINE_A", "4.2000", "+45"),
		airBreakRow(testUUID4, "AIRLINE_A", "3.5000", "+100"),
		// B: 92 x 5.00 = 460 vs 100 x 6.00 = 600 -> bills 460.
		airBreakRow(testUUID5, "AIRLINE_B", "5.0000", "+45"),
		airBreakRow(testUUID6, "AIRLINE_B", "6.0000", "+100"))
	out := mustComplete(t, in)
	l := requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	requireMoneyEq(t, "cheapest ladder wins", l.OriginalAmount, d("350.00"))
	alt := findLine(out.Alternatives, CategoryIntlFreight, "AIR_FREIGHT")
	if alt == nil || !alt.OriginalAmount.Equal(d("460.00")) {
		t.Fatalf("the losing ladder's billed charge is the alternative: %+v", out.Alternatives)
	}
}

// An all-in winner bundles FSC/SSC into its per-kg rate: the fuel and
// security surcharge lines are suppressed entirely (never alternatives
// either), non-bundled surcharges still bill, and the output records
// AIR_ALL_IN_RATE plus a per-code warning.
func TestAirBreak_AllInSuppressesBundledSurcharges(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("50")
	in.VolumeM3 = d("0")
	freight := airBreakRow(testUUID1, "AIRLINE", "4.0000", "+45")
	freight.AllIn = true
	in.Tariffs = append(in.Tariffs,
		freight,
		airExportRow(testUUID4, "AIRLINE", ChargeSurcharge, "FSC", "USD", "100.0000"),
		airExportRow(testUUID5, "AIRLINE", ChargeSurcharge, "SSC", "USD", "80.0000"),
		airExportRow(testUUID6, "AIRLINE", ChargeSurcharge, "WAR", "USD", "60.0000"))
	out := mustComplete(t, in)
	if findLine(out.Lines, CategorySurcharge, "FSC") != nil ||
		findLine(out.Lines, CategorySurcharge, "SSC") != nil {
		t.Fatalf("bundled surcharges must not bill under an all-in rate: %+v", out.Lines)
	}
	if findLine(out.Alternatives, CategorySurcharge, "FSC") != nil {
		t.Fatal("a bundled surcharge is not a losing option either")
	}
	requireLine(t, out.Lines, CategorySurcharge, "WAR")
	if !hasAssumption(out, AssumptionAirAllInRate) {
		t.Fatalf("AIR_ALL_IN_RATE required: %v", out.Assumptions)
	}
	for _, code := range []string{"FSC", "SSC"} {
		if !slices.Contains(out.Warnings, "all-in air rate: bundled surcharge "+code+" not billed") {
			t.Fatalf("suppression must warn for %s: %v", code, out.Warnings)
		}
	}
}

// The same suppression applies to surcharge-scoped org fixed fees.
func TestAirBreak_AllInSuppressesBundledFixedFees(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("50")
	in.VolumeM3 = d("0")
	freight := airBreakRow(testUUID1, "AIRLINE", "4.0000", "+45")
	freight.AllIn = true
	in.Tariffs = append(in.Tariffs, freight)
	in.FixedFees = []FixedFee{
		{ChargeCode: "FUEL_SURCHARGE", Category: CategorySurcharge, Amount: d("90.00"), Currency: "USD"},
		{ChargeCode: "SCREENING", Category: CategorySurcharge, Amount: d("25.00"), Currency: "USD"},
	}
	out := mustComplete(t, in)
	if findLine(out.Lines, CategorySurcharge, "FUEL_SURCHARGE") != nil {
		t.Fatal("a fuel-surcharge fixed fee must not bill under all-in")
	}
	requireLine(t, out.Lines, CategorySurcharge, "SCREENING")
}

// A non-all-in winner leaves the surcharge pool untouched and records
// no all-in assumption.
func TestAirBreak_NotAllInKeepsSurcharges(t *testing.T) {
	in := airExportInput()
	in.GrossKg = d("50")
	in.VolumeM3 = d("0")
	in.Tariffs = append(in.Tariffs,
		airBreakRow(testUUID1, "AIRLINE", "4.0000", "+45"),
		airExportRow(testUUID4, "AIRLINE", ChargeSurcharge, "FSC", "USD", "100.0000"))
	out := mustComplete(t, in)
	requireLine(t, out.Lines, CategorySurcharge, "FSC")
	if hasAssumption(out, AssumptionAirAllInRate) {
		t.Fatal("no all-in winner: AIR_ALL_IN_RATE must not fire")
	}
	if len(out.Warnings) != 0 {
		t.Fatalf("no suppression without all-in: %v", out.Warnings)
	}
}

// weight_break extends the tariff natural key: each bracket versions
// independently — a newer +45 row supersedes only +45, never +100.
func TestResolveTariffs_WeightBreaksVersionIndependently(t *testing.T) {
	old := airBreakRow(testUUID1, "AIRLINE", "9.0000", "+45")
	newer := airBreakRow(testUUID4, "AIRLINE", "4.0000", "+45")
	newer.CreatedAt = ts(2026, 11, 12, 9, 0)
	stable := airBreakRow(testUUID5, "AIRLINE", "3.5000", "+100")
	got := resolveTariffs([]TariffCandidate{old, newer, stable}, testQuoteDate, testPricedAt)
	if len(got) != 2 {
		t.Fatalf("each break is its own natural key: %+v", got)
	}
	byBreak := map[string]decimal.Decimal{}
	for _, r := range got {
		byBreak[r.WeightBreak] = r.NetAmount
	}
	requireMoneyEq(t, "+45 latest wins", byBreak["+45"], d("4.0000"))
	requireMoneyEq(t, "+100 untouched", byBreak["+100"], d("3.5000"))
}
