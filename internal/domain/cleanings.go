package domain

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/cleaning-in-place-log/internal/platform/audit"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/fault"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/store"
)

// StartCleaning begins a run of an approved program. The CIP unit can serve
// one vessel at a time.
func (s *Service) StartCleaning(actor string, vesselID, programID int64, when time.Time) (int64, error) {
	at, err := stamp("started_at", when)
	if err != nil {
		return 0, err
	}
	var c Cleaning
	err = s.db.Update(func(tx *store.Tx) error {
		v, err := s.vessels.Get(tx, vesselID)
		if err != nil {
			return fault.Invalid("vessel_id", "Choose a vessel.")
		}
		p, err := s.programs.Get(tx, programID)
		if err != nil {
			return fault.Invalid("program_id", "Choose a program.")
		}
		switch {
		case !v.Active:
			return fault.Invalid("vessel_id", "Vessel %s is out of use.", v.Code)
		case p.Status != ProgramApproved:
			return fault.Invalid("program_id", "Program %s is not approved.", p.Label())
		case !p.Fits(v):
			return fault.Invalid("program_id", "Program %s is written for a %s. %s is a %s.", p.Code, p.Kind, v.Code, v.Kind)
		}
		h := s.history(tx, v.ID)[v.ID]
		if b := h.lastBatch(); b.Open() {
			return fault.Invalid("vessel_id", "Batch %s is still in %s. Finish it first.", b.Number, v.Code)
		}
		if a := h.active(); a.ID != 0 {
			return fault.Invalid("vessel_id", "Cleaning %d of %s is not decided yet.", a.ID, v.Code)
		}
		if v.Skid != "" {
			for _, x := range s.cleanings.List(tx, func(x Cleaning) bool { return x.State == CleaningRunning }) {
				if o, err := s.vessels.Get(tx, x.VesselID); err == nil && same(o.Skid, v.Skid) {
					return fault.Invalid("vessel_id", "CIP unit %s is cleaning %s. It can serve one vessel at a time.", v.Skid, o.Code)
				}
			}
		}
		if at, err = notBefore("started_at", at, h.latest()); err != nil {
			return err
		}
		c = Cleaning{VesselID: v.ID, ProgramID: p.ID, Program: p.Label(), Level: p.Level, Steps: p.Steps, Checks: p.Checks,
			MinFlow: v.MinFlow, BatchID: h.lastBatch().ID, StartedAt: at, Operator: actor, State: CleaningRunning}
		// The dirty hold runs only while residue is in the vessel.
		if st := h.state(v, at); st.Kind == VesselDirty && !st.Since.IsZero() {
			first := at
			for _, x := range h.cleanings { // an earlier attempt already ended the wait
				if !x.StartedAt.Before(st.Since) && x.StartedAt.Before(first) {
					first = x.StartedAt
				}
			}
			c.Dirty, c.DirtyMax = math.Round(first.Sub(st.Since).Hours()*100)/100, v.DirtyHoldHours
		}
		if err := s.cleanings.Insert(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "started", "cleaning", c.ID, v.Code+" with "+c.Program)
	})
	return c.ID, err
}

func (s *Service) editable(tx *store.Tx, id int64) (Cleaning, error) {
	c, err := s.cleanings.Get(tx, id)
	if err != nil {
		return c, err
	}
	if c.State != CleaningRunning && c.State != CleaningReview {
		return c, fault.Invalid("", "This cleaning is already decided. Its record cannot be changed.")
	}
	return c, nil
}

func (c Cleaning) step(seq int) (StepSpec, bool) {
	if seq < 1 || seq > len(c.Steps) {
		return StepSpec{}, false
	}
	return c.Steps[seq-1], true
}

func (s *Service) result(tx *store.Tx, cleaning int64, seq int) (StepResult, bool) {
	return s.results.First(tx, func(r StepResult) bool { return r.CleaningID == cleaning && r.Seq == seq })
}

// RecordStep stores the values an operator read for one step. A second entry
// replaces the first; the audit trail keeps both.
func (s *Service) RecordStep(actor string, id int64, r StepResult) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.editable(tx, id)
		if err != nil {
			return err
		}
		sp, ok := c.step(r.Seq)
		if !ok {
			return store.ErrNotFound
		}
		if old, found := s.result(tx, id, r.Seq); found && old.Source == SourceTrace {
			// Recorded values stay; only the remarks can be added.
			old.ChemLot, old.Note = r.ChemLot, r.Note
			if err := s.results.Update(tx, &old); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "changed remarks", "cleaning", id, fmt.Sprintf("%d %s: chemical lot %s, note %s", r.Seq, sp.Name, r.ChemLot, r.Note))
		}
		r.CleaningID, r.Source, r.By, r.Effective = id, SourceManual, actor, 0
		if r.TempLow != nil && r.TempHigh != nil && *r.TempHigh < *r.TempLow {
			return fault.Invalid("temp_high", "The highest temperature is below the lowest.")
		}
		if r.FlowAvg == nil {
			r.FlowAvg = r.FlowLow // best value there is for the volume
		}
		problems := Judge(sp, c.MinFlow, r)
		for _, p := range problems {
			if strings.HasPrefix(p, "no ") {
				return fault.Invalid("", "The program needs this value: %s.", p)
			}
		}
		if len(problems) == 0 {
			r.Effective = r.Minutes
		} else if r.Note == "" {
			return fault.Invalid("note", "The step is outside its limits: %s. Describe what happened.", strings.Join(problems, "; "))
		}
		return s.putResult(tx, actor, c, sp, r)
	})
}

func (s *Service) putResult(tx *store.Tx, actor string, c Cleaning, sp StepSpec, r StepResult) error {
	action := "recorded step"
	var err error
	if old, found := s.result(tx, c.ID, r.Seq); found {
		if r.Source == SourceTrace {
			r.ChemLot, r.Note = old.ChemLot, old.Note
			if old.Source == SourceTrace {
				r.Meta = old.Meta // no audit line for every block a controller sends
				return s.results.Update(tx, &r)
			}
		}
		action = "changed step"
		r.Meta = old.Meta
		err = s.results.Update(tx, &r)
	} else {
		err = s.results.Insert(tx, &r)
	}
	if err != nil {
		return err
	}
	return s.log.Add(tx, actor, action, "cleaning", c.ID, fmt.Sprintf("%d %s: %s", r.Seq, sp.Name, r.Summary()))
}

// Summary puts the values of a step in one line.
func (r StepResult) Summary() string {
	parts := []string{num(r.Minutes) + " min"}
	if r.Source == SourceTrace {
		parts[0] = num(r.Effective) + " of " + num(r.Minutes) + " min inside the limits"
	}
	span := func(name, unit string, lo, hi *float64) {
		switch {
		case lo != nil && hi != nil && *lo != *hi:
			parts = append(parts, name+" "+num(*lo)+" to "+num(*hi)+" "+unit)
		case lo != nil:
			parts = append(parts, name+" "+num(*lo)+" "+unit)
		case hi != nil:
			parts = append(parts, name+" up to "+num(*hi)+" "+unit)
		}
	}
	span("temperature", "°C", r.TempLow, r.TempHigh)
	span("conductivity", "mS/cm", r.CondLow, r.CondHigh)
	if r.CondEnd != nil {
		parts = append(parts, "at the end "+num(*r.CondEnd)+" mS/cm")
	}
	span("flow", "m³/h", r.FlowLow, r.FlowAvg)
	if r.ChemLot != "" {
		parts = append(parts, "chemical lot "+r.ChemLot)
	}
	return strings.Join(parts, ", ")
}

// AddSamples stores recorder values and recalculates the steps they belong
// to. replace drops the trace recorded so far.
func (s *Service) AddSamples(actor string, id int64, samples []Sample, replace bool) (int, error) {
	if len(samples) == 0 {
		return 0, fault.Invalid("file", "There are no values.")
	}
	total := 0
	err := s.db.Update(func(tx *store.Tx) error {
		c, err := s.editable(tx, id)
		if err != nil {
			return err
		}
		limit := now().Add(time.Minute)
		if !c.EndedAt.IsZero() {
			limit = c.EndedAt.Add(time.Minute)
		}
		for i, x := range samples {
			t := time.Unix(x.T, 0)
			if t.Before(c.StartedAt.Truncate(time.Minute)) || t.After(limit) {
				return fault.Invalid("file", "Value %d has the time %s. The cleaning runs from %s to %s.", i+1, t.Local().Format("2 Jan 2006 15:04:05"),
					c.StartedAt.Local().Format("2 Jan 2006 15:04"), limit.Local().Format("2 Jan 2006 15:04"))
			}
			if _, ok := c.step(x.Step); !ok {
				return fault.Invalid("file", "Value %d belongs to step %d. The program has %d steps.", i+1, x.Step, len(c.Steps))
			}
		}
		all := samples
		old := s.traces.List(tx, func(t Trace) bool { return t.CleaningID == id })
		if replace {
			for _, t := range old {
				if err := s.traces.Delete(tx, t.ID); err != nil {
					return err
				}
			}
			// A step that came from the old trace and is not in the new one
			// has no values any more.
			in := map[int]bool{}
			for _, x := range samples {
				in[x.Step] = true
			}
			for _, r := range s.results.List(tx, func(r StepResult) bool { return r.CleaningID == id && r.Source == SourceTrace && !in[r.Seq] }) {
				if err := s.results.Delete(tx, r.ID); err != nil {
					return err
				}
			}
		} else {
			before := []Sample{}
			for _, t := range old {
				before = append(before, t.Samples...)
			}
			all = append(before, samples...)
		}
		all = arrange(all)
		if total = len(all); total > maxSamples {
			return fault.Invalid("file", "A cleaning can have %d values.", maxSamples)
		}
		if err := s.traces.Insert(tx, &Trace{CleaningID: id, Samples: arrange(samples)}); err != nil {
			return err
		}
		set := s.rulesOf(tx)
		for _, sp := range c.Steps {
			if r, ok := Reduce(sp, c.MinFlow, all, set.MaxGapSeconds); ok {
				r.CleaningID, r.By = id, actor
				if err := s.putResult(tx, actor, c, sp, r); err != nil {
					return err
				}
			}
		}
		if replace {
			return s.log.Add(tx, actor, "imported trace", "cleaning", id, fmt.Sprintf("%d values", total))
		}
		return nil
	})
	return total, err
}

// FinishCleaning ends the run and hands it to the reviewer.
func (s *Service) FinishCleaning(actor string, id int64, when time.Time) error {
	at, err := stamp("ended_at", when)
	if err != nil {
		return err
	}
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.cleanings.Get(tx, id)
		if err != nil {
			return err
		}
		if c.State != CleaningRunning {
			return fault.Invalid("", "The cleaning is not running.")
		}
		floor := c.StartedAt
		for _, t := range s.traces.List(tx, func(t Trace) bool { return t.CleaningID == id }) {
			if n := len(t.Samples); n > 0 && time.Unix(t.Samples[n-1].T, 0).After(floor) {
				floor = time.Unix(t.Samples[n-1].T, 0).UTC()
			}
		}
		if at, err = notBefore("ended_at", at, floor); err != nil {
			return err
		}
		c.EndedAt, c.State = at, CleaningReview
		if err := s.cleanings.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "finished", "cleaning", id, "after "+num(c.Duration().Minutes())+" min")
	})
}

// AbortCleaning stops a run. The vessel stays dirty.
func (s *Service) AbortCleaning(actor string, id int64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.cleanings.Get(tx, id)
		if err != nil {
			return err
		}
		if c.State != CleaningRunning {
			return fault.Invalid("", "Only a running cleaning can be aborted.")
		}
		c.State, c.EndedAt, c.DecidedAt, c.DecidedBy, c.Reason = CleaningAborted, now(), now(), actor, reason
		if c.EndedAt.Before(c.StartedAt) {
			c.EndedAt = c.StartedAt
		}
		if err := s.cleanings.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "aborted", "cleaning", id, reason)
	})
}

// RecordCheck stores a reading. After the release only late checks are open;
// a failed one withdraws the clean status.
func (s *Service) RecordCheck(actor string, id int64, r CheckResult) (withdrawn bool, err error) {
	err = s.db.Update(func(tx *store.Tx) error {
		c, err := s.cleanings.Get(tx, id)
		if err != nil {
			return err
		}
		if r.Seq < 1 || r.Seq > len(c.Checks) {
			return store.ErrNotFound
		}
		sp := c.Checks[r.Seq-1]
		switch c.State {
		case CleaningReview:
		case CleaningReleased:
			if !sp.Late {
				return fault.Invalid("", "The cleaning is released. Only late results can still be added.")
			}
		case CleaningRunning:
			return fault.Invalid("", "Finish the cleaning before you check the vessel.")
		default:
			return fault.Invalid("", "This cleaning is already decided.")
		}
		if sp.Numeric {
			r.Pass = r.Value <= sp.Max
		} else {
			r.Value = 0
		}
		if !r.Pass && r.Note == "" {
			return fault.Invalid("note", "Describe what you found.")
		}
		r.CleaningID, r.By, r.At = id, actor, now()
		if err := s.checks.Insert(tx, &r); err != nil {
			return err
		}
		word := "passed"
		if !r.Pass {
			word = "failed"
		}
		detail := sp.Name + " " + word
		if sp.Numeric {
			detail += ": " + strings.TrimSpace(num(r.Value)+" "+sp.Unit)
		}
		if err := s.log.Add(tx, actor, "recorded check", "cleaning", id, detail); err != nil {
			return err
		}
		if c.State == CleaningReleased && !r.Pass {
			withdrawn = true
			c.State, c.Reason = CleaningWithdrawn, "Late result failed: "+detail+". "+r.Note
			if err := s.cleanings.Update(tx, &c); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "withdrew", "cleaning", id, c.Reason)
		}
		return nil
	})
	return withdrawn, err
}

// WithdrawCleaning takes back a release, for example after a complaint.
func (s *Service) WithdrawCleaning(actor string, id int64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.cleanings.Get(tx, id)
		if err != nil {
			return err
		}
		if c.State != CleaningReleased {
			return fault.Invalid("", "Only a released cleaning can be withdrawn.")
		}
		c.State, c.Reason = CleaningWithdrawn, reason
		if err := s.cleanings.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "withdrew", "cleaning", id, reason)
	})
}

// StepView is a program step with what happened.
type StepView struct {
	Spec     StepSpec
	Result   StepResult
	Done     bool
	Problems []string
	Flow     float64 // m3/h that apply here
}

// CheckView is a check with its readings, newest first.
type CheckView struct {
	Spec    CheckSpec
	Results []CheckResult
}

// Last is the reading that counts.
func (c CheckView) Last() CheckResult { return c.Results[0] }

// evaluate returns the steps, the checks, the findings that stand in the way
// of a clean release and the late results that are still open.
func (s *Service) evaluate(tx *store.Tx, c Cleaning) (steps []StepView, checks []CheckView, findings, open []string) {
	for _, sp := range c.Steps {
		v := StepView{Spec: sp, Flow: flowNeed(sp, c.MinFlow)}
		if v.Result, v.Done = s.result(tx, c.ID, sp.Seq); v.Done {
			v.Problems = Judge(sp, c.MinFlow, v.Result)
			for _, p := range v.Problems {
				findings = append(findings, fmt.Sprintf("Step %d %s: %s.", sp.Seq, sp.Name, p))
			}
		} else {
			findings = append(findings, fmt.Sprintf("Step %d %s: no record.", sp.Seq, sp.Name))
		}
		steps = append(steps, v)
	}
	for _, sp := range c.Checks {
		v := CheckView{Spec: sp, Results: s.checks.List(tx, func(r CheckResult) bool { return r.CleaningID == c.ID && r.Seq == sp.Seq })}
		sort.SliceStable(v.Results, func(i, j int) bool { return v.Results[i].ID > v.Results[j].ID })
		switch {
		case len(v.Results) == 0 && sp.Late:
			open = append(open, sp.Name)
		case len(v.Results) == 0:
			findings = append(findings, "Check "+sp.Name+": no result.")
		case !v.Last().Pass:
			findings = append(findings, "Check "+sp.Name+": failed.")
		}
		checks = append(checks, v)
	}
	if c.DirtyMax > 0 && c.Dirty > c.DirtyMax {
		findings = append(findings, fmt.Sprintf("Dirty hold: the residue stood %s h, %s h are allowed.", num(c.Dirty), num(c.DirtyMax)))
	}
	return steps, checks, findings, open
}

func (s *Service) decide(a Actor, id int64, change func(tx *store.Tx, c *Cleaning) (action, detail string, err error)) error {
	return s.db.Update(func(tx *store.Tx) error {
		c, err := s.cleanings.Get(tx, id)
		if err != nil {
			return err
		}
		if c.State != CleaningReview {
			return fault.Invalid("", "The cleaning is not waiting for a review.")
		}
		if s.rulesOf(tx).SecondPerson && same(c.Operator, a.Name) {
			return fault.Invalid("", "You ran this cleaning. Another reviewer must decide.")
		}
		_, _, c.Findings, _ = s.evaluate(tx, c)
		action, detail, err := change(tx, &c)
		if err != nil {
			return err
		}
		c.DecidedBy, c.DecidedAt = a.Name, now()
		if err := s.cleanings.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, a.Name, action, "cleaning", id, detail)
	})
}

// ReleaseCleaning declares the vessel clean. Open findings need a reason.
func (s *Service) ReleaseCleaning(a Actor, id int64, deviation string) error {
	return s.decide(a, id, func(_ *store.Tx, c *Cleaning) (string, string, error) {
		c.State = CleaningReleased
		if len(c.Findings) == 0 {
			return "released", "all steps and checks passed", nil
		}
		if deviation == "" {
			return "", "", fault.Invalid("deviation", "There are %d findings. Write down why the vessel is clean in spite of them, or fail the cleaning.", len(c.Findings))
		}
		c.Deviation = deviation
		return "released with deviation", strings.Join(c.Findings, " ") + " Reason: " + deviation, nil
	})
}

// FailCleaning rejects the run. The vessel stays dirty.
func (s *Service) FailCleaning(a Actor, id int64, reason string) error {
	return s.decide(a, id, func(_ *store.Tx, c *Cleaning) (string, string, error) {
		c.State, c.Reason = CleaningFailed, reason
		return "failed", reason, nil
	})
}

// CleaningView is everything shown on a cleaning page.
type CleaningView struct {
	Cleaning
	Vessel   Vessel
	Before   Batch // batch before
	Product  Product
	Steps    []StepView
	Checks   []CheckView
	Open     []string // late results still missing
	Volume   float64  // m3 moved in all steps
	Affected []ProofRow
	Chart    Chart
	Samples  int
	History  []audit.Entry
	Hold     time.Time // clean status ends
}

// CleaningDetail loads one cleaning.
func (s *Service) CleaningDetail(id int64) (CleaningView, error) {
	var v CleaningView
	err := s.db.View(func(tx *store.Tx) error {
		c, err := s.cleanings.Get(tx, id)
		if err != nil {
			return err
		}
		v.Cleaning = c
		if v.Vessel, err = s.vessels.Get(tx, c.VesselID); err != nil {
			return err
		}
		if c.BatchID != 0 {
			if v.Before, err = s.batches.Get(tx, c.BatchID); err != nil {
				return err
			}
			if v.Product, err = s.products.Get(tx, v.Before.ProductID); err != nil {
				return err
			}
		}
		var findings []string
		v.Steps, v.Checks, findings, v.Open = s.evaluate(tx, c)
		if c.State == CleaningRunning || c.State == CleaningReview {
			v.Findings = findings
		}
		for _, st := range v.Steps {
			v.Volume += st.Result.Volume()
		}
		if v.Vessel.CleanHoldHours > 0 && c.State == CleaningReleased {
			v.Hold = c.EndedAt.Add(hours(v.Vessel.CleanHoldHours))
		}
		var all []Sample
		for _, t := range s.traces.List(tx, func(t Trace) bool { return t.CleaningID == id }) {
			all = append(all, t.Samples...)
		}
		all = arrange(all)
		v.Samples, v.Chart = len(all), chartOf(all)
		v.History = s.log.For(tx, "cleaning", id)
		return nil
	})
	if err != nil || v.State != CleaningWithdrawn {
		return v, err
	}
	rows, err := s.Proof(ProofFilter{VesselID: v.VesselID, From: v.EndedAt, Verdict: Lost})
	if err != nil {
		return v, err
	}
	for _, r := range rows {
		if slices.Contains(r.LostTo, v.ID) {
			v.Affected = append(v.Affected, r)
		}
	}
	return v, nil
}

// CleaningRow is a cleaning in a list.
type CleaningRow struct {
	Cleaning
	Vessel Vessel
	Open   []string
}

// CleaningFilter limits a list. Zero values mean all.
type CleaningFilter struct {
	VesselID int64
	State    string // a cleaning state, "late" for open late results, "deviation"
	From, To time.Time
}

// Cleanings lists cleanings, newest first.
func (s *Service) Cleanings(f CleaningFilter) ([]CleaningRow, error) {
	var out []CleaningRow
	err := s.db.View(func(tx *store.Tx) error {
		vessels := map[int64]Vessel{}
		for _, v := range s.vessels.List(tx, nil) {
			vessels[v.ID] = v
		}
		have := map[string]bool{}
		for _, r := range s.checks.List(tx, nil) {
			have[strconv.FormatInt(r.CleaningID, 10)+"/"+strconv.Itoa(r.Seq)] = true
		}
		for _, c := range s.cleanings.List(tx, nil) {
			row := CleaningRow{Cleaning: c, Vessel: vessels[c.VesselID]}
			if c.State == CleaningReleased {
				for _, k := range c.Checks {
					if k.Late && !have[strconv.FormatInt(c.ID, 10)+"/"+strconv.Itoa(k.Seq)] {
						row.Open = append(row.Open, k.Name)
					}
				}
			}
			switch {
			case f.VesselID != 0 && c.VesselID != f.VesselID,
				!f.From.IsZero() && c.StartedAt.Before(f.From),
				!f.To.IsZero() && !c.StartedAt.Before(f.To),
				f.State == "late" && len(row.Open) == 0,
				f.State == "deviation" && c.Deviation == "",
				f.State != "" && f.State != "late" && f.State != "deviation" && c.State != f.State:
				continue
			}
			out = append(out, row)
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].StartedAt.After(out[j].StartedAt) })
	return out, err
}
