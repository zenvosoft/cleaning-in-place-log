package domain

import (
	"encoding/csv"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/cleaning-in-place-log/internal/platform/fault"
)

// maxSamples limits the trace of one cleaning: eight hours at two seconds.
const maxSamples = 15000

var timeLayouts = []string{
	"2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04", "2006-01-02T15:04",
	"02.01.2006 15:04:05", "02.01.2006 15:04",
}

func parseTime(v string) (time.Time, error) {
	v = strings.TrimSpace(v)
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	for _, l := range timeLayouts {
		if t, err := time.ParseInLocation(l, v, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("the time %q is not readable", v)
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && math.Abs(v) < 1e6 }

// ParseTrace reads a recorder file with the columns time, step, temperature,
// conductivity and flow. The first line names the columns. Commas or
// semicolons separate them; with semicolons a decimal comma is accepted.
// Empty cells mean that the signal was not recorded.
func ParseTrace(text string) ([]Sample, error) {
	bad := func(format string, args ...any) error { return fault.Invalid("file", format, args...) }
	text = strings.TrimPrefix(text, "\ufeff")
	text = strings.TrimSpace(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text))
	first, _, _ := strings.Cut(text, "\n")
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	semicolon := strings.Contains(first, ";")
	if semicolon {
		r.Comma = ';'
	}
	rows, err := r.ReadAll()
	if err != nil {
		return nil, bad("The file is not a readable CSV file: %v.", err)
	}
	if len(rows) < 2 {
		return nil, bad("The file needs a line with column names and at least one line with values.")
	}
	if len(rows)-1 > maxSamples {
		return nil, bad("The file has %d lines. The limit is %d; record less often.", len(rows)-1, maxSamples)
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		h = strings.ToLower(strings.TrimSpace(h))
		for _, name := range []string{"time", "step", "temp", "cond", "flow"} {
			if _, dup := col[name]; !dup && strings.HasPrefix(h, name) {
				col[name] = i
			}
		}
	}
	for _, need := range []string{"time", "step"} {
		if _, ok := col[need]; !ok {
			return nil, bad("The column %q is missing.", need)
		}
	}
	out := make([]Sample, 0, len(rows)-1)
	for n, row := range rows[1:] {
		cell := func(name string) string {
			i, ok := col[name]
			if !ok || i >= len(row) {
				return ""
			}
			return strings.TrimSpace(row[i])
		}
		t, err := parseTime(cell("time"))
		if err != nil {
			return nil, bad("Line %d: %v.", n+2, err)
		}
		s := Sample{T: t.Unix()}
		if s.Step, err = strconv.Atoi(cell("step")); err != nil {
			return nil, bad("Line %d: the step must be a whole number.", n+2)
		}
		for name, dst := range map[string]**float64{"temp": &s.Temp, "cond": &s.Cond, "flow": &s.Flow} {
			v := cell(name)
			if v == "" {
				continue
			}
			if semicolon {
				v = strings.Replace(v, ",", ".", 1)
			}
			f, err := strconv.ParseFloat(v, 64)
			if err != nil || !finite(f) {
				return nil, bad("Line %d: %q is not a number.", n+2, v)
			}
			*dst = &f
		}
		out = append(out, s)
	}
	return out, nil
}

// arrange sorts samples by time. When two have the same second the later one
// in the list wins.
func arrange(in []Sample) []Sample {
	at := map[int64]Sample{}
	for _, s := range in {
		at[s.T] = s
	}
	out := make([]Sample, 0, len(at))
	for _, s := range at {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out
}

// inside reports whether one sample meets every limit of a step. The
// conductivity maximum of a rinse is left out: it is judged at the end.
func inside(sp StepSpec, minFlow float64, s Sample) bool {
	in := func(v *float64, lo, hi float64) bool {
		if lo == 0 && hi == 0 {
			return true
		}
		return v != nil && *v >= lo && (hi == 0 || *v <= hi)
	}
	condMax := sp.CondMax
	if sp.IsRinse() {
		condMax = 0
	}
	return in(s.Temp, sp.TempMin, sp.TempMax) && in(s.Cond, sp.CondMin, condMax) && in(s.Flow, flowNeed(sp, minFlow), 0)
}

// flowNeed is the higher of the program and the vessel minimum. A drain and
// a step without flow limit are not checked against the vessel.
func flowNeed(sp StepSpec, minFlow float64) float64 {
	if sp.FlowMin == 0 {
		return 0
	}
	return math.Max(sp.FlowMin, minFlow)
}

// Reduce turns the samples of one step into a result. The interval between
// two samples counts as contact time when both are inside all limits and the
// gap is not longer than maxGap seconds.
func Reduce(sp StepSpec, minFlow float64, samples []Sample, maxGap int) (StepResult, bool) {
	r := StepResult{Seq: sp.Seq, Source: SourceTrace}
	low := func(p **float64, v *float64) {
		if v != nil && (*p == nil || *v < **p) {
			x := *v
			*p = &x
		}
	}
	high := func(p **float64, v *float64) {
		if v != nil && (*p == nil || *v > **p) {
			x := *v
			*p = &x
		}
	}
	found, flow, n := false, 0.0, 0
	for i, s := range samples {
		if s.Step != sp.Seq {
			continue
		}
		found = true
		low(&r.TempLow, s.Temp)
		high(&r.TempHigh, s.Temp)
		low(&r.CondLow, s.Cond)
		high(&r.CondHigh, s.Cond)
		low(&r.FlowLow, s.Flow)
		if s.Cond != nil {
			x := *s.Cond
			r.CondEnd = &x
		}
		if s.Flow != nil {
			flow += *s.Flow
			n++
		}
		if i == 0 || samples[i-1].Step != s.Step {
			continue
		}
		gap := s.T - samples[i-1].T
		r.Minutes += float64(gap) / 60
		if gap <= int64(maxGap) && inside(sp, minFlow, samples[i-1]) && inside(sp, minFlow, s) {
			r.Effective += float64(gap) / 60
		}
	}
	if n > 0 {
		avg := math.Round(flow/float64(n)*1000) / 1000
		r.FlowAvg = &avg
	}
	r.Minutes, r.Effective = math.Round(r.Minutes*100)/100, math.Round(r.Effective*100)/100
	return r, found
}

// Judge lists what is wrong with a step. An empty list means passed.
func Judge(sp StepSpec, minFlow float64, r StepResult) []string {
	var out []string
	say := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	missing := func(name string, need bool, v *float64) bool {
		if need && v == nil {
			say("no %s was recorded", name)
		}
		return !need || v == nil
	}
	flow := flowNeed(sp, minFlow)
	manual := r.Source == SourceManual
	if !missing("temperature", sp.TempMin > 0, r.TempLow) && manual && *r.TempLow < sp.TempMin {
		say("the temperature fell to %s °C, at least %s °C is needed", num(*r.TempLow), num(sp.TempMin))
	}
	if !missing("highest temperature", sp.TempMax > 0, r.TempHigh) && manual && *r.TempHigh > sp.TempMax {
		say("the temperature rose to %s °C, at most %s °C is allowed", num(*r.TempHigh), num(sp.TempMax))
	}
	if !missing("lowest conductivity", sp.CondMin > 0, r.CondLow) && manual && *r.CondLow < sp.CondMin {
		say("the conductivity fell to %s mS/cm, at least %s mS/cm is needed", num(*r.CondLow), num(sp.CondMin))
	}
	if sp.IsRinse() {
		if !missing("conductivity at the end", sp.CondMax > 0, r.CondEnd) && *r.CondEnd > sp.CondMax {
			say("the conductivity at the end was %s mS/cm, at most %s mS/cm is allowed", num(*r.CondEnd), num(sp.CondMax))
		}
	} else if !missing("highest conductivity", sp.CondMax > 0, r.CondHigh) && manual && *r.CondHigh > sp.CondMax {
		say("the conductivity rose to %s mS/cm, at most %s mS/cm is allowed", num(*r.CondHigh), num(sp.CondMax))
	}
	if !missing("flow", flow > 0, r.FlowLow) && manual && *r.FlowLow < flow {
		say("the flow fell to %s m³/h, at least %s m³/h is needed", num(*r.FlowLow), num(flow))
	}
	switch {
	case manual && r.Minutes < sp.Minutes:
		say("it lasted %s min, %s min are needed", num(r.Minutes), num(sp.Minutes))
	case !manual && r.Effective < sp.Minutes:
		say("only %s of %s min were inside the limits", num(r.Effective), num(sp.Minutes))
	}
	return out
}
