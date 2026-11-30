package pricing

import (
	"errors"
	"time"

	"github.com/shopspring/decimal"
)

// Price is the single entry point (spec §2). It turns one Input into a
// deterministic Output. The returned error is reserved for
// programmer/config problems (spec §4 step 1); data gaps surface as
// Output.Status = INCOMPLETE with machine-readable Reasons.
//
// The clock is injected so the package never reads time itself
// (architecture rule 5); every comparison today runs off the input's
// QuoteDate/PricedAt, so the clock is only required to be non-nil.
//
// Example:
//
//	out, err := Price(input, func() time.Time { return pricedAt })
//	// err != nil -> config bug; out.Status routes the RFQ to
//	// COMPLETE or NEEDS_REVIEW with out.Reasons for the gaps.
func Price(in Input, clock func() time.Time) (Output, error) {
	if clock == nil {
		return Output{}, errors.New("pricing: nil clock")
	}
	if err := in.validate(); err != nil {
		return Output{}, err
	}
	out := Output{Status: StatusComplete, InputsHash: hashInput(in)}
	g, early := requiredGroups(in)
	if early != nil {
		return earlyOutput(out, early), nil
	}
	if in.Direction == DirectionExport {
		return priceExport(in, g, out), nil
	}
	return priceImport(in, g, out), nil
}

// earlyOutput renders non-MVP modals and sea-on-air as INCOMPLETE with
// their reason, and the nothing-payable exits (DDP import, EXW export)
// as COMPLETE with zero lines and their direction's assumption set.
func earlyOutput(out Output, e *earlyExit) Output {
	emptyCollections(&out)
	if e.ddp || e.exw {
		out.Reasons = []Reason{}
		assumps := map[Assumption]struct{}{
			AssumptionTaxesExcluded:   {},
			AssumptionNoInsuranceLine: {},
		}
		if e.ddp {
			assumps[AssumptionDDPNothingPayable] = struct{}{}
			assumps[AssumptionImportMatrixOnly] = struct{}{}
		} else {
			assumps[AssumptionExporterPayableNone] = struct{}{}
		}
		out.Assumptions = sortedSet(assumps)
		return out
	}
	out.Status = StatusIncomplete
	out.Reasons = []Reason{e.reason}
	out.Assumptions = []Assumption{}
	return out
}

// emptyCollections normalizes an early-exit Output's slices to empty
// (never nil) so serialization is deterministic.
func emptyCollections(out *Output) {
	out.Lines = []Line{}
	out.Alternatives = []Line{}
	out.Groups = []GroupTotal{}
	out.Warnings = []string{}
	out.FXApplied = []FXApplied{}
}

// assembly accumulates lines, audit collections and reasons while the
// calculation walks spec §4's order.
type assembly struct {
	in      Input
	fxr     *fxResolver
	lines   []Line
	alts    []Line
	reasons map[Reason]struct{}
	warns   map[string]struct{}
	assumps map[Assumption]struct{}
	// airAllIn records that a winning AIR freight row bundles FSC/SSC:
	// the surcharge pool then drops fuel/security codes so the bundled
	// charges are never billed twice (RFC-001 §air export formula).
	airAllIn bool
}

func (a *assembly) reason(r Reason) { a.reasons[r] = struct{}{} }
func (a *assembly) warn(w string)   { a.warns[w] = struct{}{} }
func (a *assembly) assume(s ...Assumption) {
	for _, x := range s {
		a.assumps[x] = struct{}{}
	}
}

// priceImport implements spec §4 steps 2-9 for the import matrix.
func priceImport(in Input, g *groups, out Output) Output {
	a := newAssembly(in)
	resolved := a.resolvedTariffs()
	verdict := assessOffer(in, g)
	if verdict.offer != nil && !verdict.ignored {
		a.assume(AssumptionOfferStrictCoverage)
	}
	a.offerWarnings(verdict)
	a.preCarriageSkips(verdict, g)
	freightWinners := a.buildFreight(g, resolved, verdict)
	a.buildPassThroughGroups(g, resolved, verdict)
	a.buildTerminal(g, freightWinners)
	a.finishReasonsAndAssumptions()
	return a.render(out)
}

// priceExport implements the export matrix's four blocks (spec
// 2026-11-28): A origin (incl. coleta), B freight on the exact import
// machinery, C declared insurance, D destination charges. CIF base,
// terminal bands and customs FX are import-only and never run here.
func priceExport(in Input, g *groups, out Output) Output {
	a := newExportAssembly(in, g)
	resolved := a.resolvedTariffs()
	verdict := assessOffer(in, g)
	if verdict.offer != nil && !verdict.ignored {
		a.assume(AssumptionOfferStrictCoverage)
	}
	a.offerWarnings(verdict)
	a.preCarriageSkips(verdict, g)
	a.buildFreight(g, resolved, verdict)
	a.buildExportOrigin(g, resolved, verdict)
	a.buildInsurance(g)
	a.buildExportLocalGroups(g, resolved, verdict)
	a.finishReasonsAndAssumptions()
	return a.render(out)
}

// newAssembly wires an assembly with the always-true import
// assumptions (spec §9) already recorded.
func newAssembly(in Input) *assembly {
	a := baseAssembly(in)
	a.assume(AssumptionImportMatrixOnly, AssumptionTaxesExcluded, AssumptionNoInsuranceLine)
	return a
}

// newExportAssembly wires an assembly with the export assumption set
// (spec 2026-11-28 §export): IMPORT_MATRIX_ONLY is never emitted;
// NO_INSURANCE_LINE applies only while the matrix keeps block C closed
// (an open block either prices the declared premium or reports it
// missing); EXPORT_DUTIES_AS_DESTINATION marks DDP's duties inside
// block D.
func newExportAssembly(in Input, g *groups) *assembly {
	a := baseAssembly(in)
	a.assume(AssumptionTaxesExcluded)
	if !g.insurance {
		a.assume(AssumptionNoInsuranceLine)
	}
	if in.Incoterm == IncotermDDP {
		a.assume(AssumptionExportDutiesAsDestination)
	}
	return a
}

// baseAssembly builds the shared assembly state and records the
// modal-driven assumptions common to both directions.
func baseAssembly(in Input) *assembly {
	a := &assembly{
		in:      in,
		fxr:     newFXResolver(in),
		reasons: make(map[Reason]struct{}),
		warns:   make(map[string]struct{}),
		assumps: make(map[Assumption]struct{}),
	}
	if in.Modal == ModalAIR {
		a.assume(AssumptionAirFactor)
	}
	return a
}

// resolvedTariffs runs version resolution then drops out-of-MVP
// pre-carriage charge codes with a warning (spec §3 FCA note). Export
// keeps them on the charge categories feeding block A — factory pickup
// (coleta) is part of the exporter's origin scope (spec 2026-11-28 §4).
func (a *assembly) resolvedTariffs() []TariffCandidate {
	resolved := resolveTariffs(a.in.Tariffs, a.in.QuoteDate, a.in.PricedAt)
	kept := resolved[:0]
	for _, r := range resolved {
		if isPreCarriage(r.ChargeCode) && a.exportFeederCategory(r.ChargeCategory) {
			kept = append(kept, r)
			continue
		}
		if a.skipPreCarriage(r.ChargeCode) {
			continue
		}
		kept = append(kept, r)
	}
	return kept
}

// exportFeederCategory reports the charge categories whose pre-carriage
// rows stay in scope for export: ORIGIN_CHARGE, CUSTOMS and TERMINAL
// all feed export block A. Import and every other category keep the
// out-of-MVP skip unchanged.
func (a *assembly) exportFeederCategory(chcat ChargeCategory) bool {
	if a.in.Direction != DirectionExport {
		return false
	}
	switch chcat {
	case ChargeOriginCharge, ChargeCustoms, ChargeTerminal:
		return true
	default:
		return false
	}
}

// preCarriageSkips warns for the out-of-MVP inland/pre-carriage codes
// the other candidate paths drop silently (spec §3 FCA note): every
// charge of a usable offer and every org fixed fee scoped to an open
// group. A rejected offer never reaches a pool — its offer-level
// warning already says it was skipped — so only usable offers are
// scanned; a fixed fee in a closed group was never a candidate, so its
// skip must not warn. Export block-A fees never reach this guard at
// all: their pre-carriage codes price as coleta lines.
func (a *assembly) preCarriageSkips(v offerVerdict, g *groups) {
	if v.usable != nil {
		for _, ch := range v.usable.Charges {
			a.skipPreCarriage(ch.Code)
		}
	}
	for _, f := range a.in.FixedFees {
		if a.exportOriginFee(f) {
			continue
		}
		if groupOpen(g, f.Category) {
			a.skipPreCarriage(f.ChargeCode)
		}
	}
}

// exportOriginFee reports a fixed fee scoped to export block A: its
// pre-carriage code is in scope (the coleta belongs to the proposal),
// so it prices instead of skipping with a warning.
func (a *assembly) exportOriginFee(f FixedFee) bool {
	return a.in.Direction == DirectionExport && f.Category == CategoryOriginCharges
}

// groupOpen reports whether a fixed-fee category's cost group is open
// under the resolved matrix — the surcharge pool follows the freight
// payer's incoterm like the SURCHARGE groupSpec does, and the two
// export-only categories read their own matrix columns.
func groupOpen(g *groups, cat Category) bool {
	switch cat {
	case CategoryIntlFreight, CategorySurcharge:
		return g.freight
	case CategoryOriginCharges:
		return g.origin
	case CategoryTerminalStorage:
		return g.terminal
	case CategoryCustomsDispatch:
		return g.customs
	case CategoryInsurance:
		return g.insurance
	case CategoryDestinationCharges:
		return g.destination
	}
	return false
}

// skipPreCarriage reports and warns when a charge code is out-of-MVP
// inland/pre-carriage — the shared guard for tariff rows, offer
// charges and fixed fees.
func (a *assembly) skipPreCarriage(code string) bool {
	if !isPreCarriage(code) {
		return false
	}
	a.warn("skipped out-of-MVP pre-carriage charge " + code)
	return true
}

// offerWarnings records why a supplied offer was not used (or how it
// replaced, via the OFFER_EXPIRED line flag set in selectFreight).
func (a *assembly) offerWarnings(v offerVerdict) {
	switch {
	case v.expired:
		a.warn("carrier offer expired or has no valid expiry; tariff candidates used instead")
	case v.incomplete:
		a.warn("carrier offer ignored: does not cover every required carrier group")
	case v.ignored:
		a.warn("carrier offer ignored: customer owes no FCL freight here")
	}
}

// buildFreight prices the INTL_FREIGHT group and returns the winning
// candidates — the CIF base needs the payable freight net (spec §4
// step 6).
func (a *assembly) buildFreight(g *groups, resolved []TariffCandidate, v offerVerdict) []candLine {
	if !g.freight {
		return nil
	}
	res := selectFreight(a.in, resolved, v, a.fxr)
	if res.offerFailed {
		a.warn("carrier offer could not be priced; tariff candidates used instead")
	}
	if res.missing {
		a.missingFreight(v, res)
		return nil
	}
	a.priceFreightWinners(res.winners)
	a.priceAlternates(res)
	// An all-in AIR winner bundles FSC/SSC into its rate: the surcharge
	// pool must not bill them again (RFC-001 §air export formula).
	for _, w := range res.winners {
		if w.allIn {
			a.airAllIn = true
			a.assume(AssumptionAirAllInRate)
		}
	}
	// Fixed fees scoped to the freight group are pass-through charges
	// (e.g. a booking fee) — never part of the markup aggregate.
	a.emitPassFees(CategoryIntlFreight)
	return res.winners
}

// emitPassFees appends the fixed fees scoped to one category as
// pass-through lines.
func (a *assembly) emitPassFees(cat Category) {
	for _, c := range fixedFeeCands(cat, a.in.FixedFees, a.fxr) {
		a.emitPass(c)
	}
}

// missingFreight records the freight-gap reason, upgraded with
// NO_USABLE_OFFER when a supplied offer was part of the failure.
func (a *assembly) missingFreight(v offerVerdict, res freightResult) {
	a.reason(reasonMissingTariffGroup(freightMissingParam(a.in.Modal)))
	if v.offer != nil && (v.expired || v.incomplete || res.offerFailed) {
		a.reason(ReasonNoUsableOffer)
	}
}

// emitPass appends a pass-through line (sell = rounded cost, spec §5);
// the original-currency sell is the same rounded amount.
func (a *assembly) emitPass(c candLine) {
	a.lines = append(a.lines, toLine(c, passThroughSell(c), passThroughSellOriginal(c)))
}

func freightMissingParam(m Modal) string {
	if m == ModalAIR {
		return string(ChargeAirFreight)
	}
	return string(CategoryIntlFreight)
}

// freightFloorBRL converts min_markup_usd x containers through USD's
// carrier-path rate (spec §5; identical to the line-currency formula
// for USD freight). A missing USD rate is a MISSING_FX data gap. The
// lookup's flags (e.g. FX_FALLBACK) are returned so the freight lines
// can carry them.
func (a *assembly) freightFloorBRL() (decimal.Decimal, []string) {
	// A nil or zero floor can never bind, so it resolves no USD rate —
	// otherwise a BRL-freight quote without USD rates would report a
	// spurious MISSING_FX:USD (PR15).
	if a.in.Modal != ModalFCL || a.in.MinMarkupUSD == nil || a.in.MinMarkupUSD.IsZero() {
		return decimal.Zero, nil
	}
	rate, flags, ok := a.fxr.resolve(true, "USD")
	if !ok {
		return decimal.Zero, nil
	}
	units := decimal.NewFromInt(int64(a.in.ContainerCount))
	return a.in.MinMarkupUSD.Mul(units).Mul(rate), flags
}

// priceFreightWinners computes the aggregate sell (FCL floor formula /
// AIR base markup) and distributes it across the winning lines (§7).
func (a *assembly) priceFreightWinners(winners []candLine) {
	floor, floorFlags := a.freightFloorBRL()
	weights := make([]decimal.Decimal, len(winners))
	for i, c := range winners {
		weights[i] = c.netBRL()
	}
	sells, bound := a.freightSells(weights, floor)
	if bound {
		// Only a bound floor earns its audit flags: FX_FALLBACK/STALE_FX
		// from the USD lookup are factually wrong on a line whose sell
		// never used them.
		for i := range winners {
			winners[i].flags = append(winners[i].flags, FlagMinMarkupApplied)
			winners[i].flags = append(winners[i].flags, floorFlags...)
		}
	}
	// The original-currency sells allocate their own cents inside each
	// currency subgroup, so the displayed lines sum exactly like the BRL
	// sells do (spec §7 invariant in the customer-visible space too).
	sellsOrig := originalSells(winners, sells)
	for i, sell := range sells {
		a.lines = append(a.lines, toLine(winners[i], sell, sellsOrig[i]))
	}
}

// freightAggregateSell is the group-level sell for one freight option
// before any per-line cent allocation: AIR marks up the summed
// chargeable bases, FCL applies the §5 floor formula.
func (a *assembly) freightAggregateSell(netBRL, floor decimal.Decimal) (decimal.Decimal, bool) {
	if a.in.Modal == ModalAIR {
		return airFreightSell(netBRL, a.in.MarkupRate), false
	}
	return fclFreightSell(netBRL, a.in.MarkupRate, floor)
}

// freightSells prices the winners' aggregate and splits it across the
// winning lines by cent allocation (spec §7).
func (a *assembly) freightSells(weights []decimal.Decimal, floor decimal.Decimal) ([]decimal.Decimal, bool) {
	total, bound := a.freightAggregateSell(sum(weights), floor)
	return allocateCents(total, weights), bound
}

// priceAlternates prices each losing freight row as a whole-option
// alternative for the audit view (Q5): its SellBRL is the freight
// aggregate the option would sell at if that row replaced the winner
// of its own charge code inside its own source pool — a tariff row
// within the tariff pool's per-code winners, an offer charge within
// the offer's — never a hybrid of offer winners plus tariff rows,
// which Q12 forbids. CostBRL stays the losing row's own net so the
// audit still shows what the row itself costs.
func (a *assembly) priceAlternates(res freightResult) {
	floor, floorFlags := a.freightFloorBRL()
	for _, c := range res.alternates {
		sell, bound := a.freightAggregateSell(sum(alternateWeights(res.poolWinners(c.src), c)), floor)
		if bound {
			// Bound alternates carry the floor's FX flags like winners.
			c.flags = append(c.flags, FlagMinMarkupApplied)
			c.flags = append(c.flags, floorFlags...)
		}
		a.alts = append(a.alts, toLine(c, sell, markedUpSellOriginal(c, sell)))
	}
}

// poolWinners returns the per-code winners of one source pool — the
// baseline a losing row's alternative is priced against, so a tariff
// alternative never mixes offer lines into its option (Q12). Offer
// charges only ever win or fail whole today, so res.winners is the
// offer pool whenever an offer-sourced alternate exists.
func (r freightResult) poolWinners(src SourceType) []candLine {
	if src == SourcePrivateTariff {
		return r.tariffWinners
	}
	return r.winners
}

// alternateWeights is the net-BRL weight set behind one losing row's
// whole-option sell: the pool winners' nets without the row's own
// charge code — the row replaces that code's coverage, a no-op when no
// winner covers it — plus the losing row's own net.
func alternateWeights(winners []candLine, alt candLine) []decimal.Decimal {
	weights := make([]decimal.Decimal, 0, len(winners))
	for _, w := range winners {
		if w.code != alt.code {
			weights = append(weights, w.netBRL())
		}
	}
	return append(weights, alt.netBRL())
}

// groupSpec is one pass-through pool: the line category it feeds, the
// charge category its tariff/offer rows carry, whether the matrix opens
// it, and whether an empty pool is a gap. The surcharge pool opens only
// while the customer owes the freight — surcharges are the freight
// payer's charges — but it is never required.
type groupSpec struct {
	cat      Category
	chcat    ChargeCategory
	on       bool
	required bool
}

// buildPassThroughGroups prices the origin/customs/surcharge groups:
// resolved tariffs plus usable offer charges plus scoped fixed fees,
// cheapest per charge_code, every line selling at cost (spec §5).
func (a *assembly) buildPassThroughGroups(g *groups, resolved []TariffCandidate, v offerVerdict) {
	for _, s := range []groupSpec{
		{CategoryOriginCharges, ChargeOriginCharge, g.origin, true},
		{CategoryCustomsDispatch, ChargeCustoms, g.customs, true},
		{CategorySurcharge, ChargeSurcharge, g.freight, false},
	} {
		if s.on {
			a.buildGroup(s, resolved, v)
		}
	}
}

// buildExportLocalGroups prices export block D plus the surcharge pool:
// the destination pool is required while the matrix opens it; the
// surcharge pool opens with freight exactly like import — never a gap.
func (a *assembly) buildExportLocalGroups(g *groups, resolved []TariffCandidate, v offerVerdict) {
	for _, s := range []groupSpec{
		{CategoryDestinationCharges, ChargeDestinationCharge, g.destination, true},
		{CategorySurcharge, ChargeSurcharge, g.freight, false},
	} {
		if s.on {
			a.buildGroup(s, resolved, v)
		}
	}
}

// exportOriginCats are the charge categories feeding export block A:
// ORIGIN_CHARGE, CUSTOMS and TERMINAL — factory pickup, DU-E export
// dispatch and origin THC/BL/ISPS all land on ORIGIN_CHARGES lines
// (spec 2026-11-28 §export step 4).
var exportOriginCats = []ChargeCategory{ChargeOriginCharge, ChargeCustoms, ChargeTerminal}

// buildExportOrigin prices export block A: one ORIGIN_CHARGES pool fed
// by every origin-side charge category — including the pre-carriage
// (coleta) rows resolvedTariffs kept for export — plus usable offer
// charges and org fixed fees. A priced coleta row records the
// EXPORT_PRE_CARRIAGE_IN_SCOPE assumption.
func (a *assembly) buildExportOrigin(g *groups, resolved []TariffCandidate, v offerVerdict) {
	if !g.origin {
		return
	}
	var cands []candLine
	for _, chcat := range exportOriginCats {
		cands = append(cands, tariffCandsFor(chcat, CategoryOriginCharges, a.in, resolved, a.fxr)...)
		if v.usable != nil {
			cands = append(cands, offerCandsFor(chcat, CategoryOriginCharges, v.usable, a.in, a.fxr)...)
		}
	}
	res := collectGroup(cands)
	winners := append(res.winners, exportFixedFeeCands(CategoryOriginCharges, a.in.FixedFees, a.fxr)...)
	if len(winners) == 0 {
		a.missingGroup(CategoryOriginCharges, v)
	}
	preCarriagePriced := false
	for _, c := range winners {
		if isPreCarriage(c.code) {
			preCarriagePriced = true
		}
		a.emitPass(c)
	}
	if preCarriagePriced {
		a.assume(AssumptionExportPreCarriage)
	}
	for _, c := range res.alternates {
		a.alts = append(a.alts, toLine(c, passThroughSell(c), passThroughSellOriginal(c)))
	}
}

// buildInsurance prices export block C: the declared international
// insurance premium passes through at cost flagged DECLARED_BASIS. A
// nil declared amount while the matrix opens C is absent input —
// MISSING_DECLARED_INSURANCE, never a silent zero. Insurance-scoped org
// fixed fees add on like any open pool's scoped fees.
func (a *assembly) buildInsurance(g *groups) {
	if !g.insurance {
		return
	}
	if a.in.DeclaredInsurance == nil {
		a.reason(ReasonMissingDeclaredInsurance)
	} else {
		c := candLine{
			cat:   CategoryInsurance,
			code:  "INSURANCE",
			desc:  "Declared international insurance",
			src:   SourceManualOverride,
			ccy:   a.in.DeclaredInsurance.Currency,
			net:   a.in.DeclaredInsurance.Amount,
			flags: []string{FlagDeclaredBasis},
		}
		if priceCand(&c, a.fxr) {
			a.emitPass(c)
		}
	}
	a.emitPassFees(CategoryInsurance)
}

func (a *assembly) buildGroup(s groupSpec, resolved []TariffCandidate, v offerVerdict) {
	cands := tariffCandsFor(s.chcat, s.cat, a.in, resolved, a.fxr)
	if v.usable != nil {
		cands = append(cands, offerCandsFor(s.chcat, s.cat, v.usable, a.in, a.fxr)...)
	}
	fees := fixedFeeCands(s.cat, a.in.FixedFees, a.fxr)
	if s.cat == CategorySurcharge && a.airAllIn {
		cands = a.dropBundledSurcharges(cands)
		fees = a.dropBundledSurcharges(fees)
	}
	res := collectGroup(cands)
	winners := append(res.winners, fees...)
	if len(winners) == 0 && s.required {
		a.missingGroup(s.cat, v)
	}
	for _, c := range winners {
		a.emitPass(c)
	}
	for _, c := range res.alternates {
		a.alts = append(a.alts, toLine(c, passThroughSell(c), passThroughSellOriginal(c)))
	}
}

// missingGroup records an empty required pool. When a carrier offer was
// rejected outright and the missing group is one it could have covered
// (origin charges under EXW/FCA), NO_USABLE_OFFER explains the context.
func (a *assembly) missingGroup(cat Category, v offerVerdict) {
	a.reason(reasonMissingTariffGroup(string(cat)))
	if cat == CategoryOriginCharges && (v.expired || v.incomplete) {
		a.reason(ReasonNoUsableOffer)
	}
}

// finishReasonsAndAssumptions folds FX gaps and rate-path usage into
// the reason and assumption sets (spec §6, §9).
func (a *assembly) finishReasonsAndAssumptions() {
	for _, ccy := range a.fxr.missingCurrencies() {
		a.reason(reasonMissingFX(ccy))
	}
	if a.fxr.customsMiss {
		a.reason(ReasonMissingCustomsFX)
	}
	if a.fxr.ptaxUsed {
		a.assume(AssumptionPTAXPrevBusinessDay)
	}
	if a.fxr.customsUsed {
		a.assume(AssumptionCustomsRateUnconfirmed)
	}
}

// render sorts every collection, sums the rounded line amounts —
// per-currency group totals for the customer payload, BRL totals for
// the internal margin check — and sets the final status (spec §4
// steps 8-9, RFC-001 §5).
func (a *assembly) render(out Output) Output {
	out.Lines = sortLines(a.lines)
	out.Alternatives = sortLines(a.alts)
	out.FXApplied = a.fxr.appliedRates()
	out.Reasons = sortedSet(a.reasons)
	out.Warnings = sortedSet(a.warns)
	out.Assumptions = sortedSet(a.assumps)
	out.Groups = groupTotals(out.Lines)
	for _, l := range out.Lines {
		out.TotalCostBRL = out.TotalCostBRL.Add(l.CostBRL)
		out.FinalPriceBRL = out.FinalPriceBRL.Add(l.SellBRL)
	}
	if len(out.Reasons) > 0 {
		out.Status = StatusIncomplete
	}
	return out
}
