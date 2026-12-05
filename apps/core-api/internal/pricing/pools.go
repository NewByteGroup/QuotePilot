package pricing

// pools.go — pass-through and export-local candidate pool assembly.
// These functions shape which priced candidates become lines; the money
// conversion itself stays in freight.go/render.go.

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
		a.alts = append(a.alts, toLine(c, passThroughSell(c)))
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
		a.alts = append(a.alts, toLine(c, passThroughSell(c)))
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
