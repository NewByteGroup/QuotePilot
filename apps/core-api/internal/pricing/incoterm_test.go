package pricing

import "testing"

// Task 2 (spec §3): the import Incoterm matrix decides which cost
// groups the requesting customer owes. LCL and sea-incoterms on air
// exit early with reasons; DDP completes with zero lines; EXPORT routes
// to exportMatrix (spec 2026-11-28).

func requireGroups(t *testing.T, in Input, want groups) {
	t.Helper()
	got, early := requiredGroups(in)
	if early != nil {
		t.Fatalf("unexpected early exit %+v", early)
	}
	if *got != want {
		t.Fatalf("incoterm %s: groups %+v, want %+v", in.Incoterm, *got, want)
	}
}

func TestRequiredGroups_EXWRequiresEverything(t *testing.T) {
	in := fobFCLInput()
	in.Incoterm = IncotermEXW
	requireGroups(t, in, groups{origin: true, freight: true, terminal: true, customs: true})
}

func TestRequiredGroups_FCARequiresOriginTerminalFees(t *testing.T) {
	in := fobFCLInput()
	in.Incoterm = IncotermFCA
	requireGroups(t, in, groups{origin: true, freight: true, terminal: true, customs: true})
}

func TestRequiredGroups_FOBAndFASDropOrigin(t *testing.T) {
	for _, inc := range []Incoterm{IncotermFOB, IncotermFAS} {
		in := fobFCLInput()
		in.Incoterm = inc
		requireGroups(t, in, groups{freight: true, terminal: true, customs: true})
	}
}

func TestRequiredGroups_CIFFFamilyDropsFreightAndOrigin(t *testing.T) {
	for _, inc := range []Incoterm{IncotermCFR, IncotermCIF, IncotermCPT, IncotermCIP} {
		in := fobFCLInput()
		in.Incoterm = inc
		requireGroups(t, in, groups{terminal: true, customs: true})
	}
}

func TestRequiredGroups_DAPDPUTerminalOnlyWhenRequested(t *testing.T) {
	for _, inc := range []Incoterm{IncotermDAP, IncotermDPU} {
		in := fobFCLInput()
		in.Incoterm = inc
		in.TerminalRequested = false
		requireGroups(t, in, groups{customs: true})

		in.TerminalRequested = true
		requireGroups(t, in, groups{terminal: true, customs: true})
	}
}

func TestRequiredGroups_DDPSkipsEverything(t *testing.T) {
	in := fobFCLInput()
	in.Incoterm = IncotermDDP
	g, early := requiredGroups(in)
	if early == nil || !early.ddp {
		t.Fatalf("DDP must exit early as nothing payable: %+v", early)
	}
	if g != nil {
		t.Fatal("DDP must not return a group set")
	}
}

// EXPORT routes to its own matrix (spec 2026-11-28): it no longer exits
// early, EXW completes with nothing payable, and the shared modal and
// sea-on-air gates apply in this direction too.
func TestRequiredGroups_ExportRoutesToExportMatrix(t *testing.T) {
	in := fobFCLInput()
	in.Direction = DirectionExport
	requireGroups(t, in, groups{origin: true})

	in.Incoterm = IncotermEXW
	g, early := requiredGroups(in)
	if early == nil || !early.exw {
		t.Fatalf("export EXW must exit early as nothing payable: %+v", early)
	}
	if g != nil {
		t.Fatal("export EXW must not return a group set")
	}
}

func TestRequiredGroups_ExportSharedGatesStillApply(t *testing.T) {
	in := fobFCLInput()
	in.Direction = DirectionExport
	in.Modal = ModalLCL
	_, early := requiredGroups(in)
	if early == nil || early.reason != ReasonModalOutOfMVP {
		t.Fatalf("export LCL must exit with MODAL_OUT_OF_MVP, got %+v", early)
	}

	in = fobFCLInput()
	in.Direction = DirectionExport
	in.Modal = ModalAIR
	in.ContainerCount = 0 // FOB is sea-only on air.
	_, early = requiredGroups(in)
	if early == nil || early.reason != ReasonSeaIncotermOnAir {
		t.Fatalf("export FOB on AIR must exit with SEA_INCOTERM_ON_AIR, got %+v", early)
	}
}

func TestRequiredGroups_LCLIsOutOfMVP(t *testing.T) {
	in := fobFCLInput()
	in.Modal = ModalLCL
	_, early := requiredGroups(in)
	if early == nil || early.reason != ReasonModalOutOfMVP {
		t.Fatalf("LCL must exit with MODAL_OUT_OF_MVP, got %+v", early)
	}
}

func TestRequiredGroups_SeaIncotermsRejectedOnAir(t *testing.T) {
	for _, inc := range []Incoterm{IncotermFAS, IncotermFOB, IncotermCFR, IncotermCIF} {
		in := fobFCLInput()
		in.Modal = ModalAIR
		in.ContainerCount = 0
		in.Incoterm = inc
		_, early := requiredGroups(in)
		if early == nil || early.reason != ReasonSeaIncotermOnAir {
			t.Fatalf("%s on AIR must exit with SEA_INCOTERM_ON_AIR, got %+v", inc, early)
		}
	}
}

func TestRequiredGroups_AirOnlyIncotermsAllowedOnAir(t *testing.T) {
	for _, inc := range []Incoterm{IncotermEXW, IncotermFCA, IncotermCPT, IncotermCIP, IncotermDAP, IncotermDPU} {
		in := fobFCLInput()
		in.Modal = ModalAIR
		in.ContainerCount = 0
		in.Incoterm = inc
		g, early := requiredGroups(in)
		if early != nil {
			t.Fatalf("%s on AIR must be allowed, got early %+v", inc, early)
		}
		if g == nil {
			t.Fatalf("%s on AIR must return groups", inc)
		}
	}
}

// TestOwesImportFreight pins the S3a fetch decision to the matrix's
// freight column: the EXW/FCA/FAS/FOB family owes ocean freight,
// every seller-paid import Incoterm does not, and out-of-matrix
// values (DDP, garbage) report false rather than guessing.
func TestOwesImportFreight(t *testing.T) {
	for _, inc := range []Incoterm{IncotermEXW, IncotermFCA, IncotermFAS, IncotermFOB} {
		if !OwesImportFreight(inc) {
			t.Fatalf("%s must owe ocean freight", inc)
		}
	}
	for _, inc := range []Incoterm{IncotermCFR, IncotermCIF, IncotermCPT,
		IncotermCIP, IncotermDAP, IncotermDPU, IncotermDDP, Incoterm("BOGUS")} {
		if OwesImportFreight(inc) {
			t.Fatalf("%s must not owe ocean freight", inc)
		}
	}
}

// Carrier surcharges are the freight payer's charges, not a required
// group: the pool opens only while freight is owed, and an empty pool
// never makes the quote INCOMPLETE.
func TestSurchargePool_FollowsFreightPayer(t *testing.T) {
	in := fobTariffInput("950.0000") // FOB: freight owed -> surcharge line.
	out := mustComplete(t, in)
	if findLine(out.Lines, CategorySurcharge, "BAF") == nil {
		t.Fatal("surcharge rows must emit lines while freight is owed")
	}

	in = fobTariffInput("950.0000")
	in.Incoterm = IncotermCIF // seller pays freight -> pool stays closed.
	in.DeclaredFreight = &Money{Amount: d("1500.00"), Currency: "USD"}
	out = mustComplete(t, in)
	if findLine(out.Lines, CategorySurcharge, "BAF") != nil {
		t.Fatal("CIF freight is the seller's: no surcharge line allowed")
	}
}
