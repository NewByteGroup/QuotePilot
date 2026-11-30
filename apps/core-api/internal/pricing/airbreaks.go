package pricing

import (
	"strings"

	"github.com/shopspring/decimal"
)

// airbreaks.go — AIR weight-break pricing (RFC-001 §air export formula,
// spec 2026-11-28 §AIR export weight breaks + break-even). One party's
// AIR_FREIGHT rows for a charge code form a ladder over the standard
// weight brackets; the billed charge is the applicable bracket's rate x
// chargeable kg, break-even-checked against the next higher break's
// minimum, floored by the ladder's MIN row. Rows with no weight_break
// price whole-shipment on the existing chargeable-kg semantics.

// airBreakBounds is the fixed bracket ladder: each entry's bracket runs
// [min, next min) and the top break is unbounded. MIN is not a bracket —
// it is the flat minimum charge and is handled separately.
var airBreakBounds = [...]struct {
	label string
	min   decimal.Decimal
}{
	{"-45", decimal.Zero},
	{"+45", decimal.NewFromInt(45)},
	{"+100", decimal.NewFromInt(100)},
	{"+300", decimal.NewFromInt(300)},
	{"+500", decimal.NewFromInt(500)},
	{"+1000", decimal.NewFromInt(1000)},
}

// airBreakIndex returns the bracket index of a weight_break label, or -1
// for non-bracket labels ("" and "MIN").
func airBreakIndex(label string) int {
	for i, b := range airBreakBounds {
		if b.label == label {
			return i
		}
	}
	return -1
}

// airLadderKey identifies one party's break ladder inside the applicable
// pool: carrier, charge code and currency (a second currency is a second
// ladder, never a mixed one). Modal, route and equipment are constant
// across the pool — every row passed tariffApplies.
type airLadderKey struct {
	carrier string
	code    string
	ccy     string
}

// airLadder is one party's break ladder for a single freight charge
// code: the bracket rows by fixed ladder position plus the optional MIN
// row (the flat minimum charge).
type airLadder struct {
	brackets map[int]TariffCandidate
	min      TariffCandidate
	hasMin   bool
}

// airFreightTariffCands prices the resolved AIR_FREIGHT rows. Break rows
// collapse into one billed candidate per ladder; rows carrying no
// weight_break keep the whole-shipment chargeable-kg net (spec
// 2026-11-28 §charge basis: AIR_FREIGHT is excluded from basis math).
func airFreightTariffCands(in Input, resolved []TariffCandidate, fxr *fxResolver) []candLine {
	kg := chargeableKg(in.GrossKg, in.VolumeM3)
	ladders := map[airLadderKey]*airLadder{}
	var keys []airLadderKey
	out := make([]candLine, 0, len(resolved))
	for _, r := range resolved {
		if r.ChargeCategory != ChargeAirFreight || !tariffApplies(r, in) {
			continue
		}
		if r.WeightBreak == "" {
			if c, ok := airTariffCand(in, r, fxr); ok {
				out = append(out, c)
			}
			continue
		}
		k := airLadderKey{r.CarrierOrAgent, r.ChargeCode, r.Currency}
		l, ok := ladders[k]
		if !ok {
			l = &airLadder{brackets: make(map[int]TariffCandidate)}
			ladders[k] = l
			keys = append(keys, k)
		}
		l.add(r)
	}
	for _, k := range keys {
		l := ladders[k]
		winner, net, flags, ok := l.charge(kg)
		if !ok {
			continue // no bracket covers the weight and no MIN falls back
		}
		c := airLadderCand(winner, net, flags)
		if !priceCand(&c, fxr) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// add files one break row into the ladder: MIN to the flat minimum slot,
// a bracket label to its fixed position.
func (l *airLadder) add(r TariffCandidate) {
	if r.WeightBreak == "MIN" {
		l.min, l.hasMin = r, true
		return
	}
	l.brackets[airBreakIndex(r.WeightBreak)] = r
}

// charge bills the ladder against the chargeable weight (RFC-001
// break-even): the covering bracket prices rate x kg, the next higher
// break present in the ladder prices rate x its break minimum — the
// cheaper of the two bills ("92 kg may bill as 100 kg") — and a MIN row
// floors the result. A MIN-only ladder prices flat; a ladder with no
// covering bracket and no MIN cannot bill this weight at all. The
// returned row is the one the billed amount derives from, so the audit
// pin is honest when the next break's rate produced the charge.
func (l *airLadder) charge(kg decimal.Decimal) (TariffCandidate, decimal.Decimal, []string, bool) {
	appIdx, app, ok := l.applicable(kg)
	if !ok {
		if l.hasMin {
			return l.min, l.min.NetAmount, []string{FlagAirMinApplied}, true
		}
		return TariffCandidate{}, decimal.Zero, nil, false
	}
	net := airBaseNet(app, kg)
	winner := app
	var flags []string
	if next, idx, ok := l.nextBreak(appIdx); ok {
		if alt := airBaseNet(next, airBreakBounds[idx].min); alt.LessThan(net) {
			net, winner = alt, next
			flags = append(flags, FlagAirBreakEven)
		}
	}
	if l.hasMin && l.min.NetAmount.GreaterThan(net) {
		net, winner = l.min.NetAmount, l.min
		flags = append(flags, FlagAirMinApplied)
	}
	return winner, net, flags, true
}

// applicable returns the bracket row covering kg — a hole in the ladder
// (a break absent at kg's level) covers nothing.
func (l *airLadder) applicable(kg decimal.Decimal) (int, TariffCandidate, bool) {
	for i, b := range airBreakBounds {
		row, ok := l.brackets[i]
		if !ok || kg.LessThan(b.min) {
			continue
		}
		if i+1 < len(airBreakBounds) && !kg.LessThan(airBreakBounds[i+1].min) {
			continue
		}
		return i, row, true
	}
	return 0, TariffCandidate{}, false
}

// nextBreak returns the first higher bracket present in the ladder — the
// adjacent billable level; absent breaks are skipped because a missing
// rate cannot bill.
func (l *airLadder) nextBreak(after int) (TariffCandidate, int, bool) {
	for i := after + 1; i < len(airBreakBounds); i++ {
		if row, ok := l.brackets[i]; ok {
			return row, i, true
		}
	}
	return TariffCandidate{}, 0, false
}

// airTariffCand prices a break-less AIR_FREIGHT row on the existing
// chargeable-kg semantics (whole-shipment per-kg, min_amount floor).
func airTariffCand(in Input, r TariffCandidate, fxr *fxResolver) (candLine, bool) {
	c := candLine{
		cat:      CategoryIntlFreight,
		code:     r.ChargeCode,
		desc:     freightDesc(r),
		src:      SourcePrivateTariff,
		tariffID: idPtr(r.ID),
		ccy:      r.Currency,
		carrier:  true,
		allIn:    r.AllIn,
		net:      airBaseNet(r, chargeableKg(in.GrossKg, in.VolumeM3)),
	}
	return c, priceCand(&c, fxr)
}

// airLadderCand maps a ladder's billed result to a freight candidate.
// allIn follows the billed row: an all-in winner bundles FSC/SSC into the
// per-kg rate, so separate fuel/security lines would double-charge
// (RFC-001 §air export formula).
func airLadderCand(winner TariffCandidate, net decimal.Decimal, flags []string) candLine {
	return candLine{
		cat:      CategoryIntlFreight,
		code:     winner.ChargeCode,
		desc:     freightDesc(winner),
		src:      SourcePrivateTariff,
		tariffID: idPtr(winner.ID),
		ccy:      winner.Currency,
		carrier:  true,
		allIn:    winner.AllIn,
		net:      net,
		flags:    flags,
	}
}

// isBundledAirSurcharge reports the fuel/security charge codes an all-in
// air rate already bundles — FSC and SSC plus their long forms — matched
// as whole code tokens so e.g. XRAY or WAR fees still bill separately.
func isBundledAirSurcharge(code string) bool {
	for _, tok := range strings.FieldsFunc(strings.ToUpper(code), isCodeSep) {
		switch tok {
		case "FSC", "SSC", "FUEL", "SECURITY":
			return true
		}
	}
	return false
}

// dropBundledSurcharges removes the fuel/security candidates an all-in
// air rate already carries — billing them would double-charge. Each
// dropped code warns for the audit trail.
func (a *assembly) dropBundledSurcharges(cands []candLine) []candLine {
	kept := cands[:0]
	for _, c := range cands {
		if isBundledAirSurcharge(c.code) {
			a.warn("all-in air rate: bundled surcharge " + c.code + " not billed")
			continue
		}
		kept = append(kept, c)
	}
	return kept
}
