package handlers

import (
	"net/http"
	"time"

	"zenvosoft.com/cleaning-in-place-log/internal/domain"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/auth"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/fault"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/web"
)

func (h *handler) registerAPI(app *web.App) {
	app.API("GET /api/v1/vessels", auth.Viewer, h.apiVessels)
	app.API("GET /api/v1/vessels/{code}/clearance", auth.Viewer, h.apiClearance)
	app.API("POST /api/v1/batches", auth.Operator, h.apiBatchStart)
	app.API("POST /api/v1/batches/{id}/end", auth.Operator, h.apiBatchEnd)
	app.API("POST /api/v1/cleanings", auth.Operator, h.apiCleaningStart)
	app.API("GET /api/v1/cleanings/{id}", auth.Viewer, h.apiCleaning)
	app.API("POST /api/v1/cleanings/{id}/samples", auth.Operator, h.apiSamples)
	app.API("POST /api/v1/cleanings/{id}/finish", auth.Operator, h.apiFinish)
}

type apiVessel struct {
	Vessel   string     `json:"vessel"`
	Name     string     `json:"name"`
	State    string     `json:"state"`
	Since    *time.Time `json:"since,omitempty"`
	Until    *time.Time `json:"until,omitempty"`
	Batch    string     `json:"batch,omitempty"`
	Product  string     `json:"product,omitempty"`
	Cleaning int64      `json:"cleaning,omitempty"`
}

func when(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (h *handler) apiVessels(c *web.Ctx) error {
	b, err := h.svc.Board()
	if err != nil {
		return err
	}
	out := make([]apiVessel, 0, len(b.Cards))
	for _, v := range b.Cards {
		out = append(out, apiVessel{v.Vessel.Code, v.Vessel.Name, v.State.Kind, when(v.State.Since), when(v.State.Until), v.State.Batch.Number, v.Product.Code, v.State.Cleaning.ID})
	}
	return c.JSON(http.StatusOK, map[string]any{"vessels": out})
}

// apiClearance answers whether a product may go into a vessel now.
func (h *handler) apiClearance(c *web.Ctx) error {
	v, err := h.svc.VesselByCode(c.R.PathValue("code"))
	if err != nil {
		return err
	}
	if c.Query("product") == "" {
		return fault.Invalid("product", "Give the product code: ?product=CODE.")
	}
	p, err := h.svc.ProductByCode(c.Query("product"))
	if err != nil {
		return err
	}
	g, err := h.svc.Check(v.ID, p.ID)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{
		"vessel": v.Code, "product": p.Code, "clear": g.OK, "level_needed": domain.LevelName(g.Need), "cleaning": g.Evidence.ID,
		"previous_batch": g.Previous.Number, "previous_product": g.From.Code, "reasons": append([]string{}, g.Reasons...),
	})
}

func (h *handler) apiBatchStart(c *web.Ctx) error {
	var in struct {
		Number  string    `json:"number"`
		Vessel  string    `json:"vessel"`
		Product string    `json:"product"`
		Started time.Time `json:"started_at"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	if n := len([]rune(in.Number)); n == 0 || n > 40 {
		return fault.Invalid("number", "The batch number needs 1 to 40 characters.")
	}
	v, err := h.svc.VesselByCode(in.Vessel)
	if err != nil {
		return err
	}
	p, err := h.svc.ProductByCode(in.Product)
	if err != nil {
		return err
	}
	id, err := h.svc.StartBatch(actor(c), domain.NewBatch{Number: in.Number, VesselID: v.ID, ProductID: p.ID, At: in.Started})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, map[string]any{"id": id, "number": in.Number, "vessel": v.Code})
}

func (h *handler) apiBatchEnd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if _, err := h.svc.EndBatch(c.Actor(), id, time.Time{}); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"id": id, "ended": true})
}

func (h *handler) apiCleaningStart(c *web.Ctx) error {
	var in struct {
		Vessel  string    `json:"vessel"`
		Program string    `json:"program"`
		Started time.Time `json:"started_at"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	v, err := h.svc.VesselByCode(in.Vessel)
	if err != nil {
		return err
	}
	p, err := h.svc.ProgramByCode(in.Program)
	if err != nil {
		return err
	}
	id, err := h.svc.StartCleaning(c.Actor(), v.ID, p.ID, in.Started)
	if err != nil {
		return err
	}
	return h.cleaningJSON(c, http.StatusCreated, id)
}

type apiStep struct {
	Step      int      `json:"step"`
	Name      string   `json:"name"`
	Needed    float64  `json:"minutes_needed"`
	Minutes   float64  `json:"minutes"`
	Effective float64  `json:"minutes_inside_limits"`
	Recorded  bool     `json:"recorded"`
	Problems  []string `json:"problems"`
}

func (h *handler) cleaningJSON(c *web.Ctx, status int, id int64) error {
	v, err := h.svc.CleaningDetail(id)
	if err != nil {
		return err
	}
	steps := []apiStep{}
	for _, s := range v.Steps {
		steps = append(steps, apiStep{s.Spec.Seq, s.Spec.Name, s.Spec.Minutes, s.Result.Minutes, s.Result.Effective, s.Done, append([]string{}, s.Problems...)})
	}
	return c.JSON(status, map[string]any{
		"id": v.ID, "vessel": v.Vessel.Code, "program": v.Program, "level": domain.LevelName(v.Level), "state": v.State,
		"started_at": v.StartedAt, "ended_at": when(v.EndedAt), "values": v.Samples, "volume_m3": v.Volume,
		"steps": steps, "findings": append([]string{}, v.Findings...), "late_results_open": append([]string{}, v.Open...),
	})
}

func (h *handler) apiCleaning(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	return h.cleaningJSON(c, http.StatusOK, id)
}

// apiSamples takes one or more recorder values. Sending the same second
// again replaces the value, so a controller can repeat a block safely.
func (h *handler) apiSamples(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	var in struct {
		Values []struct {
			At   time.Time `json:"at"`
			Step int       `json:"step"`
			Temp *float64  `json:"temperature"`
			Cond *float64  `json:"conductivity"`
			Flow *float64  `json:"flow"`
		} `json:"values"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	samples := make([]domain.Sample, 0, len(in.Values))
	for _, x := range in.Values {
		for _, v := range []*float64{x.Temp, x.Cond, x.Flow} {
			if v != nil && (*v > 1e6 || *v < -1e6) {
				return fault.Invalid("values", "A value is out of range.")
			}
		}
		samples = append(samples, domain.Sample{T: x.At.Unix(), Step: x.Step, Temp: x.Temp, Cond: x.Cond, Flow: x.Flow})
	}
	if _, err := h.svc.AddSamples(c.Actor(), id, samples, false); err != nil {
		return err
	}
	return h.cleaningJSON(c, http.StatusOK, id)
}

func (h *handler) apiFinish(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := h.svc.FinishCleaning(c.Actor(), id, time.Time{}); err != nil {
		return err
	}
	return h.cleaningJSON(c, http.StatusOK, id)
}
