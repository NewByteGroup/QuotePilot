package pricing

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Spec 2026-11-28 export matrix: blocks A (origin, incl. coleta), B
// (international freight), C (declared insurance), D (destination
// charges). Freight, surcharges and FX reuse the exact import
// machinery; CIF base, terminal bands and customs FX never run.

// exportTariffRow is tariffRow stamped on the export lane BRSSZ -> CNSHA.
func exportTariffRow(id, batch uuid.UUID, carrier string, cat ChargeCategory, code, ccy, net string) TariffCandidate {
	r := tariffRow(id, batch, carrier, cat, code, ccy, net)
	r.OriginLOCODE = "BRSSZ"
	r.DestLOCODE = "CNSHA"
	return r
}

// fobExportInput: FOB FCL export RFQ BRSSZ -> CNSHA — the Brazilian
// exporter owes block A only. Three origin-side rows (origin THC, DU-E
// dispatch, BL fee) price; the stray freight/surcharge rows belong to
// the buyer under FOB and must never become lines.
func fobExportInput() Input {
	in := fobFCLInput()
	in.Direction = DirectionExport
	in.OriginLOCODE = "BRSSZ"
	in.DestLOCODE = "CNSHA"
	in.FXRates = usdRates()
	in.Tariffs = []TariffCandidate{
		exportTariffRow(testUUID1, testUUID2, "AGENT", ChargeOriginCharge, "THC_ORI", "BRL", "900.0000"),
		exportTariffRow(testUUID3, testUUID2, "AGENT", ChargeCustoms, "DUE_DISPATCH", "BRL", "550.0000"),
		exportTariffRow(testUUID4, testUUID2, "CARRIER", ChargeTerminal, "BL_FEE", "USD", "60.0000"),
		exportTariffRow(testUUID5, testUUID2, "MSC", ChargeOceanFreight, "OCEAN_FREIGHT", "USD", "800.0000"),
		exportTariffRow(testUUID6, testUUID2, "HAPAG", ChargeSurcharge, "BAF", "USD", "120.0000"),
	}
	return in
}

// cfrExportInput adds freight to the FOB base: CFR owes A + B, so the
// freight and surcharge rows price too.
func cfrExportInput() Input {
	in := fobExportInput()
	in.Incoterm = IncotermCFR
	return in
}

// cifExportInput owes A + B + C: DeclaredInsurance feeds block C.
func cifExportInput() Input {
	in := cfrExportInput()
	in.Incoterm = IncotermCIF
	in.DeclaredInsurance = &Money{Amount: d("300.00"), Currency: "USD"}
	return in
}

// dapExportInput owes all four blocks: adds destination rows (a tariff
// and a scoped fixed fee) to the CIF base input.
func dapExportInput() Input {
	in := cifExportInput()
	in.Incoterm = IncotermDAP
	in.Tariffs = append(in.Tariffs,
		exportTariffRow(testUUID2, testUUID2, "AGENT", ChargeDestinationCharge, "DEST_DELIVERY", "USD", "400.0000"))
	in.FixedFees = []FixedFee{
		{ChargeCode: "DEST_DOC", Category: CategoryDestinationCharges, Amount: d("50.00"), Currency: "USD"},
	}
	return in
}

// The export matrix table (spec §export matrix): EXW exits early as
// nothing payable, every other Incoterm opens its four-block set.
func TestExportMatrix_OpensBlocksPerIncoterm(t *testing.T) {
	cases := []struct {
		inc  Incoterm
		want groups
	}{
		{IncotermFOB, groups{origin: true}},
		{IncotermFAS, groups{origin: true}},
		{IncotermFCA, groups{origin: true}},
		{IncotermCFR, groups{origin: true, freight: true}},
		{IncotermCPT, groups{origin: true, freight: true}},
		{IncotermCIF, groups{origin: true, freight: true, insurance: true}},
		{IncotermCIP, groups{origin: true, freight: true, insurance: true}},
		{IncotermDAP, groups{origin: true, freight: true, insurance: true, destination: true}},
		{IncotermDPU, groups{origin: true, freight: true, insurance: true, destination: true}},
		{IncotermDDP, groups{origin: true, freight: true, insurance: true, destination: true}},
	}
	for _, tc := range cases {
		in := fobFCLInput()
		in.Direction = DirectionExport
		in.Incoterm = tc.inc
		requireGroups(t, in, tc.want)
	}
}

// EXW export is the DDP-import mirror: COMPLETE, zero lines,
// EXPORTER_PAYABLE_NONE — and never IMPORT_MATRIX_ONLY.
func TestExport_EXWCompletesWithZeroLines(t *testing.T) {
	in := fobExportInput()
	in.Incoterm = IncotermEXW
	in.Tariffs = nil // nothing is payable: no rows are needed
	out := mustComplete(t, in)
	if len(out.Lines) != 0 {
		t.Fatalf("EXW export must emit zero lines: %+v", out.Lines)
	}
	if !hasAssumption(out, AssumptionExporterPayableNone) {
		t.Fatalf("EXPORTER_PAYABLE_NONE required: %v", out.Assumptions)
	}
	if hasAssumption(out, AssumptionImportMatrixOnly) {
		t.Fatal("export output must not carry IMPORT_MATRIX_ONLY")
	}
}

// CFR export owes A + B: the freight and surcharge rows price on the
// shared machinery — freight marked up, surcharge at carrier FX.
func TestExport_CFRPricesOriginAndFreight(t *testing.T) {
	out := mustComplete(t, cfrExportInput())
	requireLine(t, out.Lines, CategoryOriginCharges, "THC_ORI")
	requireLine(t, out.Lines, CategoryOriginCharges, "DUE_DISPATCH")
	requireLine(t, out.Lines, CategoryOriginCharges, "BL_FEE")
	freight := requireLine(t, out.Lines, CategoryIntlFreight, "OCEAN_FREIGHT")
	requireMoneyEq(t, "freight cost", freight.CostBRL, d("8649.60")) // 1632 USD x pinned 5.30
	requireMoneyEq(t, "freight sell", freight.SellBRL, d("9947.04")) // 1876.80 USD x pinned 5.30
	requireLine(t, out.Lines, CategorySurcharge, "BAF")
	if findLine(out.Lines, CategoryInsurance, "INSURANCE") != nil {
		t.Fatal("CFR export has no block C")
	}
	if !hasAssumption(out, AssumptionNoInsuranceLine) {
		t.Fatalf("closed block C keeps NO_INSURANCE_LINE: %v", out.Assumptions)
	}
}

// CIF export adds block C: the declared premium is a pass-through line
// flagged DECLARED_BASIS priced at PTAX (it is not carrier-charged).
func TestExport_CIFDeclaredInsurancePrices(t *testing.T) {
	out := mustComplete(t, cifExportInput())
	ins := requireLine(t, out.Lines, CategoryInsurance, "INSURANCE")
	if !hasFlag(t, ins, FlagDeclaredBasis) {
		t.Fatalf("declared insurance must flag DECLARED_BASIS: %+v", ins)
	}
	requireMoneyEq(t, "insurance cost", ins.CostBRL, d("1590.00")) // 300 x PTAX 5.30
	requireMoneyEq(t, "insurance sell", ins.SellBRL, d("1590.00")) // pass-through
	if ins.Group != GroupLocalFees {
		t.Fatalf("insurance must map to LOCAL_FEES: %+v", ins)
	}
	if hasAssumption(out, AssumptionNoInsuranceLine) {
		t.Fatal("an open, priced block C drops NO_INSURANCE_LINE")
	}
}

// Nil declared insurance while the matrix opens C is absent input —
// never a silent zero.
func TestExport_CIFMissingDeclaredInsurance(t *testing.T) {
	in := cifExportInput()
	in.DeclaredInsurance = nil
	out := mustPrice(t, in)
	if out.Status != StatusIncomplete {
		t.Fatalf("INCOMPLETE expected: %+v", out)
	}
	if !hasReason(out, ReasonMissingDeclaredInsurance) {
		t.Fatalf("MISSING_DECLARED_INSURANCE expected: %v", out.Reasons)
	}
}

// DAP export owes all four blocks: destination tariffs and scoped fixed
// fees land on DESTINATION_CHARGES; no duties assumption without DDP.
func TestExport_DAPPricesAllFourBlocks(t *testing.T) {
	out := mustComplete(t, dapExportInput())
	requireLine(t, out.Lines, CategoryDestinationCharges, "DEST_DELIVERY")
	fee := requireLine(t, out.Lines, CategoryDestinationCharges, "DEST_DOC")
	if fee.SourceType != SourceOrgFixedRule {
		t.Fatalf("destination fixed fee source: %+v", fee)
	}
	if fee.Group != GroupLocalFees {
		t.Fatalf("destination charges must map to LOCAL_FEES: %+v", fee)
	}
	if hasAssumption(out, AssumptionExportDutiesAsDestination) {
		t.Fatal("EXPORT_DUTIES_AS_DESTINATION is DDP-only")
	}
}

// An empty required destination pool is a MISSING_TARIFF_GROUP gap.
func TestExport_DAPEmptyDestinationPoolIsGap(t *testing.T) {
	in := dapExportInput()
	rows := make([]TariffCandidate, 0, len(in.Tariffs))
	for _, r := range in.Tariffs {
		if r.ChargeCategory != ChargeDestinationCharge {
			rows = append(rows, r)
		}
	}
	in.Tariffs = rows
	in.FixedFees = nil
	out := mustPrice(t, in)
	if !hasReason(out, reasonMissingTariffGroup(string(CategoryDestinationCharges))) {
		t.Fatalf("MISSING_TARIFF_GROUP:DESTINATION_CHARGES expected: %v", out.Reasons)
	}
}

// DDP export: block D carries the destination import duties —
// modeled as DESTINATION_CHARGE rows, recorded by the assumption.
func TestExport_DDPDutiesAsDestination(t *testing.T) {
	in := dapExportInput()
	in.Incoterm = IncotermDDP
	out := mustComplete(t, in)
	if !hasAssumption(out, AssumptionExportDutiesAsDestination) {
		t.Fatalf("EXPORT_DUTIES_AS_DESTINATION required: %v", out.Assumptions)
	}
	requireLine(t, out.Lines, CategoryDestinationCharges, "DEST_DELIVERY")
}

// Export block A keeps pre-carriage rows: the coleta is part of the
// exporter's origin scope and records the in-scope assumption when it
// actually prices.
func TestExport_PreCarriagePricesIntoOriginBlock(t *testing.T) {
	in := fobExportInput()
	in.Tariffs = append(in.Tariffs,
		exportTariffRow(testUUID2, testUUID2, "AGENT", ChargeOriginCharge, "INLAND", "BRL", "800.0000"))
	out := mustComplete(t, in)
	requireLine(t, out.Lines, CategoryOriginCharges, "INLAND")
	if !hasAssumption(out, AssumptionExportPreCarriage) {
		t.Fatalf("EXPORT_PRE_CARRIAGE_IN_SCOPE required: %v", out.Assumptions)
	}
	if slices.Contains(out.Warnings, "skipped out-of-MVP pre-carriage charge INLAND") {
		t.Fatal("an in-scope coleta row must not carry the skip warning")
	}
}

// The same scoping applies to org fixed fees on block A.
func TestExport_PreCarriageFixedFeePriced(t *testing.T) {
	in := fobExportInput()
	in.FixedFees = []FixedFee{
		{ChargeCode: "INLAND_HAULAGE", Category: CategoryOriginCharges, Amount: d("300.00"), Currency: "BRL"},
	}
	out := mustComplete(t, in)
	requireLine(t, out.Lines, CategoryOriginCharges, "INLAND_HAULAGE")
	if !hasAssumption(out, AssumptionExportPreCarriage) {
		t.Fatalf("EXPORT_PRE_CARRIAGE_IN_SCOPE required: %v", out.Assumptions)
	}
}

// Pre-carriage codes on categories that do not feed block A keep the
// out-of-MVP skip for export too — a pre-carriage surcharge is still
// not in scope.
func TestExport_PreCarriageOutsideFeedersStillSkips(t *testing.T) {
	in := cfrExportInput()
	in.Tariffs = append(in.Tariffs,
		exportTariffRow(testUUID2, testUUID2, "CARRIER", ChargeSurcharge, "INLAND_BAF", "USD", "50.0000"))
	out := mustComplete(t, in)
	if findLine(out.Lines, CategorySurcharge, "INLAND_BAF") != nil {
		t.Fatal("a pre-carriage surcharge must not price for export")
	}
	if !slices.Contains(out.Warnings, "skipped out-of-MVP pre-carriage charge INLAND_BAF") {
		t.Fatalf("the skip must warn: %v", out.Warnings)
	}
	if hasAssumption(out, AssumptionExportPreCarriage) {
		t.Fatal("no coleta priced: the assumption must not fire")
	}
}

// Empty required pools report their own reasons for export too.
func TestExport_EmptyRequiredPoolsReportReasons(t *testing.T) {
	in := fobExportInput()
	in.Tariffs = nil
	out := mustPrice(t, in)
	if !hasReason(out, reasonMissingTariffGroup(string(CategoryOriginCharges))) {
		t.Fatalf("MISSING_TARIFF_GROUP:ORIGIN_CHARGES expected: %v", out.Reasons)
	}

	in = cfrExportInput()
	rows := make([]TariffCandidate, 0, len(in.Tariffs))
	for _, r := range in.Tariffs {
		if r.ChargeCategory != ChargeOceanFreight {
			rows = append(rows, r)
		}
	}
	in.Tariffs = rows
	out = mustPrice(t, in)
	if !hasReason(out, reasonMissingTariffGroup(string(CategoryIntlFreight))) {
		t.Fatalf("MISSING_TARIFF_GROUP:INTL_FREIGHT expected: %v", out.Reasons)
	}
}

// Import-only concepts never run for export: a pinned band, declared
// freight and a missing customs rate produce no terminal line, no
// customs FX resolution and no CUSTOMS_RATE_UNCONFIRMED assumption.
func TestExport_NoImportOnlyConcepts(t *testing.T) {
	in := cifExportInput()
	in.DeclaredFreight = &Money{Amount: d("1500.00"), Currency: "USD"}
	in.Snapshots = []FeeBand{band("CNSHA", "0", "999999999", 5, "1400.0000")}
	out := mustComplete(t, in)
	if findLine(out.Lines, CategoryTerminalStorage, "TERMINAL_STORAGE") != nil {
		t.Fatal("terminal bands are import-only")
	}
	for _, l := range out.Lines {
		if l.Category == CategoryCustomsDispatch {
			t.Fatalf("customs rows feed block A, never CUSTOMS_DISPATCH: %+v", l)
		}
	}
	if hasAssumption(out, AssumptionCustomsRateUnconfirmed) {
		t.Fatal("customs FX is import-only: the assumption must not fire")
	}
}

// An insurance-scoped org fixed fee joins open block C like any pool's
// scoped fees.
func TestExport_InsuranceFixedFeeJoinsBlockC(t *testing.T) {
	in := cifExportInput()
	in.FixedFees = []FixedFee{
		{ChargeCode: "INS_HANDLING", Category: CategoryInsurance, Amount: d("25.00"), Currency: "BRL"},
	}
	out := mustComplete(t, in)
	requireLine(t, out.Lines, CategoryInsurance, "INS_HANDLING")
}

// AIR export prices block B on the shared chargeable-kg machinery.
func TestExport_AIRPricesAirFreight(t *testing.T) {
	in := airFCAInput()
	in.Direction = DirectionExport
	in.Incoterm = IncotermCPT
	in.OriginLOCODE = "BRSSZ"
	in.DestLOCODE = "CNSHA"
	in.FXRates = usdRates()
	freight := exportTariffRow(testUUID1, testUUID2, "AIRLINE", ChargeAirFreight, "AIR_FREIGHT", "USD", "3.5000")
	freight.Modal = ModalAIR
	freight.EquipmentOrUnit = "AWB"
	origin := exportTariffRow(testUUID3, testUUID2, "AGENT", ChargeOriginCharge, "THC_ORI", "USD", "250.0000")
	origin.Modal = ModalAIR
	origin.EquipmentOrUnit = "AWB"
	in.Tariffs = []TariffCandidate{freight, origin}
	out := mustComplete(t, in)
	if !hasAssumption(out, AssumptionAirFactor) {
		t.Fatalf("AIR_FACTOR_166_67 required: %v", out.Assumptions)
	}
	requireLine(t, out.Lines, CategoryIntlFreight, "AIR_FREIGHT")
	requireLine(t, out.Lines, CategoryOriginCharges, "THC_ORI")
}

// INSURANCE and DESTINATION_CHARGES are valid org fixed-fee categories
// since spec 2026-11-28.
func TestValidate_AcceptsExportFixedFeeCategories(t *testing.T) {
	for _, cat := range []Category{CategoryInsurance, CategoryDestinationCharges} {
		in := fobFCLInput()
		in.FixedFees = []FixedFee{
			{ChargeCode: "FEE", Category: cat, Amount: d("10.00"), Currency: "BRL"},
		}
		if err := in.validate(); err != nil {
			t.Fatalf("category %s must validate: %v", cat, err)
		}
	}
}

// The insurance line's amount is the declared premium — zero is a
// known zero, not absent input (PR15 semantics).
func TestExport_ZeroDeclaredInsuranceIsKnownZero(t *testing.T) {
	in := cifExportInput()
	in.DeclaredInsurance = &Money{Amount: decimal.Zero, Currency: "USD"}
	out := mustComplete(t, in)
	ins := requireLine(t, out.Lines, CategoryInsurance, "INSURANCE")
	requireMoneyEq(t, "zero premium", ins.CostBRL, d("0"))
}
