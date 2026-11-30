// Package pricing is the deterministic pricing engine: it turns one
// extracted RFQ plus resolved org parameters, tariff candidates, pinned
// snapshots and FX rates into the exact quote lines a customer sees.
//
// Architecture rules 5 and 6 (AGENTS.md): the package is pure — no I/O,
// no clock reads, no randomness, no map iteration reaching Output — and
// every money operation uses shopspring/decimal. A float here is a bug.
//
// Governing spec: docs/specs/2026-11-10-pricing-engine-v1.3.md.
package pricing

import (
	"time"

	"github.com/shopspring/decimal"
)

// Direction mirrors the extraction contract (RFC-004).
type Direction string

const (
	DirectionImport Direction = "IMPORT"
	DirectionExport Direction = "EXPORT"
)

// Modal mirrors app.freight_modal. LCL is a valid enum value but outside
// the MVP (spec §3): it prices as INCOMPLETE, never as an error.
type Modal string

const (
	ModalFCL Modal = "FCL"
	ModalLCL Modal = "LCL"
	ModalAIR Modal = "AIR"
)

// Incoterm mirrors Incoterms 2020, all eleven values.
type Incoterm string

const (
	IncotermEXW Incoterm = "EXW"
	IncotermFCA Incoterm = "FCA"
	IncotermFAS Incoterm = "FAS"
	IncotermFOB Incoterm = "FOB"
	IncotermCFR Incoterm = "CFR"
	IncotermCIF Incoterm = "CIF"
	IncotermCPT Incoterm = "CPT"
	IncotermCIP Incoterm = "CIP"
	IncotermDAP Incoterm = "DAP"
	IncotermDPU Incoterm = "DPU"
	IncotermDDP Incoterm = "DDP"
)

// known reports whether the value is one of the eleven Incoterms 2020.
func (i Incoterm) known() bool {
	switch i {
	case IncotermEXW, IncotermFCA, IncotermFAS, IncotermFOB, IncotermCFR,
		IncotermCIF, IncotermCPT, IncotermCIP, IncotermDAP, IncotermDPU,
		IncotermDDP:
		return true
	default:
		return false
	}
}

// Category mirrors app.quote_line_category: the groups a quote line can
// belong to, also used to sort Output.Lines (asc, then charge_code).
type Category string

const (
	CategoryIntlFreight     Category = "INTL_FREIGHT"
	CategoryOriginCharges   Category = "ORIGIN_CHARGES"
	CategoryTerminalStorage Category = "TERMINAL_STORAGE_THC"
	CategoryCustomsDispatch Category = "CUSTOMS_DISPATCH"
	CategorySurcharge       Category = "SURCHARGE"
	// INSURANCE and DESTINATION_CHARGES serve the export matrix's blocks
	// C and D (spec 2026-11-28 §export): the declared international
	// insurance premium and the destination-side charges (incl. DDP
	// duties). Import rows never carry them.
	CategoryInsurance          Category = "INSURANCE"
	CategoryDestinationCharges Category = "DESTINATION_CHARGES"
)

// PayloadGroup is the customer-facing payload grouping (RFC-001 §5,
// pilot meeting 2026-11-16): the quote is grouped and totalled in each
// original currency under three buckets — international freight, local
// fees and service taxes. SERVICE_TAXES exists in the vocabulary but
// stays empty today: service taxes on the agency fee are decided
// business-wise, but their rates and basis are not in Input — tax
// lines land in this group only once those are fixed.
type PayloadGroup string

const (
	GroupInternationalFreight PayloadGroup = "INTERNATIONAL_FREIGHT"
	GroupLocalFees            PayloadGroup = "LOCAL_FEES"
	GroupServiceTaxes         PayloadGroup = "SERVICE_TAXES"
)

// payloadGroup maps a line category to its customer-facing payload
// group: INTL_FREIGHT stands alone; every local charge — origin
// charges, terminal/storage, customs dispatch, carrier surcharges, and
// the export-only insurance and destination blocks — lands in
// LOCAL_FEES. No category maps to SERVICE_TAXES yet.
func payloadGroup(cat Category) PayloadGroup {
	if cat == CategoryIntlFreight {
		return GroupInternationalFreight
	}
	return GroupLocalFees
}

// ChargeCategory mirrors app.charge_category on private tariff rows and
// carrier offer charges: what the money is for, before the engine maps
// it to a quote line group.
type ChargeCategory string

const (
	ChargeOceanFreight      ChargeCategory = "OCEAN_FREIGHT"
	ChargeAirFreight        ChargeCategory = "AIR_FREIGHT"
	ChargeSurcharge         ChargeCategory = "SURCHARGE"
	ChargeOriginCharge      ChargeCategory = "ORIGIN_CHARGE"
	ChargeDestinationCharge ChargeCategory = "DESTINATION_CHARGE"
	ChargeTerminal          ChargeCategory = "TERMINAL"
	ChargeCustoms           ChargeCategory = "CUSTOMS"
	ChargeOther             ChargeCategory = "OTHER"
)

// ChargeBasis mirrors app.charge_basis (0019): how a private tariff row
// is rated — flat per shipment (PER_PROCESS), per container, per
// weight-or-measure (PER_WM, the LCL/AIR convention) or per kilogram.
type ChargeBasis string

const (
	BasisPerProcess   ChargeBasis = "PER_PROCESS"
	BasisPerContainer ChargeBasis = "PER_CONTAINER"
	BasisPerWM        ChargeBasis = "PER_WM"
	BasisPerKg        ChargeBasis = "PER_KG"
)

// SourceType mirrors app.line_source_type.
type SourceType string

const (
	SourcePrivateTariff   SourceType = "PRIVATE_TARIFF"
	SourceFirecrawlPublic SourceType = "FIRECRAWL_PUBLIC"
	SourceOrgFixedRule    SourceType = "ORG_FIXED_RULE"
	SourceManualOverride  SourceType = "MANUAL_OVERRIDE"
	SourceCarrierOffer    SourceType = "CARRIER_OFFER"
)

// Status is the engine verdict: COMPLETE means every required group was
// priced; INCOMPLETE carries machine-readable Reasons (spec §2).
type Status string

const (
	StatusComplete   Status = "COMPLETE"
	StatusIncomplete Status = "INCOMPLETE"
)

// Reason is a machine-readable gap code (spec §9). Parameterised codes
// embed their subject: MISSING_TARIFF_GROUP:INTL_FREIGHT, MISSING_FX:USD.
type Reason string

const (
	ReasonMissingTerminalBand    Reason = "MISSING_TERMINAL_BAND"
	ReasonMissingCargoValue      Reason = "MISSING_CARGO_VALUE"
	ReasonMissingCustomsFX       Reason = "MISSING_CUSTOMS_FX"
	ReasonMissingDeclaredFreight Reason = "MISSING_DECLARED_FREIGHT"
	// MISSING_DECLARED_INSURANCE fires when the export matrix opens
	// block C (CIF/CIP/D-family) but Input.DeclaredInsurance is nil.
	ReasonMissingDeclaredInsurance Reason = "MISSING_DECLARED_INSURANCE"
	ReasonNoUsableOffer            Reason = "NO_USABLE_OFFER"
	// Deprecated: export RFQs price through exportMatrix since spec
	// 2026-11-28; the const stays for readers of pre-matrix outputs.
	ReasonExportMatrixOpen Reason = "EXPORT_MATRIX_OPEN"
	ReasonSeaIncotermOnAir Reason = "SEA_INCOTERM_ON_AIR"
	ReasonModalOutOfMVP    Reason = "MODAL_OUT_OF_MVP"
)

// reasonMissingTariffGroup reports a required group that produced no
// line. what is the line category or freight charge category (spec §9).
func reasonMissingTariffGroup(what string) Reason {
	return Reason("MISSING_TARIFF_GROUP:" + what)
}

// reasonMissingFX reports a currency with no resolvable rate.
func reasonMissingFX(currency string) Reason {
	return Reason("MISSING_FX:" + currency)
}

// Assumption records an open-question default the engine applied, so the
// audit view never shows a silent choice (spec §9).
type Assumption string

const (
	AssumptionImportMatrixOnly       Assumption = "IMPORT_MATRIX_ONLY"
	AssumptionStorageFirstPeriodOnly Assumption = "STORAGE_FIRST_PERIOD_ONLY"
	AssumptionCustomsRateUnconfirmed Assumption = "CUSTOMS_RATE_UNCONFIRMED"
	AssumptionPTAXPrevBusinessDay    Assumption = "PTAX_PREV_BUSINESS_DAY_SELL"
	AssumptionNoInsuranceLine        Assumption = "NO_INSURANCE_LINE"
	AssumptionAirFactor              Assumption = "AIR_FACTOR_166_67"
	// TAXES_EXCLUDED: taxes are excluded from the price today — the
	// SERVICE_TAXES payload group exists in the shape but carries no
	// lines until the ISS/CBS/IOF rates and basis are decided.
	AssumptionTaxesExcluded       Assumption = "TAXES_EXCLUDED"
	AssumptionDDPNothingPayable   Assumption = "DDP_NOTHING_PAYABLE"
	AssumptionOfferStrictCoverage Assumption = "OFFER_STRICT_COVERAGE"
	// Export matrix assumptions (spec 2026-11-28):
	// EXPORTER_PAYABLE_NONE marks the EXW early completion — the
	// exporter sells goods only and owes no cost block.
	AssumptionExporterPayableNone Assumption = "EXPORTER_PAYABLE_NONE"
	// EXPORT_PRE_CARRIAGE_IN_SCOPE records that a pre-carriage-coded
	// row priced into block A — factory pickup (coleta) is inside the
	// exporter's origin scope for export, unlike import.
	AssumptionExportPreCarriage Assumption = "EXPORT_PRE_CARRIAGE_IN_SCOPE"
	// EXPORT_DUTIES_AS_DESTINATION marks DDP export: destination import
	// duties are modeled as DESTINATION_CHARGE rows inside block D —
	// there is no separate duty estimation (spec out-of-scope).
	AssumptionExportDutiesAsDestination Assumption = "EXPORT_DUTIES_AS_DESTINATION"
	// AIR_ALL_IN_RATE marks an all-in AIR freight winner (RFC-001 §air
	// export formula, spec 2026-11-28): the per-kg rate bundles FSC/SSC,
	// so separate fuel/security surcharge lines are not billed.
	AssumptionAirAllInRate Assumption = "AIR_ALL_IN_RATE"
)

// Line flag vocabulary (spec §9), applied to Line.Flags.
const (
	FlagFXFallback       = "FX_FALLBACK"
	FlagStaleFX          = "STALE_FX"
	FlagMinMarkupApplied = "MIN_MARKUP_APPLIED"
	FlagOfferExpired     = "OFFER_EXPIRED"
	FlagDeclaredBasis    = "DECLARED_BASIS"
	// AIR_BREAK_EVEN marks a freight line billed at the next higher
	// break's minimum weight because it priced cheaper (RFC-001 §air
	// export formula: "92 kg may bill as 100 kg").
	FlagAirBreakEven = "AIR_BREAK_EVEN"
	// AIR_MIN_APPLIED marks a freight line whose billed amount is the
	// ladder's flat MIN charge — the minimum floor bound, or the whole
	// charge on a MIN-only ladder.
	FlagAirMinApplied = "AIR_MIN_APPLIED"
	// MANUAL_EDIT marks a line whose sell was set by an analyst edit
	// (POST /quotes/{id}/edit, issue #122) rather than by the engine —
	// the audit view can tell hand-tuned sells from priced ones.
	FlagManualEdit = "MANUAL_EDIT"
)

// FX source keys the worker writes on FXRate rows (spec §6).
const (
	FXSourceCarrier = "CARRIER"
	FXSourcePTAX    = "PTAX"
	FXSourceCustoms = "CUSTOMS"
)

// Money is an amount in a specific ISO-4217 currency.
type Money struct {
	Amount   decimal.Decimal `json:"amount"`
	Currency string          `json:"currency"`
}

// FXRate is one pinned exchange rate, keyed by (Source, Currency, Date).
// Rate converts one unit of Currency into BRL (NUMERIC(10,6)).
type FXRate struct {
	Source   string          `json:"source"`
	Currency string          `json:"currency"`
	Date     time.Time       `json:"date"`
	Rate     decimal.Decimal `json:"rate"`
}
