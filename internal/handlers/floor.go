package handlers

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"zenvosoft.com/cleaning-in-place-log/internal/domain"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/store"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/web"
)

var cleaningStates = []web.Option{
	{Value: domain.CleaningRunning, Label: "Running"}, {Value: domain.CleaningReview, Label: "Waiting for review"},
	{Value: domain.CleaningReleased, Label: "Released"}, {Value: "deviation", Label: "Released with deviation"},
	{Value: "late", Label: "Late result open"}, {Value: domain.CleaningFailed, Label: "Failed"},
	{Value: domain.CleaningAborted, Label: "Aborted"}, {Value: domain.CleaningWithdrawn, Label: "Withdrawn"},
}

func (h *handler) cleaningFilter(c *web.Ctx) (domain.CleaningFilter, *web.Form) {
	from, to, f := period(c, 0)
	f.Values.Set("vessel", c.Query("vessel"))
	f.Values.Set("state", c.Query("state"))
	return domain.CleaningFilter{VesselID: f.ID("vessel", "Vessel", false), State: f.Choice("state", "State", cleaningStates, false), From: from, To: to}, f
}

func exportLink(base string, f *web.Form) string {
	q := url.Values{}
	for k := range f.Values {
		if v := f.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	return base + "?" + q.Encode()
}

func (h *handler) cleaningList(c *web.Ctx) error {
	flt, f := h.cleaningFilter(c)
	vessels, err := h.vesselOptions()
	if err != nil {
		return err
	}
	d := struct {
		F       *web.Form
		Rows    []domain.CleaningRow
		Pager   web.Pager
		Vessels []web.Option
		States  []web.Option
		Export  string
	}{F: f, Vessels: vessels, States: cleaningStates, Export: exportLink("/cleanings.csv", f)}
	if !f.OK() {
		return c.RenderInvalid("cleanings", "Cleanings", d)
	}
	rows, err := h.svc.Cleanings(flt)
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 30)
	return c.Render("cleanings", "Cleanings", d)
}

func (h *handler) cleaningCSV(c *web.Ctx) error {
	flt, f := h.cleaningFilter(c)
	if !f.OK() {
		return formFault(f)
	}
	list, err := h.svc.Cleanings(flt)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, x := range list {
		minutes := ""
		if !x.EndedAt.IsZero() {
			minutes = fmt.Sprintf("%.1f", x.Duration().Minutes())
		}
		rows = append(rows, []string{web.IDString(x.ID), x.Vessel.Code, x.Program, domain.LevelName(x.Level), x.State, web.FormatDateTime(x.StartedAt), web.FormatDateTime(x.EndedAt),
			minutes, web.FormatFloat(x.Dirty), x.Operator, x.DecidedBy, web.FormatDateTime(x.DecidedAt), strings.Join(x.Findings, " "), x.Deviation, x.Reason, strings.Join(x.Open, ", ")})
	}
	return c.CSV("cleanings.csv", []string{"Cleaning", "Vessel", "Program", "Level", "State", "Start", "End", "Minutes", "Hours dirty before", "Operator",
		"Decided by", "Decided at", "Findings", "Deviation", "Reason", "Late results open"}, rows)
}

type cleaningForm struct {
	F        *web.Form
	Vessels  []web.Option
	Programs []web.Option
}

func (h *handler) cleaningForm(f *web.Form, vesselID int64) (cleaningForm, error) {
	d := cleaningForm{F: f}
	var err error
	if d.Vessels, err = h.vesselOptions(); err != nil {
		return d, err
	}
	ps, err := h.svc.Programs(domain.ProgramApproved)
	if err != nil {
		return d, err
	}
	var v domain.Vessel
	if vesselID > 0 {
		if v, err = h.svc.Vessel(vesselID); err != nil {
			return d, err
		}
	}
	for _, p := range ps {
		if v.ID == 0 || p.Fits(v) {
			d.Programs = append(d.Programs, option(web.IDString(p.ID), fmt.Sprintf("%s (%s, %s min)", p.Label(), domain.LevelName(p.Level), web.FormatFloat(p.Minutes()))))
		}
	}
	return d, nil
}

func (h *handler) cleaningNew(c *web.Ctx) error {
	id := queryID(c, "vessel")
	d, err := h.cleaningForm(web.NewForm(map[string]string{"vessel_id": web.IDString(id)}), id)
	if err != nil {
		return err
	}
	return c.Render("cleaning_form", "Start cleaning", d)
}

func (h *handler) cleaningStart(c *web.Ctx) error {
	d, err := h.cleaningForm(c.Form(), 0)
	if err != nil {
		return err
	}
	f := d.F
	vessel := f.ID("vessel_id", "Vessel", true)
	program := f.ID("program_id", "Program", true)
	at := f.DateTime("started_at", "Start", false)
	if f.OK() {
		id, err := h.svc.StartCleaning(c.Actor(), vessel, program, at)
		if err == nil {
			return c.Redirect(path("/cleanings/%d", id), "ok", "Cleaning started.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("cleaning_form", "Start cleaning", d)
}

func (h *handler) cleaningShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.CleaningDetail(id)
	if err != nil {
		return err
	}
	return c.Render("cleaning", path("Cleaning %d", id), v)
}

type stepEntry struct {
	F    *web.Form
	View domain.CleaningView
	Step domain.StepView
}

// Traced reports whether the values came from a recorder.
func (d stepEntry) Traced() bool { return d.Step.Done && d.Step.Result.Source == domain.SourceTrace }

// AskEnd reports whether the conductivity at the end is needed.
func (d stepEntry) AskEnd() bool { return d.Step.Spec.IsRinse() && d.Step.Spec.CondMax > 0 }

// AskCondHigh reports whether the highest conductivity is needed.
func (d stepEntry) AskCondHigh() bool { return !d.Step.Spec.IsRinse() && d.Step.Spec.CondMax > 0 }

// AskLot reports whether a chemical is used.
func (d stepEntry) AskLot() bool {
	k := d.Step.Spec.Kind
	return k == domain.StepCaustic || k == domain.StepAcid || k == domain.StepSanitise
}

func (h *handler) stepEntry(c *web.Ctx) (stepEntry, error) {
	var d stepEntry
	id, err := c.PathID()
	if err != nil {
		return d, err
	}
	n, err := line(c)
	if err != nil {
		return d, err
	}
	if d.View, err = h.svc.CleaningDetail(id); err != nil {
		return d, err
	}
	if n > len(d.View.Steps) {
		return d, store.ErrNotFound
	}
	d.Step = d.View.Steps[n-1]
	return d, nil
}

func shown(v *float64) string {
	if v == nil {
		return ""
	}
	return web.FormatFloat(*v)
}

func (h *handler) stepForm(c *web.Ctx) error {
	d, err := h.stepEntry(c)
	if err != nil {
		return err
	}
	r := d.Step.Result
	d.F = web.NewForm(map[string]string{"temp_low": shown(r.TempLow), "temp_high": shown(r.TempHigh), "cond_low": shown(r.CondLow), "cond_high": shown(r.CondHigh),
		"cond_end": shown(r.CondEnd), "flow_low": shown(r.FlowLow), "chem_lot": r.ChemLot, "note": r.Note})
	if d.Step.Done {
		d.F.Values.Set("minutes", web.FormatFloat(r.Minutes))
	}
	return c.Render("step_entry", path("Step %d", d.Step.Spec.Seq), d)
}

func (h *handler) stepRecord(c *web.Ctx) error {
	d, err := h.stepEntry(c)
	if err != nil {
		return err
	}
	d.F = c.Form()
	f := d.F
	r := domain.StepResult{Seq: d.Step.Spec.Seq, ChemLot: f.Text("chem_lot", "Chemical lot", 60, false), Note: f.Text("note", "Note", 500, false)}
	if !d.Traced() {
		r.Minutes = f.Float("minutes", "Minutes", 0, 1440, true)
		r.TempLow = optional(f, "temp_low", "Lowest temperature", 0, 200)
		r.TempHigh = optional(f, "temp_high", "Highest temperature", 0, 200)
		r.CondLow = optional(f, "cond_low", "Lowest conductivity", 0, 2000)
		r.CondHigh = optional(f, "cond_high", "Highest conductivity", 0, 2000)
		r.CondEnd = optional(f, "cond_end", "Conductivity at the end", 0, 2000)
		r.FlowLow = optional(f, "flow_low", "Lowest flow", 0, 10000)
	}
	if f.OK() {
		err := h.svc.RecordStep(c.Actor(), d.View.ID, r)
		if err == nil {
			return c.Redirect(path("/cleanings/%d", d.View.ID), "ok", path("Step %d saved.", r.Seq))
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("step_entry", path("Step %d", d.Step.Spec.Seq), d)
}

type checkEntry struct {
	F     *web.Form
	View  domain.CleaningView
	Check domain.CheckView
}

var passOptions = []web.Option{{Value: "pass", Label: "Passed"}, {Value: "fail", Label: "Failed"}}

// Outcomes are the choices of a check without a number.
func (checkEntry) Outcomes() []web.Option { return passOptions }

func (h *handler) checkEntry(c *web.Ctx) (checkEntry, error) {
	var d checkEntry
	id, err := c.PathID()
	if err != nil {
		return d, err
	}
	n, err := line(c)
	if err != nil {
		return d, err
	}
	if d.View, err = h.svc.CleaningDetail(id); err != nil {
		return d, err
	}
	if n > len(d.View.Checks) {
		return d, store.ErrNotFound
	}
	d.Check = d.View.Checks[n-1]
	return d, nil
}

func (h *handler) checkForm(c *web.Ctx) error {
	d, err := h.checkEntry(c)
	if err != nil {
		return err
	}
	d.F = web.NewForm(nil)
	return c.Render("check_entry", d.Check.Spec.Name, d)
}

func (h *handler) checkRecord(c *web.Ctx) error {
	d, err := h.checkEntry(c)
	if err != nil {
		return err
	}
	d.F = c.Form()
	r := domain.CheckResult{Seq: d.Check.Spec.Seq, Note: d.F.Text("note", "Note", 500, false)}
	if d.Check.Spec.Numeric {
		r.Value = d.F.Float("value", "Value", 0, 1e9, true)
	} else {
		r.Pass = d.F.Choice("outcome", "Result", passOptions, true) == "pass"
	}
	if d.F.OK() {
		withdrawn, err := h.svc.RecordCheck(c.Actor(), d.View.ID, r)
		if err == nil {
			if withdrawn {
				return c.Redirect(path("/cleanings/%d", d.View.ID), "ok", "Result saved. It failed, so the release was withdrawn. Look at the batches listed below.")
			}
			return c.Redirect(path("/cleanings/%d", d.View.ID), "ok", "Result saved.")
		}
		if !d.F.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("check_entry", d.Check.Spec.Name, d)
}

func (h *handler) traceImport(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	text := c.Form().Get("text")
	if text == "" {
		raw, err := c.Upload("file")
		if err != nil {
			return err
		}
		text = string(raw)
	}
	samples, err := domain.ParseTrace(text)
	if err != nil {
		return err
	}
	n, err := h.svc.AddSamples(c.Actor(), id, samples, true)
	if err != nil {
		return err
	}
	return c.Redirect(path("/cleanings/%d", id), "ok", path("%d values imported. The steps were calculated from them.", n))
}

func (h *handler) cleaningFinish(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	at := f.DateTime("ended_at", "End", false)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.FinishCleaning(c.Actor(), id, at); err != nil {
		return err
	}
	return c.Redirect(path("/cleanings/%d", id), "ok", "Cleaning finished. Record the checks, then a reviewer decides.")
}

// withReason runs a button that needs a written reason.
func (h *handler) withReason(c *web.Ctx, back string, do func(id int64, reason string) error, done string) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	reason := f.Text("reason", "Reason", 500, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := do(id, reason); err != nil {
		return err
	}
	return c.Redirect(back+"/"+strconv.FormatInt(id, 10), "ok", done)
}

func (h *handler) cleaningAbort(c *web.Ctx) error {
	return h.withReason(c, "/cleanings", func(id int64, r string) error { return h.svc.AbortCleaning(c.Actor(), id, r) }, "Cleaning aborted. The vessel is still dirty.")
}

func (h *handler) cleaningFail(c *web.Ctx) error {
	return h.withReason(c, "/cleanings", func(id int64, r string) error { return h.svc.FailCleaning(actor(c), id, r) }, "Cleaning failed. The vessel must be cleaned again.")
}

func (h *handler) cleaningWithdraw(c *web.Ctx) error {
	return h.withReason(c, "/cleanings", func(id int64, r string) error { return h.svc.WithdrawCleaning(c.Actor(), id, r) }, "Release withdrawn. Look at the batches listed below.")
}

func (h *handler) cleaningRelease(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	deviation := f.Text("deviation", "Reason", 500, false)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.ReleaseCleaning(actor(c), id, deviation); err != nil {
		return err
	}
	return c.Redirect(path("/cleanings/%d", id), "ok", "Vessel released as clean.")
}

var verdicts = []web.Option{
	{Value: domain.Proven, Label: "Cleaning proven"}, {Value: domain.Allowed, Label: "No cleaning needed"},
	{Value: domain.Exception, Label: "Started by exception"}, {Value: domain.Lost, Label: "Proof withdrawn"},
}

func (h *handler) batchFilter(c *web.Ctx) (domain.ProofFilter, *web.Form) {
	from, to, f := period(c, 0)
	for _, k := range []string{"vessel", "verdict", "q"} {
		f.Values.Set(k, c.Query(k))
	}
	return domain.ProofFilter{VesselID: f.ID("vessel", "Vessel", false), Verdict: f.Choice("verdict", "Proof", verdicts, false),
		Search: f.Text("q", "Search", 80, false), From: from, To: to}, f
}

func (h *handler) batchList(c *web.Ctx) error {
	flt, f := h.batchFilter(c)
	vessels, err := h.vesselOptions()
	if err != nil {
		return err
	}
	d := struct {
		F        *web.Form
		Rows     []domain.ProofRow
		Pager    web.Pager
		Vessels  []web.Option
		Verdicts []web.Option
		Export   string
	}{F: f, Vessels: vessels, Verdicts: verdicts, Export: exportLink("/batches.csv", f)}
	if !f.OK() {
		return c.RenderInvalid("batches", "Batches and proof", d)
	}
	rows, err := h.svc.Proof(flt)
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, rows, 30)
	return c.Render("batches", "Batches and proof", d)
}

func (h *handler) batchCSV(c *web.Ctx) error {
	flt, f := h.batchFilter(c)
	if !f.OK() {
		return formFault(f)
	}
	list, err := h.svc.Proof(flt)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(list))
	for _, r := range list {
		verdict := r.Verdict
		if r.Batch.Void {
			verdict = "void"
		}
		cleaning, program, dirty, clean := "", "", "", ""
		if r.Evidence.ID != 0 {
			cleaning, program = web.IDString(r.Evidence.ID), r.Evidence.Program
			dirty, clean = fmt.Sprintf("%.2f", r.DirtyHours()), fmt.Sprintf("%.2f", r.CleanHours())
		}
		reason := r.Batch.Exception
		if r.Batch.Void {
			reason = r.Batch.VoidReason
		}
		rows = append(rows, []string{r.Vessel.Code, r.Batch.Number, r.Product.Code, web.FormatDateTime(r.Batch.StartedAt), web.FormatDateTime(r.Batch.EndedAt), r.Previous.Number, r.From.Code,
			domain.LevelName(r.Batch.Need), verdict, cleaning, program, dirty, clean, reason, r.Batch.ExceptionBy, r.Batch.Missing})
	}
	return c.CSV("batch-cleaning-proof.csv", []string{"Vessel", "Batch", "Product", "Start", "End", "Batch before", "Product before", "Level needed", "Proof",
		"Cleaning", "Program", "Hours dirty", "Hours clean before start", "Reason", "Exception by", "Missing at start"}, rows)
}

type batchForm struct {
	F        *web.Form
	Vessels  []web.Option
	Products []web.Option
}

func (h *handler) batchForm(f *web.Form) (batchForm, error) {
	d := batchForm{F: f}
	var err error
	if d.Vessels, err = h.vesselOptions(); err != nil {
		return d, err
	}
	d.Products, err = h.productOptions()
	return d, err
}

func (h *handler) batchNew(c *web.Ctx) error {
	d, err := h.batchForm(web.NewForm(map[string]string{"vessel_id": c.Query("vessel"), "product_id": c.Query("product")}))
	if err != nil {
		return err
	}
	return c.Render("batch_form", "Start batch", d)
}

func (h *handler) batchStart(c *web.Ctx) error {
	d, err := h.batchForm(c.Form())
	if err != nil {
		return err
	}
	f := d.F
	n := domain.NewBatch{
		Number:    f.Text("number", "Batch number", 40, true),
		VesselID:  f.ID("vessel_id", "Vessel", true),
		ProductID: f.ID("product_id", "Product", true),
		At:        f.DateTime("started_at", "Start", false),
		Exception: f.Text("exception", "Reason for the exception", 500, false),
	}
	if f.OK() {
		_, err := h.svc.StartBatch(actor(c), n)
		if err == nil {
			return c.Redirect(path("/vessels/%d", n.VesselID), "ok", "Batch started.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("batch_form", "Start batch", d)
}

func (h *handler) batchEnd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	at := f.DateTime("ended_at", "End", false)
	if !f.OK() {
		return formFault(f)
	}
	vessel, err := h.svc.EndBatch(c.Actor(), id, at)
	if err != nil {
		return err
	}
	return c.Redirect(path("/vessels/%d", vessel), "ok", "Batch finished. The vessel is dirty now.")
}

func (h *handler) batchVoid(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	reason := f.Text("reason", "Reason", 300, true)
	if !f.OK() {
		return formFault(f)
	}
	vessel, err := h.svc.VoidBatch(c.Actor(), id, reason)
	if err != nil {
		return err
	}
	return c.Redirect(path("/vessels/%d", vessel), "ok", "Batch made void. It stays in the list.")
}
