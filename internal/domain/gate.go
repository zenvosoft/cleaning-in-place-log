package domain

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/cleaning-in-place-log/internal/platform/fault"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/store"
)

// Vessel conditions shown on the board.
const (
	VesselInUse    = "in_use"
	VesselCleaning = "cleaning"
	VesselReview   = "review"
	VesselClean    = "clean"
	VesselExpired  = "expired"
	VesselDirty    = "dirty"
)

// past is everything that happened to one vessel, oldest first.
type past struct {
	batches   []Batch
	cleanings []Cleaning
	openings  []Opening
}

// history loads the past of one vessel, or of all when id is zero.
func (s *Service) history(tx *store.Tx, id int64) map[int64]*past {
	out := map[int64]*past{}
	of := func(v int64) *past {
		if out[v] == nil {
			out[v] = &past{}
		}
		return out[v]
	}
	of(id)
	for _, b := range s.batches.List(tx, func(b Batch) bool { return !b.Void && (id == 0 || b.VesselID == id) }) {
		p := of(b.VesselID)
		p.batches = append(p.batches, b)
	}
	for _, c := range s.cleanings.List(tx, func(c Cleaning) bool { return id == 0 || c.VesselID == id }) {
		p := of(c.VesselID)
		p.cleanings = append(p.cleanings, c)
	}
	for _, o := range s.openings.List(tx, func(o Opening) bool { return id == 0 || o.VesselID == id }) {
		p := of(o.VesselID)
		p.openings = append(p.openings, o)
	}
	for _, p := range out {
		sort.SliceStable(p.batches, func(i, j int) bool { return p.batches[i].StartedAt.Before(p.batches[j].StartedAt) })
		sort.SliceStable(p.cleanings, func(i, j int) bool { return p.cleanings[i].StartedAt.Before(p.cleanings[j].StartedAt) })
	}
	return out
}

func (p *past) lastBatch() Batch {
	if len(p.batches) == 0 {
		return Batch{}
	}
	return p.batches[len(p.batches)-1]
}

// active returns the cleaning that is running or waits for review.
func (p *past) active() Cleaning {
	for i := len(p.cleanings) - 1; i >= 0; i-- {
		if c := p.cleanings[i]; c.State == CleaningRunning || c.State == CleaningReview {
			return c
		}
	}
	return Cleaning{}
}

// cleaning finds a cleaning of this vessel by ID.
func (p *past) cleaning(id int64) Cleaning {
	for _, c := range p.cleanings {
		if c.ID == id {
			return c
		}
	}
	return Cleaning{}
}

// soiled is the last moment at which the vessel became dirty.
func (p *past) soiled() time.Time {
	var t time.Time
	for _, b := range p.batches {
		if b.EndedAt.After(t) {
			t = b.EndedAt
		}
	}
	for _, o := range p.openings {
		if o.At.After(t) {
			t = o.At
		}
	}
	return t
}

// latest is the last moment in the log of the vessel.
func (p *past) latest() time.Time {
	t := p.soiled()
	for _, b := range p.batches {
		if b.StartedAt.After(t) {
			t = b.StartedAt
		}
	}
	for _, c := range p.cleanings {
		for _, x := range []time.Time{c.StartedAt, c.EndedAt} {
			if x.After(t) {
				t = x
			}
		}
	}
	return t
}

// State is the condition of a vessel at one moment.
type State struct {
	Kind     string
	Batch    Batch    // last batch, open when Kind is VesselInUse
	Cleaning Cleaning // the cleaning behind the condition
	Since    time.Time
	Until    time.Time // end of the clean or the dirty hold, zero = no limit
	Late     bool      // the dirty hold is over
}

func (p *past) state(v Vessel, at time.Time) State {
	st := State{Batch: p.lastBatch(), Kind: VesselDirty, Since: p.soiled()}
	if st.Batch.Open() {
		st.Kind, st.Since = VesselInUse, st.Batch.StartedAt
		return st
	}
	if c := p.active(); c.ID != 0 {
		st.Cleaning, st.Kind, st.Since = c, VesselCleaning, c.StartedAt
		if c.State == CleaningReview {
			st.Kind, st.Since = VesselReview, c.EndedAt
		}
		return st
	}
	// The newest valid cleaning wins, then the highest level.
	for _, c := range p.cleanings {
		if c.Counts() && !c.StartedAt.Before(st.Since) && c.Level >= st.Cleaning.Level {
			st.Cleaning = c
		}
	}
	if st.Cleaning.ID != 0 {
		st.Kind, st.Since = VesselClean, st.Cleaning.EndedAt
		if v.CleanHoldHours > 0 {
			st.Until = st.Since.Add(hours(v.CleanHoldHours))
			if at.After(st.Until) {
				st.Kind = VesselExpired
			}
		}
		return st
	}
	if v.DirtyHoldHours > 0 && !st.Since.IsZero() {
		st.Until = st.Since.Add(hours(v.DirtyHoldHours))
		st.Late = at.After(st.Until)
	}
	return st
}

func (s *Service) stateOf(tx *store.Tx, v Vessel, at time.Time) State {
	return s.history(tx, v.ID)[v.ID].state(v, at)
}

// Gate is the answer to "may this product go into this vessel now?".
type Gate struct {
	OK       bool
	Blocked  bool // physically occupied: no exception possible
	Need     int
	Previous Batch
	From     Product // product of the previous batch
	Evidence Cleaning
	Reasons  []string
	Campaign int // batches since the last cleaning
}

// required is the level for a change of product.
func required(set Settings, rules map[Pair]int, from, to Product) int {
	if from.ID == to.ID {
		return set.SameProduct
	}
	if l, ok := rules[Pair{from.FamilyID, to.FamilyID}]; ok {
		return l
	}
	if from.FamilyID == to.FamilyID {
		return set.SameFamily
	}
	return set.OtherFamily
}

type gateInput struct {
	set      Settings
	rules    map[Pair]int
	products map[int64]Product
}

func (s *Service) gateInput(tx *store.Tx) gateInput {
	in := gateInput{set: s.rulesOf(tx), rules: map[Pair]int{}, products: map[int64]Product{}}
	for _, r := range s.rules.List(tx, nil) {
		in.rules[Pair{r.FromID, r.ToID}] = r.Level
	}
	for _, p := range s.products.List(tx, nil) {
		in.products[p.ID] = p
	}
	return in
}

// gate checks every residue that can still be in the vessel. It goes back
// from the last batch to the last batch that started with full proof, so a
// skipped cleaning or a campaign does not hide the product before it.
func gate(in gateInput, p *past, v Vessel, next Product, at time.Time) Gate {
	g := Gate{Previous: p.lastBatch()}
	g.From = in.products[g.Previous.ProductID]
	if g.Previous.Open() {
		g.Blocked = true
		g.Reasons = append(g.Reasons, "Batch "+g.Previous.Number+" is still in the vessel.")
		return g
	}
	if c := p.active(); c.State == CleaningRunning {
		g.Blocked = true
		g.Reasons = append(g.Reasons, fmt.Sprintf("Cleaning %d is still running.", c.ID))
		return g
	} else if c.State == CleaningReview {
		g.Reasons = append(g.Reasons, fmt.Sprintf("Cleaning %d is not released yet.", c.ID))
	}

	valid := func(c Cleaning) bool {
		return c.Counts() && !c.EndedAt.After(at) && !c.DecidedAt.Truncate(time.Minute).After(at)
	}
	covered := func(since time.Time, level int) (Cleaning, bool) {
		for i := len(p.cleanings) - 1; i >= 0; i-- {
			if c := p.cleanings[i]; valid(c) && c.Level >= level && !c.StartedAt.Before(since) {
				return c, true
			}
		}
		return Cleaning{}, false
	}

	type soil struct {
		at    time.Time
		level int
		what  string
	}
	last := p.soiled()
	soils := []soil{}
	var proven time.Time // residues older than this were dealt with
	for i := len(p.batches) - 1; i >= 0; i-- {
		b := p.batches[i]
		from := in.products[b.ProductID]
		soils = append(soils, soil{b.EndedAt, required(in.set, in.rules, from, next), "after " + from.Code + " in batch " + b.Number})
		if _, clean := covered(b.EndedAt, max(in.set.CampaignLevel, LevelRinse)); !clean {
			g.Campaign++
		}
		if e := p.cleaning(b.EvidenceID); b.Need > LevelNone && b.Exception == "" && e.Counts() {
			proven = e.StartedAt
			break
		}
	}
	for _, o := range p.openings {
		if !o.At.Before(proven) {
			soils = append(soils, soil{o.At, in.set.AfterOpening, "because the vessel was opened (" + o.Reason + ")"})
		}
	}
	if proven.IsZero() {
		soils = append(soils, soil{time.Time{}, in.set.OtherFamily, "because the log has no valid cleaning of that level yet"})
	}
	if n := in.set.CampaignBatches; n > 0 && g.Campaign >= n {
		soils = append(soils, soil{last, in.set.CampaignLevel, fmt.Sprintf("after %d batches without this cleaning", g.Campaign)})
	}
	if _, any := covered(last, LevelRinse); !any && v.DirtyHoldHours > 0 && !last.IsZero() && at.After(last.Add(hours(v.DirtyHoldHours))) {
		soils = append(soils, soil{last, max(in.set.CampaignLevel, LevelRinse), "because the residue stood longer than " + num(v.DirtyHoldHours) + " h"})
	}
	sort.SliceStable(soils, func(i, j int) bool { return soils[i].at.After(soils[j].at) })

	why := map[int]string{}
	for _, x := range soils {
		if x.level == LevelNone {
			continue
		}
		c, ok := covered(x.at, x.level)
		if ok && c.StartedAt.Before(last) {
			continue // dealt with before the last batch
		}
		if g.Need = max(g.Need, x.level); !ok && why[x.level] == "" {
			why[x.level] = x.what
		}
	}
	for l := LevelFull; l > LevelNone; l-- {
		if why[l] != "" {
			g.Reasons = append(g.Reasons, "Level "+LevelName(l)+" is needed "+why[l]+".")
			break // a higher level includes the lower ones
		}
	}
	if c, ok := covered(last, max(g.Need, LevelRinse)); ok {
		g.Evidence = c
		if v.CleanHoldHours > 0 && at.After(c.EndedAt.Add(hours(v.CleanHoldHours))) {
			g.Need = max(g.Need, LevelRinse)
			g.Reasons = append(g.Reasons, fmt.Sprintf("The clean status of cleaning %d ended after %s h.", c.ID, num(v.CleanHoldHours)))
		}
	}
	g.OK = len(g.Reasons) == 0
	return g
}

// Check answers the gate question without changing anything.
func (s *Service) Check(vesselID, productID int64) (Gate, error) {
	var g Gate
	err := s.db.View(func(tx *store.Tx) error {
		v, err := s.vessels.Get(tx, vesselID)
		if err != nil {
			return err
		}
		p, err := s.products.Get(tx, productID)
		if err != nil {
			return fault.Invalid("product_id", "Choose a product.")
		}
		g = gate(s.gateInput(tx), s.history(tx, v.ID)[v.ID], v, p, now())
		if !v.Active {
			g.OK, g.Blocked = false, true
			g.Reasons = append(g.Reasons, "The vessel is out of use.")
		}
		return nil
	})
	return g, err
}

// notBefore moves a time up to the floor when both are in the same minute,
// because forms do not carry seconds.
func notBefore(field string, t, floor time.Time) (time.Time, error) {
	if !t.Before(floor) {
		return t, nil
	}
	if t.Truncate(time.Minute).Equal(floor.Truncate(time.Minute)) {
		return floor, nil
	}
	return t, fault.Invalid(field, "The log of this vessel already goes up to %s. The time cannot be earlier.", floor.Local().Format("2 Jan 2006 15:04"))
}

// NewBatch is the input for StartBatch.
type NewBatch struct {
	Number    string
	VesselID  int64
	ProductID int64
	At        time.Time
	Exception string
}

// StartBatch puts a batch in a vessel when the gate is open. A reviewer can
// record an exception with a reason.
func (s *Service) StartBatch(a Actor, n NewBatch) (int64, error) {
	at, err := stamp("started_at", n.At)
	if err != nil {
		return 0, err
	}
	var b Batch
	err = s.db.Update(func(tx *store.Tx) error {
		v, err := s.vessels.Get(tx, n.VesselID)
		if err != nil {
			return fault.Invalid("vessel_id", "Choose a vessel.")
		}
		p, err := s.products.Get(tx, n.ProductID)
		if err != nil {
			return fault.Invalid("product_id", "Choose a product.")
		}
		if !v.Active {
			return fault.Invalid("vessel_id", "Vessel %s is out of use.", v.Code)
		}
		if !p.Active {
			return fault.Invalid("product_id", "Product %s is not active.", p.Code)
		}
		if _, dup := s.batches.First(tx, func(x Batch) bool { return !x.Void && x.VesselID == v.ID && same(x.Number, n.Number) }); dup {
			return fault.Invalid("number", "Batch %s was already in %s.", n.Number, v.Code)
		}
		h := s.history(tx, v.ID)[v.ID]
		if !h.lastBatch().Open() {
			if at, err = notBefore("started_at", at, h.latest()); err != nil {
				return err
			}
		}
		g := gate(s.gateInput(tx), h, v, p, at)
		b = Batch{Number: n.Number, VesselID: v.ID, ProductID: p.ID, PreviousID: g.Previous.ID, StartedAt: at,
			StartedBy: a.Name, Need: g.Need, EvidenceID: g.Evidence.ID}
		if !g.OK {
			text := strings.Join(g.Reasons, " ")
			switch {
			case g.Blocked:
				return fault.Invalid("vessel_id", "%s", text)
			case n.Exception == "":
				return fault.Invalid("vessel_id", "%s must be cleaned first. %s", v.Code, text)
			case !a.Reviewer:
				return fault.Denied("Only a quality reviewer can record an exception. %s", text)
			}
			b.Exception, b.ExceptionBy, b.Missing = n.Exception, a.Name, text
		}
		if err := s.batches.Insert(tx, &b); err != nil {
			return err
		}
		action, detail := "started", b.Number+" "+p.Code+" in "+v.Code
		if b.Exception != "" {
			action, detail = "started by exception", detail+": "+b.Exception+" ("+b.Missing+")"
		} else if g.Evidence.ID != 0 {
			detail += fmt.Sprintf(", proven by cleaning %d", g.Evidence.ID)
		}
		return s.log.Add(tx, a.Name, action, "batch", b.ID, detail)
	})
	return b.ID, err
}

// EndBatch empties the vessel and returns its ID. It is dirty from that
// moment.
func (s *Service) EndBatch(actor string, id int64, when time.Time) (vessel int64, err error) {
	at, err := stamp("ended_at", when)
	if err != nil {
		return 0, err
	}
	err = s.db.Update(func(tx *store.Tx) error {
		b, err := s.batches.Get(tx, id)
		if err != nil {
			return err
		}
		vessel = b.VesselID
		if !b.Open() {
			return fault.Invalid("", "The batch is already finished.")
		}
		if at, err = notBefore("ended_at", at, b.StartedAt); err != nil {
			return fault.Invalid("ended_at", "The batch cannot end before it started.")
		}
		b.EndedAt, b.EndedBy = at, actor
		if err := s.batches.Update(tx, &b); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "finished", "batch", b.ID, b.Number)
	})
	return vessel, err
}

// VoidBatch removes a batch that was entered by mistake from the sequence.
// It stays visible. The vessel ID is returned.
func (s *Service) VoidBatch(actor string, id int64, reason string) (vessel int64, err error) {
	err = s.db.Update(func(tx *store.Tx) error {
		b, err := s.batches.Get(tx, id)
		if err != nil {
			return err
		}
		vessel = b.VesselID
		if b.Void {
			return fault.Invalid("", "The batch is already void.")
		}
		h := s.history(tx, b.VesselID)[b.VesselID]
		if h.lastBatch().ID != b.ID {
			return fault.Invalid("", "A later batch was in this vessel. Only the last batch can be made void.")
		}
		for _, c := range h.cleanings {
			if c.BatchID == b.ID {
				return fault.Invalid("", "Cleaning %d was done after this batch. The batch cannot be made void.", c.ID)
			}
		}
		b.Void, b.VoidReason = true, reason
		if err := s.batches.Update(tx, &b); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "made void", "batch", b.ID, b.Number+": "+reason)
	})
	return vessel, err
}

// OpenVessel records that the vessel was opened or soiled outside
// production.
func (s *Service) OpenVessel(actor string, vesselID int64, when time.Time, reason string) error {
	at, err := stamp("at", when)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *store.Tx) error {
		v, err := s.vessels.Get(tx, vesselID)
		if err != nil {
			return err
		}
		h := s.history(tx, v.ID)[v.ID]
		st := h.state(v, at)
		if st.Kind == VesselInUse || st.Kind == VesselCleaning || st.Kind == VesselReview {
			return fault.Invalid("", "Finish the batch or the cleaning first.")
		}
		// One second later, so a cleaning that just ended is older.
		if at, err = notBefore("at", at, h.latest().Add(time.Second)); err != nil {
			return err
		}
		if err := s.openings.Insert(tx, &Opening{VesselID: v.ID, At: at, Reason: reason, By: actor}); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "opened", "vessel", v.ID, reason)
	})
}

// Verdicts of the proof.
const (
	Proven    = "proven"
	Allowed   = "allowed"   // no cleaning was needed
	Exception = "exception" // started without proof
	Lost      = "lost"      // the evidence was withdrawn later
)

// ProofRow is one change of batch.
type ProofRow struct {
	Batch    Batch
	Vessel   Vessel
	Product  Product
	Previous Batch
	From     Product
	Evidence Cleaning
	Verdict  string
	LostTo   []int64 // withdrawn cleanings this batch relied on
}

// DirtyHours is the time the residue stood before the cleaning started.
func (r ProofRow) DirtyHours() float64 {
	if r.Evidence.ID == 0 {
		return 0
	}
	return r.Evidence.Dirty
}

// CleanHours is the time between the end of the cleaning and the batch.
func (r ProofRow) CleanHours() float64 {
	if r.Evidence.ID == 0 {
		return 0
	}
	return r.Batch.StartedAt.Sub(r.Evidence.EndedAt).Hours()
}

// ProofFilter limits the proof list. Zero values mean all.
type ProofFilter struct {
	VesselID int64
	From, To time.Time
	Search   string
	Verdict  string
}

// Proof lists batches with the evidence behind each, newest first.
func (s *Service) Proof(f ProofFilter) ([]ProofRow, error) {
	var out []ProofRow
	err := s.db.View(func(tx *store.Tx) error {
		vessels, products := map[int64]Vessel{}, map[int64]Product{}
		for _, v := range s.vessels.List(tx, nil) {
			vessels[v.ID] = v
		}
		for _, p := range s.products.List(tx, nil) {
			products[p.ID] = p
		}
		batches, cleanings := map[int64]Batch{}, map[int64]Cleaning{}
		for _, b := range s.batches.List(tx, nil) {
			batches[b.ID] = b
		}
		for _, c := range s.cleanings.List(tx, nil) {
			cleanings[c.ID] = c
		}
		lost := lostBatches(batches, cleanings)
		search := strings.ToLower(f.Search)
		for _, b := range batches {
			if f.VesselID != 0 && b.VesselID != f.VesselID || !f.From.IsZero() && b.StartedAt.Before(f.From) || !f.To.IsZero() && !b.StartedAt.Before(f.To) {
				continue
			}
			r := ProofRow{Batch: b, Vessel: vessels[b.VesselID], Product: products[b.ProductID], Previous: batches[b.PreviousID], Evidence: cleanings[b.EvidenceID]}
			r.From = products[r.Previous.ProductID]
			r.LostTo = lost[b.ID]
			r.Verdict = verdict(b, len(r.LostTo) > 0)
			if f.Verdict != "" && r.Verdict != f.Verdict || !strings.Contains(strings.ToLower(b.Number+" "+r.Product.Label()+" "+r.Vessel.Label()), search) {
				continue
			}
			out = append(out, r)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Batch.StartedAt.Equal(out[j].Batch.StartedAt) {
			return out[i].Batch.StartedAt.After(out[j].Batch.StartedAt)
		}
		return out[i].Batch.ID > out[j].Batch.ID
	})
	return out, err
}

func verdict(b Batch, lost bool) string {
	switch {
	case b.Void:
		return ""
	case lost:
		return Lost
	case b.Exception != "":
		return Exception
	case b.Need == LevelNone:
		return Allowed
	}
	return Proven
}

// lostBatches maps each batch that relied on withdrawn cleanings to them: the first batch after it and all that followed until the vessel
// was cleaned again to at least the same level. Batches that started by
// exception never relied on it.
func lostBatches(batches map[int64]Batch, cleanings map[int64]Cleaning) map[int64][]int64 {
	out := map[int64][]int64{}
	for _, w := range cleanings {
		if w.State != CleaningWithdrawn {
			continue
		}
		var end time.Time
		for _, c := range cleanings {
			if c.VesselID == w.VesselID && c.Counts() && c.Level >= w.Level && c.StartedAt.After(w.StartedAt) && (end.IsZero() || c.StartedAt.Before(end)) {
				end = c.StartedAt
			}
		}
		for _, b := range batches {
			if !b.Void && b.Exception == "" && b.VesselID == w.VesselID && !b.StartedAt.Before(w.EndedAt) && (end.IsZero() || b.StartedAt.Before(end)) {
				out[b.ID] = append(out[b.ID], w.ID)
			}
		}
	}
	return out
}
