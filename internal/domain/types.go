// Package domain holds the cleaning records, the changeover rules and the
// proof that a vessel was clean when a batch started.
package domain

import (
	"math"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/cleaning-in-place-log/internal/platform/store"
)

// Cleaning levels. A higher level always satisfies a lower one.
const (
	LevelNone  = 0 // next batch may follow without cleaning
	LevelRinse = 1 // water only
	LevelWash  = 2 // detergent and rinse
	LevelFull  = 3 // detergent, rinse and sanitising step
)

var levelNames = []string{"No cleaning", "Rinse", "Wash", "Full"}

// LevelName returns the text shown for a level.
func LevelName(l int) string {
	if l < 0 || l >= len(levelNames) {
		return "?"
	}
	return levelNames[l]
}

// Vessel kinds. A program is written for one kind or for all.
const (
	KindAny    = "any"
	KindTank   = "tank"
	KindLine   = "line"
	KindFiller = "filler"
	KindOther  = "other"
)

// Program states.
//
//	draft -> approved -> retired (by hand or when a newer version is approved)
const (
	ProgramDraft    = "draft"
	ProgramApproved = "approved"
	ProgramRetired  = "retired"
)

// Cleaning states.
//
//	running -> review -> released (-> withdrawn when a late result fails)
//	running -> aborted; review -> failed
const (
	CleaningRunning   = "running"
	CleaningReview    = "review"
	CleaningReleased  = "released"
	CleaningFailed    = "failed"
	CleaningAborted   = "aborted"
	CleaningWithdrawn = "withdrawn"
)

// Step kinds. Rinses are judged by the conductivity at their end, all other
// steps by the time spent inside the limits.
const (
	StepPreRinse = "pre-rinse"
	StepCaustic  = "caustic"
	StepAcid     = "acid"
	StepRinse    = "rinse"
	StepSanitise = "sanitise"
	StepDrain    = "drain"
)

// Vessel is a tank, line or machine that is cleaned as one unit.
type Vessel struct {
	store.Meta
	Code           string  `json:"code"`
	Name           string  `json:"name"`
	Kind           string  `json:"kind"`
	Area           string  `json:"area"`
	Skid           string  `json:"skid"`             // CIP unit that serves it; one cleaning at a time
	PipeMM         float64 `json:"pipe_mm"`          // inner diameter of the widest pipe, 0 = not given
	MinFlow        float64 `json:"min_flow"`         // m3/h this vessel needs, 0 = program value only
	CleanHoldHours float64 `json:"clean_hold_hours"` // clean status lasts this long, 0 = no limit
	DirtyHoldHours float64 `json:"dirty_hold_hours"` // cleaning must start within, 0 = no limit
	Active         bool    `json:"active"`
}

// Label is code and name together.
func (v Vessel) Label() string { return v.Code + " " + v.Name }

// Velocity is the flow speed in m/s at MinFlow in the widest pipe:
// v = Q / 3600 / (pi/4 * d^2).
func (v Vessel) Velocity() float64 {
	if v.PipeMM <= 0 || v.MinFlow <= 0 {
		return 0
	}
	d := v.PipeMM / 1000
	return v.MinFlow / 3600 / (math.Pi / 4 * d * d)
}

// Family groups products that leave a similar residue.
type Family struct {
	store.Meta
	Name string `json:"name"`
	Note string `json:"note"`
}

// Product is what a batch contains.
type Product struct {
	store.Meta
	Code     string `json:"code"`
	Name     string `json:"name"`
	FamilyID int64  `json:"family_id"`
	Active   bool   `json:"active"`
}

// Label is code and name together.
func (p Product) Label() string { return p.Code + " " + p.Name }

// Rule sets the cleaning level between two families. It wins over the
// defaults in Settings, except for the same product twice.
type Rule struct {
	store.Meta
	FromID int64 `json:"from_id"`
	ToID   int64 `json:"to_id"`
	Level  int   `json:"level"`
}

// Settings are the site rules. There is one record.
type Settings struct {
	store.Meta
	SameProduct     int  `json:"same_product"`
	SameFamily      int  `json:"same_family"`
	OtherFamily     int  `json:"other_family"`
	AfterOpening    int  `json:"after_opening"`
	CampaignBatches int  `json:"campaign_batches"` // batches in a row without cleaning, 0 = no limit
	CampaignLevel   int  `json:"campaign_level"`   // level needed once the campaign limit is reached
	MaxGapSeconds   int  `json:"max_gap_seconds"`  // longer gaps in a trace do not count as contact time
	SecondPerson    bool `json:"second_person"`    // the reviewer must not have run the cleaning
}

// DefaultSettings are used until the site saves its own.
func DefaultSettings() Settings {
	return Settings{SameProduct: LevelNone, SameFamily: LevelWash, OtherFamily: LevelFull, AfterOpening: LevelFull,
		CampaignBatches: 5, CampaignLevel: LevelWash, MaxGapSeconds: 60, SecondPerson: true}
}

// StepSpec is what one program step demands. Zero means the limit is not
// checked.
type StepSpec struct {
	Seq     int     `json:"seq"`
	Kind    string  `json:"kind"`
	Name    string  `json:"name"`
	Minutes float64 `json:"minutes"`
	TempMin float64 `json:"temp_min"` // degrees C
	TempMax float64 `json:"temp_max"`
	CondMin float64 `json:"cond_min"` // mS/cm
	CondMax float64 `json:"cond_max"`
	FlowMin float64 `json:"flow_min"` // m3/h
}

// IsRinse reports whether the conductivity limit applies to the end only.
func (s StepSpec) IsRinse() bool {
	return s.Kind == StepPreRinse || s.Kind == StepRinse || s.Kind == StepDrain
}

// Limits describes the demands in words.
func (s StepSpec) Limits() string {
	parts := []string{num(s.Minutes) + " min"}
	add := func(name, unit string, lo, hi float64) {
		switch {
		case lo > 0 && hi > 0:
			parts = append(parts, name+" "+num(lo)+" to "+num(hi)+" "+unit)
		case lo > 0:
			parts = append(parts, name+" at least "+num(lo)+" "+unit)
		case hi > 0:
			parts = append(parts, name+" at most "+num(hi)+" "+unit)
		}
	}
	add("temperature", "°C", s.TempMin, s.TempMax)
	cond := "conductivity"
	if s.IsRinse() && s.CondMax > 0 {
		cond = "conductivity at the end"
	}
	add(cond, "mS/cm", s.CondMin, s.CondMax)
	add("flow", "m³/h", s.FlowMin, 0)
	return strings.Join(parts, ", ")
}

// CheckSpec is a verification after the cleaning.
type CheckSpec struct {
	Seq     int     `json:"seq"`
	Name    string  `json:"name"`
	Point   string  `json:"point"` // where to look or swab
	Numeric bool    `json:"numeric"`
	Unit    string  `json:"unit"`
	Max     float64 `json:"max"`  // highest accepted value when numeric
	Late    bool    `json:"late"` // result arrives after release, e.g. a culture
}

// Demand describes the acceptance limit.
func (c CheckSpec) Demand() string {
	if !c.Numeric {
		return "pass or fail"
	}
	return strings.TrimSpace("at most " + num(c.Max) + " " + c.Unit)
}

// Program is one version of a cleaning recipe.
type Program struct {
	store.Meta
	Code       string      `json:"code"`
	Name       string      `json:"name"`
	Version    int         `json:"version"`
	Level      int         `json:"level"`
	Kind       string      `json:"kind"`
	Status     string      `json:"status"`
	Steps      []StepSpec  `json:"steps"`  // replaced whole
	Checks     []CheckSpec `json:"checks"` // replaced whole
	Author     string      `json:"author"` // last person who changed it
	ApprovedBy string      `json:"approved_by"`
	ApprovedAt time.Time   `json:"approved_at"`
}

// Label is code, version and name.
func (p Program) Label() string {
	return p.Code + " v" + strconv.Itoa(p.Version) + " " + p.Name
}

// Minutes is the sum of the required step times.
func (p Program) Minutes() float64 {
	t := 0.0
	for _, s := range p.Steps {
		t += s.Minutes
	}
	return t
}

// Fits reports whether the program is written for the vessel.
func (p Program) Fits(v Vessel) bool { return p.Kind == KindAny || p.Kind == v.Kind }

// Batch is one production batch in one vessel. Need, EvidenceID and
// Exception are fixed when it starts, so later rule changes do not rewrite
// the proof.
type Batch struct {
	store.Meta
	Number      string    `json:"number"`
	VesselID    int64     `json:"vessel_id"`
	ProductID   int64     `json:"product_id"`
	PreviousID  int64     `json:"previous_id"`
	StartedAt   time.Time `json:"started_at"`
	EndedAt     time.Time `json:"ended_at"`
	StartedBy   string    `json:"started_by"`
	EndedBy     string    `json:"ended_by"`
	Need        int       `json:"need"`
	EvidenceID  int64     `json:"evidence_id"`
	Exception   string    `json:"exception"`
	ExceptionBy string    `json:"exception_by"`
	Missing     string    `json:"missing"` // what the check found when an exception was made
	Void        bool      `json:"void"`
	VoidReason  string    `json:"void_reason"`
}

// Open reports whether the batch still occupies the vessel.
func (b Batch) Open() bool { return !b.StartedAt.IsZero() && !b.Void && b.EndedAt.IsZero() }

// Opening records that a vessel was opened or soiled outside production, so
// an earlier cleaning no longer counts.
type Opening struct {
	store.Meta
	VesselID int64     `json:"vessel_id"`
	At       time.Time `json:"at"`
	Reason   string    `json:"reason"`
	By       string    `json:"by"`
}

// Cleaning is one run of a program on a vessel. The program is copied at the
// start.
type Cleaning struct {
	store.Meta
	VesselID  int64       `json:"vessel_id"`
	ProgramID int64       `json:"program_id"`
	Program   string      `json:"program"`
	Level     int         `json:"level"`
	Steps     []StepSpec  `json:"steps"`
	Checks    []CheckSpec `json:"checks"`
	MinFlow   float64     `json:"min_flow"` // of the vessel at the start
	BatchID   int64       `json:"batch_id"` // batch before the cleaning, 0 = none
	StartedAt time.Time   `json:"started_at"`
	EndedAt   time.Time   `json:"ended_at"`
	Operator  string      `json:"operator"`
	State     string      `json:"state"`
	DirtyMax  float64     `json:"dirty_max"` // hours allowed at the start
	Dirty     float64     `json:"dirty"`     // hours between soiling and start
	DecidedBy string      `json:"decided_by"`
	DecidedAt time.Time   `json:"decided_at"`
	Deviation string      `json:"deviation"` // reason for release in spite of findings
	Findings  []string    `json:"findings"`  // open findings at the decision
	Reason    string      `json:"reason"`    // why it was failed, aborted or withdrawn
}

// Counts reports whether the cleaning is valid evidence.
func (c Cleaning) Counts() bool { return c.State == CleaningReleased }

// Duration is the time from start to end, or to now.
func (c Cleaning) Duration() time.Duration {
	if c.EndedAt.IsZero() {
		return time.Since(c.StartedAt)
	}
	return c.EndedAt.Sub(c.StartedAt)
}

// Planned is the sum of the required step times.
func (c Cleaning) Planned() time.Duration {
	return time.Duration(Program{Steps: c.Steps}.Minutes() * float64(time.Minute))
}

// StepResult is what happened in one step. Values are nil when not recorded.
type StepResult struct {
	store.Meta
	CleaningID int64    `json:"cleaning_id"`
	Seq        int      `json:"seq"`
	Source     string   `json:"source"` // manual or trace
	Minutes    float64  `json:"minutes"`
	Effective  float64  `json:"effective"` // minutes inside all limits
	TempLow    *float64 `json:"temp_low"`
	TempHigh   *float64 `json:"temp_high"`
	CondLow    *float64 `json:"cond_low"`
	CondHigh   *float64 `json:"cond_high"`
	CondEnd    *float64 `json:"cond_end"`
	FlowLow    *float64 `json:"flow_low"`
	FlowAvg    *float64 `json:"flow_avg"`
	ChemLot    string   `json:"chem_lot"`
	Note       string   `json:"note"`
	By         string   `json:"by"`
}

// Sources of a step result.
const (
	SourceManual = "manual"
	SourceTrace  = "trace"
)

// Volume is the liquid moved in the step in m3: average flow * minutes / 60.
func (r StepResult) Volume() float64 {
	if r.FlowAvg == nil {
		return 0
	}
	return *r.FlowAvg * r.Minutes / 60
}

// CheckResult is one reading of a check. The newest reading counts and older
// ones stay visible.
type CheckResult struct {
	store.Meta
	CleaningID int64     `json:"cleaning_id"`
	Seq        int       `json:"seq"`
	Pass       bool      `json:"pass"`
	Value      float64   `json:"value"`
	Note       string    `json:"note"`
	By         string    `json:"by"`
	At         time.Time `json:"at"`
}

// Sample is one line of a recorder trace.
type Sample struct {
	T    int64    `json:"t"` // unix seconds
	Step int      `json:"s"`
	Temp *float64 `json:"c,omitempty"`
	Cond *float64 `json:"m,omitempty"`
	Flow *float64 `json:"f,omitempty"`
}

// Trace is a block of samples of one cleaning.
type Trace struct {
	store.Meta
	CleaningID int64    `json:"cleaning_id"`
	Samples    []Sample `json:"samples"`
}

func num(v float64) string { return strconv.FormatFloat(math.Round(v*1000)/1000, 'f', -1, 64) }

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }

func hours(h float64) time.Duration { return time.Duration(h * float64(time.Hour)) }
