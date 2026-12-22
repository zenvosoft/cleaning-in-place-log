package handlers

import (
	"strconv"

	"zenvosoft.com/cleaning-in-place-log/internal/domain"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/web"
)

var vesselKinds = []web.Option{
	{Value: domain.KindTank, Label: "Tank or reactor"}, {Value: domain.KindLine, Label: "Pipe line"},
	{Value: domain.KindFiller, Label: "Filler"}, {Value: domain.KindOther, Label: "Other"},
}

var programKinds = append([]web.Option{{Value: domain.KindAny, Label: "Every vessel"}}, vesselKinds...)

var stepKinds = []web.Option{
	{Value: domain.StepPreRinse, Label: "Pre-rinse"}, {Value: domain.StepCaustic, Label: "Caustic wash"},
	{Value: domain.StepAcid, Label: "Acid wash"}, {Value: domain.StepRinse, Label: "Rinse"},
	{Value: domain.StepSanitise, Label: "Sanitising"}, {Value: domain.StepDrain, Label: "Drain or blow out"},
}

func (h *handler) vesselList(c *web.Ctx) error {
	vs, err := h.svc.Vessels(false)
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, vs, 50)
	return c.Render("vessels", "Vessels", struct {
		Vessels []domain.Vessel
		Pager   web.Pager
	}{items, pager})
}

type vesselForm struct {
	F     *web.Form
	New   bool
	Back  string
	Kinds []web.Option
}

func (h *handler) vesselNew(c *web.Ctx) error {
	return c.Render("vessel_form", "Add vessel", vesselForm{F: web.NewForm(map[string]string{"kind": domain.KindTank}), New: true, Back: "/vessels", Kinds: vesselKinds})
}

func (h *handler) vesselEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Vessel(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"code": v.Code, "name": v.Name, "kind": v.Kind, "area": v.Area, "skid": v.Skid,
		"pipe_mm": blankZero(v.PipeMM), "min_flow": blankZero(v.MinFlow), "clean_hold_hours": blankZero(v.CleanHoldHours),
		"dirty_hold_hours": blankZero(v.DirtyHoldHours), "active": web.Checked(v.Active)})
	return c.Render("vessel_form", "Edit vessel", vesselForm{F: f, Back: path("/vessels/%d", id), Kinds: vesselKinds})
}

// vesselSave serves both the add and the edit form.
func (h *handler) vesselSave(c *web.Ctx) error {
	d := vesselForm{F: c.Form(), New: c.R.PathValue("id") == "", Back: "/vessels", Kinds: vesselKinds}
	title := "Add vessel"
	var v domain.Vessel
	if !d.New {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		v.ID, title, d.Back = id, "Edit vessel", path("/vessels/%d", id)
	}
	f := d.F
	v.Code = f.Text("code", "Code", 20, true)
	v.Name = f.Text("name", "Name", 80, true)
	v.Kind = f.Choice("kind", "Kind", vesselKinds, true)
	v.Area = f.Text("area", "Area", 60, false)
	v.Skid = f.Text("skid", "CIP unit", 40, false)
	v.PipeMM = f.Float("pipe_mm", "Pipe diameter", 1, 1000, false)
	v.MinFlow = f.Float("min_flow", "Minimum flow", 0.01, 10000, false)
	v.CleanHoldHours = f.Float("clean_hold_hours", "Clean hold time", 0.1, 8760, false)
	v.DirtyHoldHours = f.Float("dirty_hold_hours", "Dirty hold time", 0.1, 8760, false)
	v.Active = f.Bool("active")
	if f.OK() {
		id, err := h.svc.SaveVessel(c.Actor(), v)
		if err == nil {
			return c.Redirect(path("/vessels/%d", id), "ok", "Vessel saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("vessel_form", title, d)
}

func (h *handler) vesselShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.VesselDetail(id)
	if err != nil {
		return err
	}
	products, err := h.productOptions()
	if err != nil {
		return err
	}
	d := struct {
		domain.VesselView
		F       *web.Form
		Options []web.Option
		Items   []domain.Event
		Pager   web.Pager
		Asked   bool
		Gate    domain.Gate
		Product domain.Product
	}{VesselView: v, F: web.NewForm(map[string]string{"product": c.Query("product")}), Options: products}
	d.Items, d.Pager = web.Paginate(c, v.Events, 30)
	if pid := queryID(c, "product"); pid > 0 {
		if d.Product, err = h.svc.Product(pid); err != nil {
			return err
		}
		if d.Gate, err = h.svc.Check(id, pid); err != nil {
			return err
		}
		d.Asked = true
	}
	return c.Render("vessel", v.Card.Vessel.Code, d)
}

func (h *handler) vesselOpen(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	at := f.DateTime("at", "Time", false)
	reason := f.Text("reason", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.OpenVessel(c.Actor(), id, at, reason); err != nil {
		return err
	}
	return c.Redirect(path("/vessels/%d", id), "ok", "Recorded. Earlier cleanings no longer count for this vessel.")
}

func (h *handler) productList(c *web.Ctx) error {
	q := c.Query("q")
	ps, err := h.svc.Products(q, false)
	if err != nil {
		return err
	}
	fs, err := h.svc.Families()
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, ps, 50)
	return c.Render("products", "Products", struct {
		Q        string
		Products []domain.ProductRow
		Families []domain.Family
		Pager    web.Pager
	}{q, items, fs, pager})
}

type productForm struct {
	F        *web.Form
	New      bool
	Families []web.Option
}

func (h *handler) productForm(f *web.Form, isNew bool) (productForm, error) {
	fs, err := h.svc.Families()
	d := productForm{F: f, New: isNew}
	for _, x := range fs {
		d.Families = append(d.Families, option(web.IDString(x.ID), x.Name))
	}
	return d, err
}

func (h *handler) productNew(c *web.Ctx) error {
	d, err := h.productForm(web.NewForm(nil), true)
	if err != nil {
		return err
	}
	return c.Render("product_form", "Add product", d)
}

func (h *handler) productEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	p, err := h.svc.Product(id)
	if err != nil {
		return err
	}
	d, err := h.productForm(web.NewForm(map[string]string{"code": p.Code, "name": p.Name, "family_id": web.IDString(p.FamilyID), "active": web.Checked(p.Active)}), false)
	if err != nil {
		return err
	}
	return c.Render("product_form", "Edit product", d)
}

func (h *handler) productSave(c *web.Ctx) error {
	d, err := h.productForm(c.Form(), c.R.PathValue("id") == "")
	if err != nil {
		return err
	}
	title := "Add product"
	var p domain.Product
	if !d.New {
		if p.ID, err = c.PathID(); err != nil {
			return err
		}
		title = "Edit product"
	}
	f := d.F
	p.Code = f.Text("code", "Code", 30, true)
	p.Name = f.Text("name", "Name", 80, true)
	p.FamilyID = f.ID("family_id", "Family", true)
	p.Active = f.Bool("active")
	if f.OK() {
		_, err := h.svc.SaveProduct(c.Actor(), p)
		if err == nil {
			return c.Redirect("/products", "ok", "Product saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("product_form", title, d)
}

type familyForm struct {
	F   *web.Form
	New bool
}

func (h *handler) familyNew(c *web.Ctx) error {
	return c.Render("family_form", "Add product family", familyForm{web.NewForm(nil), true})
}

func (h *handler) familyEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	x, err := h.svc.Family(id)
	if err != nil {
		return err
	}
	return c.Render("family_form", "Edit product family", familyForm{web.NewForm(map[string]string{"name": x.Name, "note": x.Note}), false})
}

func (h *handler) familySave(c *web.Ctx) error {
	d := familyForm{F: c.Form(), New: c.R.PathValue("id") == ""}
	title := "Add product family"
	var x domain.Family
	if !d.New {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		x.ID, title = id, "Edit product family"
	}
	x.Name = d.F.Text("name", "Name", 40, true)
	x.Note = d.F.Text("note", "Note", 300, false)
	if d.F.OK() {
		err := h.svc.SaveFamily(c.Actor(), x)
		if err == nil {
			return c.Redirect("/products", "ok", "Product family saved.")
		}
		if !d.F.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("family_form", title, d)
}

type ruleCell struct {
	Name    string // form field
	Value   string // "" = default
	Default string
	Text    string // level that applies
	Own     bool
	Label   string
}

type ruleRow struct {
	Family domain.Family
	Cells  []ruleCell
}

func cellName(from, to int64) string {
	return "r_" + web.IDString(from) + "_" + web.IDString(to)
}

func (h *handler) rules(c *web.Ctx) error {
	fs, err := h.svc.Families()
	if err != nil {
		return err
	}
	set, err := h.svc.Settings()
	if err != nil {
		return err
	}
	m, err := h.svc.Matrix()
	if err != nil {
		return err
	}
	var rows []ruleRow
	for _, from := range fs {
		row := ruleRow{Family: from}
		for _, to := range fs {
			def := set.OtherFamily
			if from.ID == to.ID {
				def = set.SameFamily
			}
			cell := ruleCell{Name: cellName(from.ID, to.ID), Default: domain.LevelName(def), Text: domain.LevelName(def), Label: "From " + from.Name + " to " + to.Name}
			if l, ok := m[domain.Pair{From: from.ID, To: to.ID}]; ok {
				cell.Value, cell.Text, cell.Own = strconv.Itoa(l), domain.LevelName(l), true
			}
			row.Cells = append(row.Cells, cell)
		}
		rows = append(rows, row)
	}
	return c.Render("rules", "Changeover rules", struct {
		Families []domain.Family
		Rows     []ruleRow
		Levels   []web.Option
		Set      domain.Settings
	}{fs, rows, levelOptions(0), set})
}

func (h *handler) rulesSave(c *web.Ctx) error {
	fs, err := h.svc.Families()
	if err != nil {
		return err
	}
	f := c.Form()
	want := map[domain.Pair]int{}
	for _, from := range fs {
		for _, to := range fs {
			name := cellName(from.ID, to.ID)
			if f.Get(name) != "" {
				want[domain.Pair{From: from.ID, To: to.ID}] = level(f, name, from.Name+" to "+to.Name, 0)
			}
		}
	}
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.SaveMatrix(c.Actor(), want); err != nil {
		return err
	}
	return c.Redirect("/rules", "ok", "Changeover rules saved. Batches that already started keep their proof.")
}

type settingsForm struct {
	F      *web.Form
	Levels []web.Option
	Wash   []web.Option
}

func (h *handler) settings(c *web.Ctx) error {
	s, err := h.svc.Settings()
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"same_product": strconv.Itoa(s.SameProduct), "same_family": strconv.Itoa(s.SameFamily), "other_family": strconv.Itoa(s.OtherFamily),
		"after_opening": strconv.Itoa(s.AfterOpening), "campaign_batches": strconv.Itoa(s.CampaignBatches), "campaign_level": strconv.Itoa(s.CampaignLevel),
		"max_gap_seconds": strconv.Itoa(s.MaxGapSeconds), "second_person": web.Checked(s.SecondPerson)})
	return c.Render("settings", "Site rules", settingsForm{f, levelOptions(0), levelOptions(1)})
}

func (h *handler) settingsSave(c *web.Ctx) error {
	f := c.Form()
	s := domain.Settings{
		SameProduct:     level(f, "same_product", "Same product", 0),
		SameFamily:      level(f, "same_family", "Same family", 0),
		OtherFamily:     level(f, "other_family", "Other family", 1),
		AfterOpening:    level(f, "after_opening", "After opening", 1),
		CampaignBatches: int(f.Int("campaign_batches", "Campaign limit", 0, 1000, true)),
		CampaignLevel:   level(f, "campaign_level", "Cleaning after a campaign", 1),
		MaxGapSeconds:   int(f.Int("max_gap_seconds", "Longest gap", 1, 3600, true)),
		SecondPerson:    f.Bool("second_person"),
	}
	if f.OK() {
		err := h.svc.SaveSettings(c.Actor(), s)
		if err == nil {
			return c.Redirect("/rules", "ok", "Site rules saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("settings", "Site rules", settingsForm{f, levelOptions(0), levelOptions(1)})
}

func (h *handler) programList(c *web.Ctx) error {
	status := c.Query("status")
	ps, err := h.svc.Programs(status)
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, ps, 30)
	return c.Render("programs", "Programs", struct {
		Status   string
		Programs []domain.Program
		Pager    web.Pager
	}{status, items, pager})
}

type programForm struct {
	F      *web.Form
	New    bool
	Back   string
	Levels []web.Option
	Kinds  []web.Option
}

func (h *handler) programNew(c *web.Ctx) error {
	return c.Render("program_form", "Add program", programForm{web.NewForm(map[string]string{"kind": domain.KindAny}), true, "/programs", levelOptions(1), programKinds})
}

func (h *handler) programEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	p, err := h.svc.ProgramDetail(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"code": p.Code, "name": p.Name, "level": strconv.Itoa(p.Level), "kind": p.Kind})
	return c.Render("program_form", "Edit program", programForm{f, false, path("/programs/%d", id), levelOptions(1), programKinds})
}

func (h *handler) programSave(c *web.Ctx) error {
	d := programForm{c.Form(), c.R.PathValue("id") == "", "/programs", levelOptions(1), programKinds}
	title := "Add program"
	var p domain.Program
	if !d.New {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		p.ID, title, d.Back = id, "Edit program", path("/programs/%d", id)
	}
	p.Code = d.F.Text("code", "Code", 20, true)
	p.Name = d.F.Text("name", "Name", 80, true)
	p.Level = level(d.F, "level", "Level", 1)
	p.Kind = d.F.Choice("kind", "Written for", programKinds, true)
	if d.F.OK() {
		id, err := h.svc.SaveProgram(c.Actor(), p)
		if err == nil {
			return c.Redirect(path("/programs/%d", id), "ok", "Program saved.")
		}
		if !d.F.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("program_form", title, d)
}

func (h *handler) programShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	p, err := h.svc.ProgramDetail(id)
	if err != nil {
		return err
	}
	return c.Render("program", p.Label(), p)
}

type lineForm struct {
	F       *web.Form
	Program domain.ProgramView
	Kinds   []web.Option
}

func (h *handler) lineForm(c *web.Ctx, f *web.Form) (lineForm, error) {
	id, err := c.PathID()
	if err != nil {
		return lineForm{}, err
	}
	p, err := h.svc.ProgramDetail(id)
	return lineForm{f, p, stepKinds}, err
}

func (h *handler) stepNew(c *web.Ctx) error {
	d, err := h.lineForm(c, web.NewForm(nil))
	if err != nil {
		return err
	}
	return c.Render("step_form", "Add step", d)
}

func (h *handler) stepAdd(c *web.Ctx) error {
	d, err := h.lineForm(c, c.Form())
	if err != nil {
		return err
	}
	f := d.F
	st := domain.StepSpec{
		Kind:    f.Choice("kind", "Kind", stepKinds, true),
		Name:    f.Text("name", "Name", 60, false),
		Minutes: f.Float("minutes", "Contact time", 0.1, 1440, true),
		TempMin: f.Float("temp_min", "Lowest temperature", 1, 150, false),
		TempMax: f.Float("temp_max", "Highest temperature", 1, 150, false),
		CondMin: f.Float("cond_min", "Lowest conductivity", 0.001, 1000, false),
		CondMax: f.Float("cond_max", "Highest conductivity", 0.001, 1000, false),
		FlowMin: f.Float("flow_min", "Lowest flow", 0.01, 10000, false),
	}
	if st.Name == "" {
		for _, k := range stepKinds {
			if k.Value == st.Kind {
				st.Name = k.Label
			}
		}
	}
	if f.OK() {
		err := h.svc.AddStep(c.Actor(), d.Program.ID, st)
		if err == nil {
			return c.Redirect(path("/programs/%d", d.Program.ID), "ok", "Step added.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("step_form", "Add step", d)
}

func (h *handler) checkNew(c *web.Ctx) error {
	d, err := h.lineForm(c, web.NewForm(nil))
	if err != nil {
		return err
	}
	return c.Render("check_spec", "Add check", d)
}

func (h *handler) checkAdd(c *web.Ctx) error {
	d, err := h.lineForm(c, c.Form())
	if err != nil {
		return err
	}
	f := d.F
	k := domain.CheckSpec{
		Name:    f.Text("name", "Name", 60, true),
		Point:   f.Text("point", "Where", 120, false),
		Unit:    f.Text("unit", "Unit", 20, false),
		Max:     f.Float("max", "Highest accepted value", 0, 1e9, false),
		Numeric: f.Get("max") != "",
		Late:    f.Bool("late"),
	}
	if f.OK() {
		err := h.svc.AddCheck(c.Actor(), d.Program.ID, k)
		if err == nil {
			return c.Redirect(path("/programs/%d", d.Program.ID), "ok", "Check added.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("check_spec", "Add check", d)
}

// onLine runs a button that belongs to one step or check of a program.
func (h *handler) onLine(c *web.Ctx, do func(actor string, id int64, seq int) error, done string) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	n, err := line(c)
	if err != nil {
		return err
	}
	if err := do(c.Actor(), id, n); err != nil {
		return err
	}
	return c.Redirect(path("/programs/%d", id), "ok", done)
}

func (h *handler) stepUp(c *web.Ctx) error { return h.onLine(c, h.svc.RaiseStep, "Step moved.") }
func (h *handler) stepRemove(c *web.Ctx) error {
	return h.onLine(c, h.svc.RemoveStep, "Step removed.")
}
func (h *handler) checkRemove(c *web.Ctx) error {
	return h.onLine(c, h.svc.RemoveCheck, "Check removed.")
}

func (h *handler) programApprove(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := h.svc.ApproveProgram(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect(path("/programs/%d", id), "ok", "Program approved. It can be used now.")
}

func (h *handler) programRevise(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	next, err := h.svc.ReviseProgram(c.Actor(), id)
	if err != nil {
		return err
	}
	return c.Redirect(path("/programs/%d", next), "ok", "New draft version created. The approved version stays in use until this one is approved.")
}

func (h *handler) programRetire(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := h.svc.RetireProgram(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect(path("/programs/%d", id), "ok", "Program retired.")
}
