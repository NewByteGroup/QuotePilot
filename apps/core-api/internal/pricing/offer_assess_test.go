package pricing

import "testing"

// Offer coverage and consumability gates. Kept separate from freight
// selection tests so each file stays focused and below the repo size cap.

func TestAssessOffer_AirFreightChargeMakesOfferUnusable(t *testing.T) {
	in := freightInput()
	in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
		oceanCharge("2500.00", "40HC"),
		offerCharge(ChargeAirFreight, "AIR_FREIGHT", "300.00", "USD", "40HC"))
	v := assessOffer(in, &groups{freight: true})
	if v.usable != nil || !v.incomplete {
		t.Fatalf("an air charge inside an FCL offer must fail closed: %+v", v)
	}
}

// Only equipment-matching charges poison the offer: a TERMINAL line for
// a different equipment unit is a no-op, exactly like coverage matching.
func TestAssessOffer_OtherEquipmentTerminalChargeStaysUsable(t *testing.T) {
	in := freightInput()
	in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
		oceanCharge("2500.00", "40HC"),
		offerCharge(ChargeTerminal, "THC20", "300.00", "USD", "20DV"))
	v := assessOffer(in, &groups{freight: true})
	if v.usable == nil {
		t.Fatalf("a charge for another equipment must not poison: %+v", v)
	}
}

// Pre-carriage follows the existing out-of-MVP skip path even when the
// connector could not classify it beyond OTHER; it must not poison the
// whole offer before preCarriageSkips can emit its warning.
func TestAssessOffer_PreCarriageOtherChargeDoesNotPoison(t *testing.T) {
	in := freightInput()
	in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
		oceanCharge("2500.00", "40HC"),
		offerCharge(ChargeOther, "INLAND", "300.00", "USD", "40HC"))
	v := assessOffer(in, &groups{freight: true})
	if v.usable == nil {
		t.Fatalf("pre-carriage must use the skip path, not poison the offer: %+v", v)
	}
}

// On export the terminal and destination categories are payable (blocks
// A and D), so those charges stay consumable; OTHER never is.
func TestAssessOffer_ExportConsumesTerminalAndDestination(t *testing.T) {
	in := freightInput()
	in.Direction = DirectionExport
	in.Incoterm = IncotermCFR
	in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
		oceanCharge("2500.00", "40HC"),
		offerCharge(ChargeOriginCharge, "THC_ORI", "280.00", "USD", "40HC"),
		offerCharge(ChargeTerminal, "BL_FEE", "60.00", "USD", "40HC"),
		offerCharge(ChargeDestinationCharge, "DEST_DELIVERY", "400.00", "USD", "40HC"))
	v := assessOffer(in, &groups{origin: true, freight: true})
	if v.usable == nil {
		t.Fatalf("export pools consume terminal and destination: %+v", v)
	}
}

func TestAssessOffer_ExportOtherChargeIsUnusable(t *testing.T) {
	in := freightInput()
	in.Direction = DirectionExport
	in.Incoterm = IncotermCFR
	in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
		oceanCharge("2500.00", "40HC"),
		offerCharge(ChargeOriginCharge, "THC_ORI", "280.00", "USD", "40HC"),
		offerCharge(ChargeOther, "ZZZ99", "300.00", "USD", "40HC"))
	v := assessOffer(in, &groups{origin: true, freight: true})
	if v.usable != nil || !v.incomplete {
		t.Fatalf("OTHER is unconsumable in every direction: %+v", v)
	}
}

// A normal consumable offer — ocean freight plus a surcharge — must
// never be rejected by the unconsumable-charge guard.
func TestAssessOffer_ConsumableChargesStayUsable(t *testing.T) {
	in := freightInput()
	in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
		oceanCharge("2500.00", "40HC"),
		offerCharge(ChargeSurcharge, "BAF", "150.00", "USD", "40HC"))
	v := assessOffer(in, &groups{freight: true})
	if v.usable == nil {
		t.Fatalf("a consumable offer must stay usable: %+v", v)
	}
}

// On import the TERMINAL and DESTINATION_CHARGE categories are
// unconsumable like OTHER — import terminal fees come from public
// bands and destination charges are an export-only block — so each
// makes the offer incomplete at the coverage gate.
func TestAssessOffer_ImportTerminalAndDestinationAreUnusable(t *testing.T) {
	for _, cat := range []ChargeCategory{ChargeTerminal, ChargeDestinationCharge} {
		in := freightInput()
		in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
			oceanCharge("2500.00", "40HC"),
			offerCharge(cat, "EXTRA_FEE", "300.00", "USD", "40HC"))
		v := assessOffer(in, &groups{freight: true})
		if v.usable != nil || !v.incomplete {
			t.Fatalf("an equipment-matching %s charge must fail closed on import: %+v", cat, v)
		}
	}
}

// The guard leaves the EXW/FCA strict-coverage path intact: an offer
// carrying freight plus origin charges stays usable under FCA, the
// mirror of the EXW case above.
func TestAssessOffer_OriginCoverageUnderFCAIsUsable(t *testing.T) {
	in := freightInput()
	in.Incoterm = IncotermFCA
	in.CarrierOffer = testOffer(testUUID4, ts(2026, 11, 20, 0, 0),
		oceanCharge("2500.00", "40HC"),
		offerCharge(ChargeOriginCharge, "THC_ORI", "280.00", "USD", "40HC"))
	v := assessOffer(in, &groups{origin: true, freight: true})
	if v.usable == nil {
		t.Fatalf("offer covering freight+origin must be usable under FCA: %+v", v)
	}
}
