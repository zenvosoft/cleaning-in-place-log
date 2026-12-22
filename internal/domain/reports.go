package domain

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/cleaning-in-place-log/internal/platform/audit"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/store"
)

// Size of one chart panel in SVG units.
const (
	chartWidth  = 760.0
	panelHeight = 90.0
)

// Band is the time one step took in the chart.
type Band struct {
	X, W float64
	Step int
	Odd  bool
}

// Mid is the horizontal centre for the label.
func (b Band) Mid() float64 { return b.X + b.W/2 }

// Panel is the curve of one signal.
type Panel struct {
	Name, Unit, Top string
	Lines           []string // SVG point lists; a gap in the signal starts a new one
}

// Chart shows the recorder trace of a cleaning.
type Chart struct {
	Bands      []Band
	Panels     []Panel
	Start, End time.Time
}

// chartOf scales samples to the chart. Long traces are thinned to about 700
// points; the evaluation always uses every value.
func chartOf(all []Sample) Chart {
	if len(all) < 2 {
		return Chart{}
	}
	first, last := all[0].T, all[len(all)-1].T
	x := func(t int64) float64 { return math.Round(float64(t-first)/float64(last-first)*chartWidth*10) / 10 }
	c := Chart{Start: time.Unix(first, 0), End: time.Unix(last, 0)}
	from := 0
	for i := range all {
		if i+1 < len(all) && all[i+1].Step == all[i].Step {
			continue
		}
		end := i
		if i+1 < len(all) {
			end = i + 1
		}
		c.Bands = append(c.Bands, Band{X: x(all[from].T), W: x(all[end].T) - x(all[from].T), Step: all[i].Step, Odd: len(c.Bands)%2 == 1})
		from = i + 1
	}
	every := len(all)/700 + 1
	for _, sig := range []struct {
		name, unit string
		get        func(Sample) *float64
	}{
		{"Temperature", "°C", func(s Sample) *float64 { return s.Temp }},
		{"Conductivity", "mS/cm", func(s Sample) *float64 { return s.Cond }},
		{"Flow", "m³/h", func(s Sample) *float64 { return s.Flow }},
	} {
		top := 0.0
		for _, s := range all {
			if v := sig.get(s); v != nil {
				top = max(top, *v)
			}
		}
		if top <= 0 {
			continue
		}
		p := Panel{Name: sig.name, Unit: sig.unit, Top: num(top)}
		var line []string
		flush := func() {
			if len(line) > 1 {
				p.Lines = append(p.Lines, strings.Join(line, " "))
			}
			line = nil
		}
		for i := 0; i < len(all); i += every {
			v := sig.get(all[i])
			if v == nil {
				flush()
				continue
			}
			y := panelHeight - max(*v, 0)/top*(panelHeight-8)
			line = append(line, fmt.Sprintf("%.1f,%.1f", x(all[i].T), y))
		}
		flush()
		c.Panels = append(c.Panels, p)
	}
	return c
}

// VesselCard is one vessel on the board.
type VesselCard struct {
	Vessel  Vessel
	State   State
	Product Product
	Left    time.Duration // until the hold ends, negative when it is over
	Percent float64       // progress of a running cleaning by time
}

// Limited reports whether a hold time applies.
func (c VesselCard) Limited() bool { return !c.State.Until.IsZero() }

// Over reports whether the hold time has passed.
func (c VesselCard) Over() bool { return c.Limited() && c.Left < 0 }

// Soon reports whether less than a quarter of the hold time is left.
func (c VesselCard) Soon() bool {
	return c.Limited() && c.Left >= 0 && c.Left < c.State.Until.Sub(c.State.Since)/4
}

// Past is the time since the hold ended.
func (c VesselCard) Past() time.Duration { return -c.Left }

// Board is the dashboard.
type Board struct {
	Cards      []VesselCard
	Counts     map[string]int
	Review     []CleaningRow
	Late       []CleaningRow
	Exceptions []ProofRow // of the last 30 days, without proof
	Proven     int
	Changes    int // batches of the last 30 days that needed a cleaning
}

func (s *Service) cards(tx *store.Tx) []VesselCard {
	at := now()
	all := s.history(tx, 0)
	var out []VesselCard
	for _, v := range s.vessels.List(tx, func(v Vessel) bool { return v.Active }) {
		h := all[v.ID]
		if h == nil {
			h = &past{}
		}
		c := VesselCard{Vessel: v, State: h.state(v, at)}
		if id := c.State.Batch.ProductID; id != 0 {
			c.Product, _ = s.products.Get(tx, id)
		}
		if c.Limited() {
			c.Left = c.State.Until.Sub(at)
		}
		if c.State.Kind == VesselCleaning && c.State.Cleaning.Planned() > 0 {
			c.Percent = min(100, float64(at.Sub(c.State.Since))/float64(c.State.Cleaning.Planned())*100)
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Vessel.Code < out[j].Vessel.Code })
	return out
}

// Board loads the dashboard.
func (s *Service) Board() (Board, error) {
	b := Board{Counts: map[string]int{}}
	err := s.db.View(func(tx *store.Tx) error { b.Cards = s.cards(tx); return nil })
	if err != nil {
		return b, err
	}
	for _, c := range b.Cards {
		b.Counts[c.State.Kind]++
	}
	if b.Review, err = s.Cleanings(CleaningFilter{State: CleaningReview}); err != nil {
		return b, err
	}
	if b.Late, err = s.Cleanings(CleaningFilter{State: "late"}); err != nil {
		return b, err
	}
	rows, err := s.Proof(ProofFilter{From: now().AddDate(0, 0, -30)})
	for _, r := range rows {
		switch r.Verdict {
		case Exception, Lost:
			b.Exceptions = append(b.Exceptions, r)
			b.Changes++
		case Proven:
			b.Proven++
			b.Changes++
		}
	}
	return b, err
}

// Event is one line in the timeline of a vessel.
type Event struct {
	At       time.Time
	End      time.Time
	Kind     string // batch, cleaning, opening
	Batch    Batch
	Product  Product
	Cleaning Cleaning
	Opening  Opening
	Verdict  string
}

func (e Event) created() time.Time {
	switch e.Kind {
	case "batch":
		return e.Batch.CreatedAt
	case "cleaning":
		return e.Cleaning.CreatedAt
	}
	return e.Opening.CreatedAt
}

// VesselView is everything shown on a vessel page.
type VesselView struct {
	Card    VesselCard
	Events  []Event
	History []audit.Entry
}

// VesselDetail loads a vessel with its timeline, newest first.
func (s *Service) VesselDetail(id int64) (VesselView, error) {
	var v VesselView
	err := s.db.View(func(tx *store.Tx) error {
		vessel, err := s.vessels.Get(tx, id)
		if err != nil {
			return err
		}
		v.Card = VesselCard{Vessel: vessel, State: s.stateOf(tx, vessel, now())}
		for _, c := range s.cards(tx) {
			if c.Vessel.ID == id {
				v.Card = c
			}
		}
		batches, cleanings := map[int64]Batch{}, map[int64]Cleaning{}
		for _, b := range s.batches.List(tx, func(b Batch) bool { return b.VesselID == id }) {
			batches[b.ID] = b
		}
		for _, c := range s.cleanings.List(tx, func(c Cleaning) bool { return c.VesselID == id }) {
			cleanings[c.ID] = c
			v.Events = append(v.Events, Event{At: c.StartedAt, End: c.EndedAt, Kind: "cleaning", Cleaning: c})
		}
		lost := lostBatches(batches, cleanings)
		for _, b := range batches {
			p, err := s.products.Get(tx, b.ProductID)
			if err != nil {
				return err
			}
			v.Events = append(v.Events, Event{At: b.StartedAt, End: b.EndedAt, Kind: "batch", Batch: b, Product: p, Verdict: verdict(b, len(lost[b.ID]) > 0)})
		}
		for _, o := range s.openings.List(tx, func(o Opening) bool { return o.VesselID == id }) {
			v.Events = append(v.Events, Event{At: o.At, Kind: "opening", Opening: o})
		}
		v.History = s.log.For(tx, "vessel", id)
		return nil
	})
	sort.Slice(v.Events, func(i, j int) bool {
		a, b := v.Events[i], v.Events[j]
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		if x, y := a.created(), b.created(); !x.Equal(y) {
			return x.After(y)
		}
		return a.Kind < b.Kind
	})
	return v, err
}

// GroupRow is one line of a report table.
type GroupRow struct {
	ID        int64
	Label     string
	Done      int
	First     int     // released without a finding and not a repeat
	Minutes   float64 // average duration
	Planned   float64 // average of the required step times
	Volume    float64 // m3
	Extra     float64 // minutes above plan, all cleanings
	sumMin    float64
	sumPlan   float64
	withTimes int
}

// Rate is the share that was right first time in percent.
func (g GroupRow) Rate() float64 {
	if g.Done == 0 {
		return 0
	}
	return float64(g.First) / float64(g.Done) * 100
}

// Over is the average time above the required step times in minutes.
func (g GroupRow) Over() float64 { return g.Minutes - g.Planned }

// Count is a label with a number.
type Count struct {
	Label string
	N     int
}

// Report holds the figures of a period.
type Report struct {
	Total     GroupRow
	Vessels   []GroupRow
	Programs  []GroupRow
	Findings  []Count
	Failed    int
	Aborted   int
	Deviation int
	Withdrawn int
	Proof     map[string]int
	Changes   int
}

// Coverage is the share of batches that needed a cleaning and have valid
// proof of it.
func (r Report) Coverage() float64 {
	if r.Changes == 0 {
		return 0
	}
	return float64(r.Proof[Proven]) / float64(r.Changes) * 100
}

// Report calculates the figures for cleanings and batches started in the
// period. Right first time counts cleanings released without a finding, not
// withdrawn later and not a repeat after a failed or aborted run. The base is
// every cleaning that was decided.
func (s *Service) Report(from, to time.Time) (Report, error) {
	r := Report{Proof: map[string]int{}}
	err := s.db.View(func(tx *store.Tx) error {
		vessels, programs, finds := map[int64]*GroupRow{}, map[string]*GroupRow{}, map[string]int{}
		volume := map[int64]float64{}
		for _, x := range s.results.List(tx, nil) {
			volume[x.CleaningID] += x.Volume()
		}
		all := s.cleanings.List(tx, nil)
		sort.SliceStable(all, func(i, j int) bool { return all[i].StartedAt.Before(all[j].StartedAt) })
		broken := map[int64]bool{} // vessel whose last attempt did not succeed
		for _, c := range all {
			repeat := broken[c.VesselID]
			switch c.State {
			case CleaningFailed, CleaningAborted:
				broken[c.VesselID] = true
			case CleaningReleased, CleaningWithdrawn:
				broken[c.VesselID] = false
			}
			if c.StartedAt.Before(from) || !c.StartedAt.Before(to) || c.State == CleaningRunning || c.State == CleaningReview {
				continue
			}
			v, err := s.vessels.Get(tx, c.VesselID)
			if err != nil {
				return err
			}
			if vessels[v.ID] == nil {
				vessels[v.ID] = &GroupRow{ID: v.ID, Label: v.Label()}
			}
			if programs[c.Program] == nil {
				programs[c.Program] = &GroupRow{ID: c.ProgramID, Label: c.Program}
			}
			for _, g := range []*GroupRow{&r.Total, vessels[v.ID], programs[c.Program]} {
				g.Done++
				if c.State == CleaningReleased && len(c.Findings) == 0 && !repeat {
					g.First++
				}
				g.Volume += volume[c.ID]
				if c.State != CleaningAborted {
					g.withTimes++
					g.sumMin += c.Duration().Minutes()
					g.sumPlan += c.Planned().Minutes()
				}
			}
			switch {
			case c.State == CleaningFailed:
				r.Failed++
			case c.State == CleaningAborted:
				r.Aborted++
			case c.State == CleaningWithdrawn:
				r.Withdrawn++
			case c.Deviation != "":
				r.Deviation++
			}
			for _, f := range c.Findings {
				label, _, _ := strings.Cut(f, ":")
				finds[label]++
			}
		}
		finish := func(g *GroupRow) {
			if g.withTimes > 0 {
				g.Minutes, g.Planned = g.sumMin/float64(g.withTimes), g.sumPlan/float64(g.withTimes)
				g.Extra = g.sumMin - g.sumPlan
			}
		}
		finish(&r.Total)
		for _, g := range vessels {
			finish(g)
			r.Vessels = append(r.Vessels, *g)
		}
		for _, g := range programs {
			finish(g)
			r.Programs = append(r.Programs, *g)
		}
		for l, n := range finds {
			r.Findings = append(r.Findings, Count{l, n})
		}
		return nil
	})
	if err != nil {
		return r, err
	}
	sort.Slice(r.Vessels, func(i, j int) bool { return r.Vessels[i].Label < r.Vessels[j].Label })
	sort.Slice(r.Programs, func(i, j int) bool { return r.Programs[i].Label < r.Programs[j].Label })
	sort.Slice(r.Findings, func(i, j int) bool {
		if r.Findings[i].N != r.Findings[j].N {
			return r.Findings[i].N > r.Findings[j].N
		}
		return r.Findings[i].Label < r.Findings[j].Label
	})
	rows, err := s.Proof(ProofFilter{From: from, To: to})
	for _, x := range rows {
		if x.Verdict == "" {
			continue
		}
		r.Proof[x.Verdict]++
		if x.Verdict != Allowed {
			r.Changes++
		}
	}
	return r, err
}
