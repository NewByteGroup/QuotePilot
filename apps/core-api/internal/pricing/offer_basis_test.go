package pricing

// The amount_basis marker: a PER_CONTAINER wire offer extends each
// charge by container count exactly once; an unmarked (legacy) offer is
// already a shipment total.

import (
	"testing"
)

func TestGolden_OfferAmountBasisScalesOnce(t *testing.T) {
	t.Run("legacy shipment totals", func(t *testing.T) {
		assertOfferBasisAmounts(t, "", [3]string{"900.00", "100.00", "25.00"})
	})
	t.Run("per container amounts", func(t *testing.T) {
		assertOfferBasisAmounts(t, OfferAmountPerContainer, [3]string{"1800.00", "200.00", "50.00"})
	})
}

func assertOfferBasisAmounts(t *testing.T, basis OfferAmountBasis, want [3]string) {
	t.Helper()
	in := exwGoldenInput()
	in.CarrierOffer.AmountBasis = basis
	in.CarrierOffer.Charges = []OfferCharge{
		oceanCharge("900", "40HC"),
		offerCharge(ChargeOriginCharge, "CMA_ORIGIN", "100", "USD", "40HC"),
		offerCharge(ChargeSurcharge, "CMA_BAF", "25", "USD", "40HC"),
	}
	out := mustComplete(t, in)
	assertCarrierOriginalAmount(t, out, CategoryIntlFreight, "OCEAN_FREIGHT", want[0])
	assertCarrierOriginalAmount(t, out, CategoryOriginCharges, "CMA_ORIGIN", want[1])
	assertCarrierOriginalAmount(t, out, CategorySurcharge, "CMA_BAF", want[2])
}

func assertCarrierOriginalAmount(t *testing.T, out Output, cat Category, code, want string) {
	t.Helper()
	line := requireLine(t, out.Lines, cat, code)
	if line.SourceType != SourceCarrierOffer {
		t.Fatalf("%s source = %s, want carrier offer", code, line.SourceType)
	}
	requireMoneyEq(t, code, line.OriginalAmount, d(want))
}

// The marker participates in the input fingerprint: the same rates with
// different bases represent different shipment costs.
func TestHashInput_OfferAmountBasisChangesHash(t *testing.T) {
	in := exwGoldenInput()
	legacy := hashInput(in)
	in.CarrierOffer.AmountBasis = OfferAmountPerContainer
	if marked := hashInput(in); marked == legacy {
		t.Fatal("amount_basis must change the input hash")
	}
}
