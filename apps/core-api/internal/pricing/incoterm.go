package pricing

// groups is the set of cost groups the requesting customer owes under
// the Incoterm (spec §3 import matrix; spec 2026-11-28 export matrix).
// insurance and destination are export-matrix columns only — every
// import row leaves them false. Carrier surcharges are not a matrix
// column and never a required group: they are billed to whoever pays
// the freight, so their pool is only collected while freight is owed —
// an empty surcharge pool is never a gap (spec §4 step 5).
type groups struct {
	origin      bool
	freight     bool
	terminal    bool
	customs     bool
	insurance   bool
	destination bool
}

// earlyExit is a non-priced outcome decided before line building:
// either an INCOMPLETE reason or a nothing-payable completion — DDP
// import, or EXW export where the exporter owes no cost block.
type earlyExit struct {
	reason Reason
	ddp    bool
	exw    bool
}

// importMatrix is spec §3's import proposal (RFC-001 §4). DAP/DPU's
// terminal cell is conditional on TerminalRequested and handled in
// requiredGroups; DDP exits before the table applies.
var importMatrix = map[Incoterm]groups{
	IncotermEXW: {origin: true, freight: true, terminal: true, customs: true},
	IncotermFCA: {origin: true, freight: true, terminal: true, customs: true},
	IncotermFAS: {freight: true, terminal: true, customs: true},
	IncotermFOB: {freight: true, terminal: true, customs: true},
	IncotermCFR: {terminal: true, customs: true},
	IncotermCIF: {terminal: true, customs: true},
	IncotermCPT: {terminal: true, customs: true},
	IncotermCIP: {terminal: true, customs: true},
	IncotermDAP: {customs: true},
	IncotermDPU: {customs: true},
}

// exportMatrix is spec 2026-11-28's export matrix (RFC-001 §4 export
// answers): the cost blocks the Brazilian exporter must show on its
// proposal — A origin (pickup + DU-E dispatch + origin THC/BL/ISPS),
// B international freight, C international insurance, D destination
// (fees + import customs + delivery; DDP adds duties). EXW is absent:
// it exits early as COMPLETE with zero lines. LCL stays out of MVP and
// sea-only Incoterms stay banned on AIR — both gates run before the
// matrix is consulted.
var exportMatrix = map[Incoterm]groups{
	IncotermFCA: {origin: true},
	IncotermFAS: {origin: true},
	IncotermFOB: {origin: true},
	IncotermCFR: {origin: true, freight: true},
	IncotermCPT: {origin: true, freight: true},
	IncotermCIF: {origin: true, freight: true, insurance: true},
	IncotermCIP: {origin: true, freight: true, insurance: true},
	IncotermDAP: {origin: true, freight: true, insurance: true, destination: true},
	IncotermDPU: {origin: true, freight: true, insurance: true, destination: true},
	IncotermDDP: {origin: true, freight: true, insurance: true, destination: true},
}

// OwesImportFreight reports the import matrix's freight column: the
// requesting customer pays ocean freight only in the EXW/FCA/FAS/FOB
// family. S3a's fetch decision (spec S3a) reads the same column the
// engine prices from, so the stage can never drift from the engine's
// required groups. EXPORT never reads this table (it routes to
// exportMatrix) and DDP carries no row — both report false.
func OwesImportFreight(i Incoterm) bool {
	return importMatrix[i].freight
}

// requiredGroups resolves spec §3: non-MVP modals and sea-only
// Incoterms on air exit immediately in both directions (inputs are
// untrusted, so both checks stay shared), then Direction picks the
// matrix — import's DDP/terminal conditionals, export's own matrix.
func requiredGroups(in Input) (*groups, *earlyExit) {
	if in.Modal != ModalFCL && in.Modal != ModalAIR {
		return nil, &earlyExit{reason: ReasonModalOutOfMVP}
	}
	if in.Modal == ModalAIR && seaOnly(in.Incoterm) {
		return nil, &earlyExit{reason: ReasonSeaIncotermOnAir}
	}
	if in.Direction == DirectionExport {
		return exportRequiredGroups(in)
	}
	if in.Incoterm == IncotermDDP {
		return nil, &earlyExit{ddp: true}
	}
	g := importMatrix[in.Incoterm]
	if (in.Incoterm == IncotermDAP || in.Incoterm == IncotermDPU) && in.TerminalRequested {
		g.terminal = true
	}
	return &g, nil
}

// exportRequiredGroups resolves the export matrix: EXW completes with
// zero lines (EXPORTER_PAYABLE_NONE, the import-DDP mirror); every
// other Incoterm reads its open blocks straight from exportMatrix.
func exportRequiredGroups(in Input) (*groups, *earlyExit) {
	if in.Incoterm == IncotermEXW {
		return nil, &earlyExit{exw: true}
	}
	g := exportMatrix[in.Incoterm]
	return &g, nil
}

// seaOnly reports sea-and-inland-waterway-only Incoterms 2020, which the
// extractor flags upstream and the engine double-checks (spec §3).
func seaOnly(i Incoterm) bool {
	switch i {
	case IncotermFAS, IncotermFOB, IncotermCFR, IncotermCIF:
		return true
	default:
		return false
	}
}
