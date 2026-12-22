// Package handlers connects HTTP routes to the cleaning log.
package handlers

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/cleaning-in-place-log/internal/domain"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/auth"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/fault"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/store"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/web"
)

type handler struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	h := &handler{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, h.dashboard)

	app.Page("GET /vessels", auth.Viewer, h.vesselList)
	app.Page("GET /vessels/new", auth.Supervisor, h.vesselNew)
	app.Page("POST /vessels/new", auth.Supervisor, h.vesselSave)
	app.Page("GET /vessels/{id}", auth.Viewer, h.vesselShow)
	app.Page("GET /vessels/{id}/edit", auth.Supervisor, h.vesselEdit)
	app.Page("POST /vessels/{id}/edit", auth.Supervisor, h.vesselSave)
	app.Page("POST /vessels/{id}/open", auth.Operator, h.vesselOpen)

	app.Page("GET /products", auth.Viewer, h.productList)
	app.Page("GET /products/new", auth.Supervisor, h.productNew)
	app.Page("POST /products/new", auth.Supervisor, h.productSave)
	app.Page("GET /products/{id}/edit", auth.Supervisor, h.productEdit)
	app.Page("POST /products/{id}/edit", auth.Supervisor, h.productSave)
	app.Page("GET /families/new", auth.Supervisor, h.familyNew)
	app.Page("POST /families/new", auth.Supervisor, h.familySave)
	app.Page("GET /families/{id}/edit", auth.Supervisor, h.familyEdit)
	app.Page("POST /families/{id}/edit", auth.Supervisor, h.familySave)
	app.Page("GET /rules", auth.Viewer, h.rules)
	app.Page("POST /rules", auth.Supervisor, h.rulesSave)
	app.Page("GET /settings", auth.Supervisor, h.settings)
	app.Page("POST /settings", auth.Supervisor, h.settingsSave)

	app.Page("GET /programs", auth.Viewer, h.programList)
	app.Page("GET /programs/new", auth.Supervisor, h.programNew)
	app.Page("POST /programs/new", auth.Supervisor, h.programSave)
	app.Page("GET /programs/{id}", auth.Viewer, h.programShow)
	app.Page("GET /programs/{id}/edit", auth.Supervisor, h.programEdit)
	app.Page("POST /programs/{id}/edit", auth.Supervisor, h.programSave)
	app.Page("GET /programs/{id}/steps", auth.Supervisor, h.stepNew)
	app.Page("POST /programs/{id}/steps", auth.Supervisor, h.stepAdd)
	app.Page("POST /programs/{id}/steps/{line}/up", auth.Supervisor, h.stepUp)
	app.Page("POST /programs/{id}/steps/{line}/remove", auth.Supervisor, h.stepRemove)
	app.Page("GET /programs/{id}/checks", auth.Supervisor, h.checkNew)
	app.Page("POST /programs/{id}/checks", auth.Supervisor, h.checkAdd)
	app.Page("POST /programs/{id}/checks/{line}/remove", auth.Supervisor, h.checkRemove)
	app.Page("POST /programs/{id}/approve", auth.Supervisor, h.programApprove)
	app.Page("POST /programs/{id}/revise", auth.Supervisor, h.programRevise)
	app.Page("POST /programs/{id}/retire", auth.Supervisor, h.programRetire)

	app.Page("GET /cleanings", auth.Viewer, h.cleaningList)
	app.Page("GET /cleanings.csv", auth.Viewer, h.cleaningCSV)
	app.Page("GET /cleanings/new", auth.Operator, h.cleaningNew)
	app.Page("POST /cleanings/new", auth.Operator, h.cleaningStart)
	app.Page("GET /cleanings/{id}", auth.Viewer, h.cleaningShow)
	app.Page("GET /cleanings/{id}/steps/{line}", auth.Operator, h.stepForm)
	app.Page("POST /cleanings/{id}/steps/{line}", auth.Operator, h.stepRecord)
	app.Page("GET /cleanings/{id}/checks/{line}", auth.Operator, h.checkForm)
	app.Page("POST /cleanings/{id}/checks/{line}", auth.Operator, h.checkRecord)
	app.Page("POST /cleanings/{id}/trace", auth.Operator, h.traceImport)
	app.Page("POST /cleanings/{id}/finish", auth.Operator, h.cleaningFinish)
	app.Page("POST /cleanings/{id}/abort", auth.Operator, h.cleaningAbort)
	app.Page("POST /cleanings/{id}/release", auth.Supervisor, h.cleaningRelease)
	app.Page("POST /cleanings/{id}/fail", auth.Supervisor, h.cleaningFail)
	app.Page("POST /cleanings/{id}/withdraw", auth.Supervisor, h.cleaningWithdraw)

	app.Page("GET /batches", auth.Viewer, h.batchList)
	app.Page("GET /batches.csv", auth.Viewer, h.batchCSV)
	app.Page("GET /batches/new", auth.Operator, h.batchNew)
	app.Page("POST /batches/new", auth.Operator, h.batchStart)
	app.Page("POST /batches/{id}/end", auth.Operator, h.batchEnd)
	app.Page("POST /batches/{id}/void", auth.Supervisor, h.batchVoid)

	app.Page("GET /reports", auth.Viewer, h.reports)

	h.registerAPI(app)
}

func actor(c *web.Ctx) domain.Actor {
	return domain.Actor{Name: c.Actor(), Reviewer: c.User.Can(auth.Supervisor)}
}

// formFault turns the errors of a small form into one message, for buttons
// that have no page of their own to redisplay.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

// line reads the {line} path value: the number of a step or check.
func line(c *web.Ctx) (int, error) {
	n, err := strconv.Atoi(c.R.PathValue("line"))
	if err != nil || n < 1 {
		return 0, store.ErrNotFound
	}
	return n, nil
}

func option(value, label string) web.Option { return web.Option{Value: value, Label: label} }

func levelOptions(from int) []web.Option {
	var out []web.Option
	for l := from; l <= domain.LevelFull; l++ {
		out = append(out, option(strconv.Itoa(l), domain.LevelName(l)))
	}
	return out
}

func level(f *web.Form, name, label string, from int) int {
	n, _ := strconv.Atoi(f.Choice(name, label, levelOptions(from), true))
	return n
}

// optional reads a number that may be left empty; nil means not recorded.
func optional(f *web.Form, name, label string, lo, hi float64) *float64 {
	if f.Get(name) == "" {
		return nil
	}
	v := f.Float(name, label, lo, hi, false)
	return &v
}

// blankZero shows an unused limit as an empty field.
func blankZero(v float64) string {
	if v == 0 {
		return ""
	}
	return web.FormatFloat(v)
}

func (h *handler) vesselOptions() ([]web.Option, error) {
	vs, err := h.svc.Vessels(true)
	var out []web.Option
	for _, v := range vs {
		out = append(out, option(web.IDString(v.ID), v.Label()))
	}
	return out, err
}

func (h *handler) productOptions() ([]web.Option, error) {
	ps, err := h.svc.Products("", true)
	var out []web.Option
	for _, p := range ps {
		out = append(out, option(web.IDString(p.ID), p.Label()))
	}
	return out, err
}

func queryID(c *web.Ctx, name string) int64 {
	id, _ := strconv.ParseInt(c.Query(name), 10, 64)
	return id
}

func (h *handler) dashboard(c *web.Ctx) error {
	b, err := h.svc.Board()
	if err != nil {
		return err
	}
	return c.Render("dashboard", "Vessel board", b)
}

// period reads from and to dates. days is the default length; zero means
// that an empty date does not limit the list. The end date is included.
func period(c *web.Ctx, days int) (from, to time.Time, f *web.Form) {
	f = web.NewForm(map[string]string{"from": c.Query("from"), "to": c.Query("to")})
	if days > 0 {
		if f.Get("from") == "" {
			f.Values.Set("from", web.FormatDate(time.Now().AddDate(0, 0, 1-days)))
		}
		if f.Get("to") == "" {
			f.Values.Set("to", web.FormatDate(time.Now()))
		}
	}
	from = f.Date("from", "From", false)
	to = f.Date("to", "To", false)
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
	}
	if !to.IsZero() {
		to = to.AddDate(0, 0, 1)
	}
	return from, to, f
}

type reportData struct {
	F        *web.Form
	Report   domain.Report
	Findings []web.Point
	Proof    string // link to the list behind the figures
}

func (h *handler) reports(c *web.Ctx) error {
	from, to, f := period(c, 30)
	d := reportData{F: f}
	if !f.OK() {
		return c.RenderInvalid("reports", "Reports", d)
	}
	r, err := h.svc.Report(from, to)
	if err != nil {
		return err
	}
	d.Report = r
	for i, x := range r.Findings {
		if i == 12 {
			break
		}
		d.Findings = append(d.Findings, web.Point{Label: x.Label, Value: float64(x.N)})
	}
	d.Proof = "/batches?" + url.Values{"from": {f.Get("from")}, "to": {f.Get("to")}}.Encode()
	return c.Render("reports", "Reports", d)
}

func path(format string, args ...any) string { return fmt.Sprintf(format, args...) }
