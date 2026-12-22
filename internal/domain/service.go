package domain

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/cleaning-in-place-log/internal/platform/audit"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/fault"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/store"
)

// Service is the entry point to all operations.
type Service struct {
	db        *store.DB
	log       *audit.Log
	settings  *store.Table[Settings, *Settings]
	vessels   *store.Table[Vessel, *Vessel]
	families  *store.Table[Family, *Family]
	products  *store.Table[Product, *Product]
	rules     *store.Table[Rule, *Rule]
	programs  *store.Table[Program, *Program]
	batches   *store.Table[Batch, *Batch]
	openings  *store.Table[Opening, *Opening]
	cleanings *store.Table[Cleaning, *Cleaning]
	results   *store.Table[StepResult, *StepResult]
	checks    *store.Table[CheckResult, *CheckResult]
	traces    *store.Table[Trace, *Trace]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log,
		settings:  store.NewTable[Settings](db, "settings"),
		vessels:   store.NewTable[Vessel](db, "vessels"),
		families:  store.NewTable[Family](db, "families"),
		products:  store.NewTable[Product](db, "products"),
		rules:     store.NewTable[Rule](db, "rules"),
		programs:  store.NewTable[Program](db, "programs"),
		batches:   store.NewTable[Batch](db, "batches"),
		openings:  store.NewTable[Opening](db, "openings"),
		cleanings: store.NewTable[Cleaning](db, "cleanings"),
		results:   store.NewTable[StepResult](db, "step_results"),
		checks:    store.NewTable[CheckResult](db, "check_results"),
		traces:    store.NewTable[Trace](db, "traces"),
	}
}

// Actor is the person or machine doing something.
type Actor struct {
	Name     string
	Reviewer bool
}

// now is the current time without monotonic clock and sub-seconds, so stored
// and shown times agree.
func now() time.Time { return time.Now().UTC().Truncate(time.Second) }

// stamp turns an optional time from a form into a moment that is not in the
// future. Forms carry whole minutes, so a value inside the current minute
// means now.
func stamp(field string, t time.Time) (time.Time, error) {
	n := now()
	if t.IsZero() || t.UTC().Truncate(time.Minute).Equal(n.Truncate(time.Minute)) {
		return n, nil
	}
	if t.After(n) {
		return n, fault.Invalid(field, "The time is in the future.")
	}
	return t.UTC(), nil
}

func validLevel(l int) bool { return l >= LevelNone && l <= LevelFull }

func (s *Service) rulesOf(tx *store.Tx) Settings {
	if v, ok := s.settings.First(tx, nil2[Settings]); ok {
		return v
	}
	return DefaultSettings()
}

func nil2[T any](T) bool { return true }

// Settings returns the site rules.
func (s *Service) Settings() (Settings, error) {
	var v Settings
	err := s.db.View(func(tx *store.Tx) error { v = s.rulesOf(tx); return nil })
	return v, err
}

// SaveSettings replaces the site rules.
func (s *Service) SaveSettings(actor string, n Settings) error {
	for _, l := range []int{n.SameProduct, n.SameFamily, n.OtherFamily, n.AfterOpening, n.CampaignLevel} {
		if !validLevel(l) {
			return fault.Invalid("", "Choose a cleaning level for every rule.")
		}
	}
	if n.SameProduct > n.SameFamily || n.SameFamily > n.OtherFamily {
		return fault.Invalid("other_family", "The level must not fall from same product to same family to other family.")
	}
	if n.CampaignBatches > 0 && n.CampaignLevel == LevelNone {
		return fault.Invalid("campaign_level", "Choose the cleaning that is due when the campaign limit is reached.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		old, found := s.settings.First(tx, nil2[Settings])
		var err error
		if found {
			n.Meta = old.Meta
			err = s.settings.Update(tx, &n)
		} else {
			err = s.settings.Insert(tx, &n)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "settings", n.ID, fmt.Sprintf("same product %s, same family %s, other family %s, after opening %s, campaign %d batches",
			LevelName(n.SameProduct), LevelName(n.SameFamily), LevelName(n.OtherFamily), LevelName(n.AfterOpening), n.CampaignBatches))
	})
}

// SaveVessel adds a vessel when v.ID is zero and changes it otherwise.
func (s *Service) SaveVessel(actor string, v Vessel) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.vessels.First(tx, func(x Vessel) bool { return x.ID != v.ID && same(x.Code, v.Code) }); dup {
			return fault.Invalid("code", "Vessel %s already exists.", v.Code)
		}
		if v.ID == 0 {
			v.Active = true
			if err := s.vessels.Insert(tx, &v); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "vessel", v.ID, v.Label())
		}
		old, err := s.vessels.Get(tx, v.ID)
		if err != nil {
			return err
		}
		if old.Active && !v.Active {
			if st := s.stateOf(tx, old, now()); st.Batch.ID != 0 && st.Batch.Open() || st.Cleaning.State == CleaningRunning {
				return fault.Invalid("active", "The vessel is in use. Finish the batch or the cleaning first.")
			}
		}
		v.Meta = old.Meta
		if err := s.vessels.Update(tx, &v); err != nil {
			return err
		}
		detail := fmt.Sprintf("%s, clean hold %s h, dirty hold %s h, minimum flow %s m³/h", v.Label(), num(v.CleanHoldHours), num(v.DirtyHoldHours), num(v.MinFlow))
		if !v.Active {
			detail += ", out of use"
		}
		return s.log.Add(tx, actor, "changed", "vessel", v.ID, detail)
	})
	return v.ID, err
}

// Vessels lists vessels by code.
func (s *Service) Vessels(activeOnly bool) ([]Vessel, error) {
	var out []Vessel
	err := s.db.View(func(tx *store.Tx) error {
		out = s.vessels.List(tx, func(v Vessel) bool { return v.Active || !activeOnly })
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// Vessel returns one vessel.
func (s *Service) Vessel(id int64) (Vessel, error) {
	var v Vessel
	err := s.db.View(func(tx *store.Tx) (err error) { v, err = s.vessels.Get(tx, id); return })
	return v, err
}

// VesselByCode finds a vessel for the API.
func (s *Service) VesselByCode(code string) (Vessel, error) {
	var v Vessel
	err := s.db.View(func(tx *store.Tx) error {
		x, ok := s.vessels.First(tx, func(x Vessel) bool { return same(x.Code, code) })
		if !ok {
			return store.ErrNotFound
		}
		v = x
		return nil
	})
	return v, err
}

// SaveFamily adds or changes a product family.
func (s *Service) SaveFamily(actor string, f Family) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.families.First(tx, func(x Family) bool { return x.ID != f.ID && same(x.Name, f.Name) }); dup {
			return fault.Invalid("name", "Family %s already exists.", f.Name)
		}
		if f.ID == 0 {
			if err := s.families.Insert(tx, &f); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "family", f.ID, f.Name)
		}
		old, err := s.families.Get(tx, f.ID)
		if err != nil {
			return err
		}
		f.Meta = old.Meta
		if err := s.families.Update(tx, &f); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "family", f.ID, f.Name)
	})
}

// Families lists the product families by name.
func (s *Service) Families() ([]Family, error) {
	var out []Family
	err := s.db.View(func(tx *store.Tx) error { out = s.families.List(tx, nil); return nil })
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

// Family returns one family.
func (s *Service) Family(id int64) (Family, error) {
	var v Family
	err := s.db.View(func(tx *store.Tx) (err error) { v, err = s.families.Get(tx, id); return })
	return v, err
}

// SaveProduct adds or changes a product.
func (s *Service) SaveProduct(actor string, p Product) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.products.First(tx, func(x Product) bool { return x.ID != p.ID && same(x.Code, p.Code) }); dup {
			return fault.Invalid("code", "Product %s already exists.", p.Code)
		}
		fam, err := s.families.Get(tx, p.FamilyID)
		if err != nil {
			return fault.Invalid("family_id", "Choose a product family.")
		}
		if p.ID == 0 {
			p.Active = true
			if err := s.products.Insert(tx, &p); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "product", p.ID, p.Label()+", family "+fam.Name)
		}
		old, err := s.products.Get(tx, p.ID)
		if err != nil {
			return err
		}
		p.Meta = old.Meta
		if err := s.products.Update(tx, &p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "product", p.ID, p.Label()+", family "+fam.Name)
	})
	return p.ID, err
}

// ProductRow is a product with its family.
type ProductRow struct {
	Product
	Family string
}

// Products lists products by code.
func (s *Service) Products(search string, activeOnly bool) ([]ProductRow, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	var out []ProductRow
	err := s.db.View(func(tx *store.Tx) error {
		names := map[int64]string{}
		for _, f := range s.families.List(tx, nil) {
			names[f.ID] = f.Name
		}
		for _, p := range s.products.List(tx, nil) {
			row := ProductRow{p, names[p.FamilyID]}
			if (p.Active || !activeOnly) && strings.Contains(strings.ToLower(p.Label()+" "+row.Family), search) {
				out = append(out, row)
			}
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// Product returns one product.
func (s *Service) Product(id int64) (Product, error) {
	var v Product
	err := s.db.View(func(tx *store.Tx) (err error) { v, err = s.products.Get(tx, id); return })
	return v, err
}

// ProductByCode finds a product for the API.
func (s *Service) ProductByCode(code string) (Product, error) {
	var v Product
	err := s.db.View(func(tx *store.Tx) error {
		x, ok := s.products.First(tx, func(x Product) bool { return same(x.Code, code) })
		if !ok {
			return fault.Invalid("product", "Product %s does not exist.", code)
		}
		v = x
		return nil
	})
	return v, err
}

// Pair names a family change.
type Pair struct{ From, To int64 }

// Matrix returns the rules that differ from the defaults.
func (s *Service) Matrix() (map[Pair]int, error) {
	out := map[Pair]int{}
	err := s.db.View(func(tx *store.Tx) error {
		for _, r := range s.rules.List(tx, nil) {
			out[Pair{r.FromID, r.ToID}] = r.Level
		}
		return nil
	})
	return out, err
}

// SaveMatrix replaces all family rules. Pairs that are missing use the
// defaults.
func (s *Service) SaveMatrix(actor string, want map[Pair]int) error {
	return s.db.Update(func(tx *store.Tx) error {
		name := map[int64]string{}
		for _, f := range s.families.List(tx, nil) {
			name[f.ID] = f.Name
		}
		have := map[Pair]Rule{}
		for _, r := range s.rules.List(tx, nil) {
			have[Pair{r.FromID, r.ToID}] = r
		}
		var changes []string
		note := func(p Pair, text string) {
			changes = append(changes, name[p.From]+" to "+name[p.To]+": "+text)
		}
		for p, r := range have {
			level, keep := want[p]
			switch {
			case !keep:
				if err := s.rules.Delete(tx, r.ID); err != nil {
					return err
				}
				note(p, "default")
			case level != r.Level:
				r.Level = level
				if err := s.rules.Update(tx, &r); err != nil {
					return err
				}
				note(p, LevelName(level))
			}
		}
		for p, level := range want {
			if _, known := have[p]; known {
				continue
			}
			if !validLevel(level) || name[p.From] == "" || name[p.To] == "" {
				return fault.Invalid("", "The table is out of date. Reload the page and try again.")
			}
			if err := s.rules.Insert(tx, &Rule{FromID: p.From, ToID: p.To, Level: level}); err != nil {
				return err
			}
			note(p, LevelName(level))
		}
		if len(changes) == 0 {
			return nil
		}
		sort.Strings(changes)
		return s.log.Add(tx, actor, "changed", "changeover rules", 0, strings.Join(changes, "; "))
	})
}

// SaveProgram adds a draft when p.ID is zero and changes the head of a draft
// otherwise.
func (s *Service) SaveProgram(actor string, p Program) (int64, error) {
	if p.Level < LevelRinse || p.Level > LevelFull {
		return 0, fault.Invalid("level", "Choose the level this program reaches.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if p.ID == 0 {
			if _, dup := s.programs.First(tx, func(x Program) bool { return same(x.Code, p.Code) }); dup {
				return fault.Invalid("code", "Program %s already exists. Open it and make a new version.", p.Code)
			}
			p.Version, p.Status, p.Author = 1, ProgramDraft, actor
			if err := s.programs.Insert(tx, &p); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "program", p.ID, p.Label())
		}
		old, err := s.draft(tx, p.ID)
		if err != nil {
			return err
		}
		if old.Version > 1 && !same(old.Code, p.Code) {
			return fault.Invalid("code", "The code stays the same for all versions.")
		}
		if _, dup := s.programs.First(tx, func(x Program) bool { return x.ID != p.ID && same(x.Code, p.Code) && !same(old.Code, x.Code) }); dup {
			return fault.Invalid("code", "Program %s already exists.", p.Code)
		}
		old.Code, old.Name, old.Level, old.Kind, old.Author = p.Code, p.Name, p.Level, p.Kind, actor
		if err := s.programs.Update(tx, &old); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "program", p.ID, old.Label()+", level "+LevelName(old.Level))
	})
	return p.ID, err
}

func (s *Service) draft(tx *store.Tx, id int64) (Program, error) {
	p, err := s.programs.Get(tx, id)
	if err != nil {
		return p, err
	}
	if p.Status != ProgramDraft {
		return p, fault.Invalid("", "Only a draft can be changed. Make a new version first.")
	}
	return p, nil
}

func (s *Service) editDraft(actor string, id int64, detail string, change func(p *Program) error) error {
	return s.db.Update(func(tx *store.Tx) error {
		p, err := s.draft(tx, id)
		if err != nil {
			return err
		}
		p.Steps = append([]StepSpec(nil), p.Steps...)
		p.Checks = append([]CheckSpec(nil), p.Checks...)
		if err := change(&p); err != nil {
			return err
		}
		for i := range p.Steps {
			p.Steps[i].Seq = i + 1
		}
		for i := range p.Checks {
			p.Checks[i].Seq = i + 1
		}
		p.Author = actor
		if err := s.programs.Update(tx, &p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "program", id, p.Label()+": "+detail)
	})
}

// AddStep appends a step to a draft.
func (s *Service) AddStep(actor string, id int64, st StepSpec) error {
	if st.TempMax > 0 && st.TempMax < st.TempMin {
		return fault.Invalid("temp_max", "The highest temperature is below the lowest.")
	}
	if st.CondMax > 0 && st.CondMax < st.CondMin {
		return fault.Invalid("cond_max", "The highest conductivity is below the lowest.")
	}
	if st.Kind == StepCaustic || st.Kind == StepAcid {
		if st.CondMin == 0 {
			return fault.Invalid("cond_min", "A detergent step needs a lowest conductivity, because it proves the concentration.")
		}
	}
	return s.editDraft(actor, id, "step added, "+st.Name+": "+st.Limits(), func(p *Program) error {
		if len(p.Steps) >= 20 {
			return fault.Invalid("", "A program can have 20 steps.")
		}
		p.Steps = append(p.Steps, st)
		return nil
	})
}

// RemoveStep deletes a step of a draft.
func (s *Service) RemoveStep(actor string, id int64, seq int) error {
	return s.editDraft(actor, id, fmt.Sprintf("step %d removed", seq), func(p *Program) error {
		if seq < 1 || seq > len(p.Steps) {
			return store.ErrNotFound
		}
		p.Steps = append(p.Steps[:seq-1], p.Steps[seq:]...)
		return nil
	})
}

// RaiseStep moves a step one place towards the start.
func (s *Service) RaiseStep(actor string, id int64, seq int) error {
	return s.editDraft(actor, id, fmt.Sprintf("step %d moved up", seq), func(p *Program) error {
		if seq < 2 || seq > len(p.Steps) {
			return fault.Invalid("", "This step cannot move up.")
		}
		p.Steps[seq-1], p.Steps[seq-2] = p.Steps[seq-2], p.Steps[seq-1]
		return nil
	})
}

// AddCheck appends a verification to a draft.
func (s *Service) AddCheck(actor string, id int64, c CheckSpec) error {
	if !c.Numeric {
		c.Max, c.Unit = 0, ""
	}
	return s.editDraft(actor, id, "check added, "+c.Name+": "+c.Demand(), func(p *Program) error {
		if len(p.Checks) >= 20 {
			return fault.Invalid("", "A program can have 20 checks.")
		}
		p.Checks = append(p.Checks, c)
		return nil
	})
}

// RemoveCheck deletes a check of a draft.
func (s *Service) RemoveCheck(actor string, id int64, seq int) error {
	return s.editDraft(actor, id, fmt.Sprintf("check %d removed", seq), func(p *Program) error {
		if seq < 1 || seq > len(p.Checks) {
			return store.ErrNotFound
		}
		p.Checks = append(p.Checks[:seq-1], p.Checks[seq:]...)
		return nil
	})
}

// ApproveProgram makes a draft usable and retires the version before it.
func (s *Service) ApproveProgram(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		p, err := s.draft(tx, id)
		if err != nil {
			return err
		}
		if same(p.Author, actor) {
			return fault.Invalid("", "You changed this program last. Another reviewer must approve it.")
		}
		var detergent, sanitise bool
		for _, st := range p.Steps {
			detergent = detergent || st.Kind == StepCaustic || st.Kind == StepAcid
			sanitise = sanitise || st.Kind == StepSanitise
		}
		early := 0
		for _, c := range p.Checks {
			if !c.Late {
				early++
			}
		}
		switch {
		case len(p.Steps) == 0:
			return fault.Invalid("", "The program has no steps.")
		case p.Level >= LevelWash && !detergent:
			return fault.Invalid("", "Level %s needs a caustic or acid step.", LevelName(p.Level))
		case p.Level == LevelFull && !sanitise:
			return fault.Invalid("", "Level Full needs a sanitising step.")
		case p.Level >= LevelWash && early == 0:
			return fault.Invalid("", "Add at least one check that is done before the release.")
		}
		for _, old := range s.programs.List(tx, func(x Program) bool { return x.ID != p.ID && same(x.Code, p.Code) && x.Status == ProgramApproved }) {
			old.Status = ProgramRetired
			if err := s.programs.Update(tx, &old); err != nil {
				return err
			}
			if err := s.log.Add(tx, actor, "retired", "program", old.ID, old.Label()+", replaced by version "+fmt.Sprint(p.Version)); err != nil {
				return err
			}
		}
		p.Status, p.ApprovedBy, p.ApprovedAt = ProgramApproved, actor, now()
		if err := s.programs.Update(tx, &p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "approved", "program", p.ID, p.Label())
	})
}

// ReviseProgram copies a program into a new draft version.
func (s *Service) ReviseProgram(actor string, id int64) (int64, error) {
	var n Program
	err := s.db.Update(func(tx *store.Tx) error {
		p, err := s.programs.Get(tx, id)
		if err != nil {
			return err
		}
		last := 0
		for _, x := range s.programs.List(tx, func(x Program) bool { return same(x.Code, p.Code) }) {
			if x.Status == ProgramDraft {
				return fault.Invalid("", "Version %d is still a draft. Finish that one first.", x.Version)
			}
			last = max(last, x.Version)
		}
		n = p
		n.Version, n.Status, n.Author, n.ApprovedBy, n.ApprovedAt = last+1, ProgramDraft, actor, "", time.Time{}
		n.Steps = append([]StepSpec(nil), p.Steps...)
		n.Checks = append([]CheckSpec(nil), p.Checks...)
		if err := s.programs.Insert(tx, &n); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "created", "program", n.ID, n.Label()+" from version "+fmt.Sprint(p.Version))
	})
	return n.ID, err
}

// RetireProgram takes a program out of use.
func (s *Service) RetireProgram(actor string, id int64) error {
	return s.db.Update(func(tx *store.Tx) error {
		p, err := s.programs.Get(tx, id)
		if err != nil {
			return err
		}
		if p.Status == ProgramRetired {
			return fault.Invalid("", "The program is already retired.")
		}
		p.Status = ProgramRetired
		if err := s.programs.Update(tx, &p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "retired", "program", p.ID, p.Label())
	})
}

// Programs lists programs by code, newest version first. status "" means all.
func (s *Service) Programs(status string) ([]Program, error) {
	var out []Program
	err := s.db.View(func(tx *store.Tx) error {
		out = s.programs.List(tx, func(p Program) bool { return status == "" || p.Status == status })
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Version > out[j].Version
	})
	return out, err
}

// ProgramView is a program with its history.
type ProgramView struct {
	Program
	Used    int
	History []audit.Entry
}

// ProgramDetail returns one program.
func (s *Service) ProgramDetail(id int64) (ProgramView, error) {
	var v ProgramView
	err := s.db.View(func(tx *store.Tx) error {
		p, err := s.programs.Get(tx, id)
		if err != nil {
			return err
		}
		v = ProgramView{p, s.cleanings.Count(tx, func(c Cleaning) bool { return c.ProgramID == id }), s.log.For(tx, "program", id)}
		return nil
	})
	return v, err
}

// ProgramByCode returns the approved version for the API.
func (s *Service) ProgramByCode(code string) (Program, error) {
	var v Program
	err := s.db.View(func(tx *store.Tx) error {
		x, ok := s.programs.First(tx, func(x Program) bool { return same(x.Code, code) && x.Status == ProgramApproved })
		if !ok {
			return fault.Invalid("program", "There is no approved program %s.", code)
		}
		v = x
		return nil
	})
	return v, err
}
