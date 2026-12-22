package domain

import (
	"strings"
	"testing"
	"time"
)

func ptr(v float64) *float64 { return &v }

func TestReduceCountsOnlyTimeInsideTheLimits(t *testing.T) {
	sp := StepSpec{Seq: 1, Kind: StepCaustic, Minutes: 3, TempMin: 70, CondMin: 40, FlowMin: 10}
	var in []Sample
	for i := range 11 { // one value every 30 seconds, warm from the fourth on
		temp := 75.0
		if i < 3 {
			temp = 60
		}
		in = append(in, Sample{T: int64(i * 30), Step: 1, Temp: ptr(temp), Cond: ptr(50), Flow: ptr(12)})
	}
	r, ok := Reduce(sp, 0, in, 60)
	if !ok || r.Minutes != 5 || r.Effective != 3.5 {
		t.Fatalf("got %v minutes, %v effective", r.Minutes, r.Effective)
	}
	if p := Judge(sp, 0, r); len(p) != 0 {
		t.Fatalf("unexpected problems: %v", p)
	}
	if r, _ = Reduce(sp, 15, in, 60); r.Effective != 0 {
		t.Fatalf("the vessel needs 15 m3/h, got %v effective minutes", r.Effective)
	}
	if r, _ = Reduce(sp, 0, in, 20); r.Effective != 0 {
		t.Fatalf("gaps of 30 s must not count when 20 s are allowed, got %v", r.Effective)
	}
}

func TestRinseIsJudgedAtItsEnd(t *testing.T) {
	sp := StepSpec{Seq: 2, Kind: StepRinse, Minutes: 1, CondMax: 0.5}
	in := []Sample{{T: 0, Step: 2, Cond: ptr(30)}, {T: 60, Step: 2, Cond: ptr(5)}, {T: 120, Step: 2, Cond: ptr(0.4)}}
	r, _ := Reduce(sp, 0, in, 60)
	if p := Judge(sp, 0, r); len(p) != 0 {
		t.Fatalf("unexpected problems: %v", p)
	}
	in[2].Cond = ptr(0.6)
	r, _ = Reduce(sp, 0, in, 60)
	if p := Judge(sp, 0, r); len(p) != 1 || !strings.Contains(p[0], "at the end") {
		t.Fatalf("got %v", p)
	}
}

func gateFixture() (gateInput, *past, Vessel, func(h float64) time.Time) {
	start := time.Date(2026, 3, 1, 6, 0, 0, 0, time.UTC)
	at := func(h float64) time.Time { return start.Add(hours(h)) }
	in := gateInput{set: DefaultSettings(), rules: map[Pair]int{}, products: map[int64]Product{}}
	for id, fam := range map[int64]int64{1: 1, 2: 1, 3: 2} {
		in.products[id] = Product{Code: string(rune('A' + id - 1)), FamilyID: fam}
		p := in.products[id]
		p.ID = id
		in.products[id] = p
	}
	full := Cleaning{Level: LevelFull, State: CleaningReleased, StartedAt: at(0), EndedAt: at(1), DecidedAt: at(1)}
	full.ID = 1
	return in, &past{cleanings: []Cleaning{full}}, Vessel{CleanHoldHours: 24}, at
}

func TestGate(t *testing.T) {
	in, p, v, at := gateFixture()
	if g := gate(in, p, v, in.products[1], at(2)); !g.OK || g.Need != LevelFull || g.Evidence.ID != 1 {
		t.Fatalf("first use after a full cleaning: %+v", g)
	}
	if g := gate(in, p, v, in.products[1], at(26)); g.OK {
		t.Fatal("the clean hold of 24 h is over")
	}
	b := Batch{Number: "B1", ProductID: 3, StartedAt: at(2), EndedAt: at(4), Need: LevelFull, EvidenceID: 1}
	p.batches = append(p.batches, b)
	if g := gate(in, p, v, in.products[3], at(5)); !g.OK || g.Need != LevelNone {
		t.Fatalf("same product needs nothing: %+v", g)
	}
	if g := gate(in, p, v, in.products[1], at(5)); g.OK || g.Need != LevelFull {
		t.Fatalf("other family needs a full cleaning: %+v", g)
	}
}

func TestSkippedCleaningKeepsTheOldResidue(t *testing.T) {
	in, p, v, at := gateFixture()
	in.rules[Pair{2, 1}] = LevelFull
	p.batches = []Batch{
		{Number: "B1", ProductID: 3, StartedAt: at(2), EndedAt: at(3), Need: LevelFull, EvidenceID: 1},
		{Number: "B2", ProductID: 1, StartedAt: at(4), EndedAt: at(5), Need: LevelFull, Exception: "urgent order"},
	}
	// After B2 a wash would do for product 2 of the same family, but the
	// residue of B1 was never removed.
	w := Cleaning{Level: LevelWash, State: CleaningReleased, StartedAt: at(6), EndedAt: at(7), DecidedAt: at(7)}
	w.ID = 2
	p.cleanings = append(p.cleanings, w)
	if g := gate(in, p, v, in.products[2], at(8)); g.OK || g.Need != LevelFull {
		t.Fatalf("residue of B1 was forgotten: %+v", g)
	}
	p.batches[1].Exception, p.batches[1].EvidenceID = "", 1
	if g := gate(in, p, v, in.products[2], at(8)); !g.OK || g.Need != LevelWash {
		t.Fatalf("a proven start ends the search: %+v", g)
	}
}

func TestCampaignLimit(t *testing.T) {
	in, p, v, at := gateFixture()
	in.set.CampaignBatches = 2
	p.batches = []Batch{
		{Number: "B1", ProductID: 1, StartedAt: at(2), EndedAt: at(3), Need: LevelFull, EvidenceID: 1},
		{Number: "B2", ProductID: 1, StartedAt: at(4), EndedAt: at(5)},
	}
	if g := gate(in, p, v, in.products[1], at(6)); g.OK || g.Need != in.set.CampaignLevel || g.Campaign != 2 {
		t.Fatalf("got %+v", g)
	}
}

func TestParseTrace(t *testing.T) {
	got, err := ParseTrace("Time;Step;Temp C;Cond;Flow\n22.12.2026 10:00:00;1;72,5;;12\n")
	if err != nil || len(got) != 1 || *got[0].Temp != 72.5 || got[0].Cond != nil || *got[0].Flow != 12 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err = ParseTrace("time,step\nyesterday,1\n"); err == nil || !strings.Contains(err.Error(), "Line 2") {
		t.Fatalf("got %v", err)
	}
}

func TestLostBatches(t *testing.T) {
	_, _, _, at := gateFixture()
	c := map[int64]Cleaning{1: {Level: 3, State: CleaningWithdrawn, StartedAt: at(0), EndedAt: at(1)}, 2: {Level: 2, State: CleaningReleased, StartedAt: at(4), EndedAt: at(5)},
		3: {Level: 3, State: CleaningReleased, StartedAt: at(8), EndedAt: at(9)}}
	for id, x := range c {
		x.ID = id
		c[id] = x
	}
	b := map[int64]Batch{}
	for id, h := range map[int64]float64{1: 2, 2: 6, 3: 10} {
		x := Batch{StartedAt: at(h)}
		x.ID = id
		b[id] = x
	}
	if got := lostBatches(b, c); len(got) != 2 || got[3] != nil {
		t.Fatalf("got %v", got)
	}
}
