package pricing

import (
	"slices"
	"testing"

	"github.com/shopspring/decimal"
)

// Charge-basis rating tests (PER_PROCESS/PER_CONTAINER/PER_WM/PER_KG).

func TestTariffCandsFor_PerProcessKeepsFlatNet(t *testing.T) {
	in := freightInput()
	r := tariffRow(testUUID1, testUUID2, "AGENT", ChargeOriginCharge, "THC_ORI", "BRL", "250.0000")
	got := tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	if len(got) != 1 || !got[0].net.Equal(d("250.0000")) {
		t.Fatalf("PER_PROCESS must keep the flat amount: %+v", got)
	}
	if len(got[0].flags) != 0 {
		t.Fatalf("the default basis carries no flag: %+v", got[0].flags)
	}
}

func TestTariffCandsFor_PerContainerMultiplies(t *testing.T) {
	in := freightInput() // 2 x 40HC
	r := tariffRow(testUUID1, testUUID2, "AGENT", ChargeOriginCharge, "THC_ORI", "BRL", "250.0000")
	r.ChargeBasis = BasisPerContainer
	got := tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	if len(got) != 1 || !got[0].net.Equal(d("500.0000")) {
		t.Fatalf("PER_CONTAINER must price 250 x 2: %+v", got)
	}
	if !slices.Contains(got[0].flags, "PER_CONTAINER:2") {
		t.Fatalf("the audit flag must name basis and multiplier: %+v", got[0].flags)
	}
}

func TestTariffCandsFor_PerWMPicksTheHeavierSide(t *testing.T) {
	in := freightInput() // 18000 kg = 18 t vs 54 m3 -> volume wins
	r := tariffRow(testUUID1, testUUID2, "AGENT", ChargeOriginCharge, "THC_ORI", "BRL", "10.0000")
	r.ChargeBasis = BasisPerWM
	got := tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	if len(got) != 1 || !got[0].net.Equal(d("540.0000")) {
		t.Fatalf("PER_WM must rate the measure side (54 > 18 t): %+v", got)
	}
	// The weight side wins when it is the heavier leg.
	in.GrossKg, in.VolumeM3 = d("60000.000"), d("10.000")
	got = tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	if len(got) != 1 || !got[0].net.Equal(d("600.0000")) {
		t.Fatalf("PER_WM must rate the weight side (60 t > 10): %+v", got)
	}
}

func TestTariffCandsFor_PerKgMultiplies(t *testing.T) {
	in := freightInput() // 18000 kg gross
	r := tariffRow(testUUID1, testUUID2, "AGENT", ChargeOriginCharge, "HANDLING", "BRL", "0.5000")
	r.ChargeBasis = BasisPerKg
	got := tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	if len(got) != 1 || !got[0].net.Equal(d("9000.0000")) {
		t.Fatalf("PER_KG must rate gross kilos: %+v", got)
	}
	if !slices.Contains(got[0].flags, "PER_KG:18000") {
		t.Fatalf("the audit flag must name basis and multiplier: %+v", got[0].flags)
	}
}

func TestBasisNet_MinAmountFloorsTheProduct(t *testing.T) {
	in := freightInput()
	r := tariffRow(testUUID1, testUUID2, "AGENT", ChargeOriginCharge, "THC_ORI", "BRL", "100.0000")
	r.ChargeBasis = BasisPerContainer
	r.MinAmount = dp("300.0000")
	got := tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	if len(got) != 1 || !got[0].net.Equal(d("300.0000")) {
		t.Fatalf("min_amount must floor 100 x 2: %+v", got)
	}
	// Above the floor the computed product wins.
	r.MinAmount = dp("150.0000")
	got = tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	if len(got) != 1 || !got[0].net.Equal(d("200.0000")) {
		t.Fatalf("the product must win above the floor: %+v", got)
	}
}

// A nil or zero cargo metric is a zero quantity, not a missing tariff:
// the row still prices — to min_amount when set, else to zero — and the
// pool stays non-empty, so the group never reports MISSING_TARIFF_GROUP.
func TestBasisNet_ZeroMetricsStillCountsAsARow(t *testing.T) {
	in := freightInput()
	in.GrossKg, in.VolumeM3 = decimal.Zero, decimal.Zero
	r := tariffRow(testUUID1, testUUID2, "AGENT", ChargeOriginCharge, "THC_ORI", "BRL", "10.0000")
	r.ChargeBasis = BasisPerWM
	r.MinAmount = dp("80.0000")
	got := tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	if len(got) != 1 || !got[0].net.Equal(d("80.0000")) {
		t.Fatalf("zero metrics must resolve to min_amount: %+v", got)
	}
	// Without a minimum the row prices at zero — still a candidate.
	r.MinAmount = nil
	got = tariffCandsFor(ChargeOriginCharge, CategoryOriginCharges, in, []TariffCandidate{r}, newFXResolver(in))
	res := collectGroup(got)
	if len(got) != 1 || len(res.winners) != 1 || !res.winners[0].net.IsZero() {
		t.Fatalf("a zero-priced row is still a row: %+v", res)
	}
}

// Engine level: a PER_KG row on absent cargo lands on its minimum and
// the quote still completes — group-emptiness counts the row, not the
// amount.
func TestPrice_ZeroMetricsRowIsNotAMissingGroup(t *testing.T) {
	in := fobTariffInput("950.0000")
	in.GrossKg = decimal.Zero
	customs := tariffRow(testUUID6, testUUID2, "AGENT", ChargeCustoms, "CUSTOMS_CLEARANCE", "BRL", "2.0000")
	customs.ChargeBasis = BasisPerKg
	customs.MinAmount = dp("50.0000")
	in.Tariffs[2] = customs
	out := mustComplete(t, in)
	l := requireLine(t, out.Lines, CategoryCustomsDispatch, "CUSTOMS_CLEARANCE")
	requireMoneyEq(t, "min-floor line", l.OriginalAmount, d("50.00"))
	if !hasFlag(t, l, "PER_KG:0") {
		t.Fatalf("the basis flag must record the zero multiplier: %+v", l.Flags)
	}
}
