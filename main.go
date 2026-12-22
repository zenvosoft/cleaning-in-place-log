// Command cleaning-in-place-log records CIP runs and proves that a vessel
// was clean before the next batch went in.
package main

import (
	"log"

	"zenvosoft.com/cleaning-in-place-log/internal/domain"
	"zenvosoft.com/cleaning-in-place-log/internal/handlers"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/auth"
	"zenvosoft.com/cleaning-in-place-log/internal/platform/web"
	"zenvosoft.com/cleaning-in-place-log/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:    "Cleaning in Place Log",
		Tagline: "Prove that vessels were cleaned between batches",
		Accent:  "#0e6f8c",
		Port:    8058,
		RoleNames: map[string]string{
			auth.Viewer:     "Viewer",
			auth.Operator:   "Operator",
			auth.Supervisor: "Quality reviewer",
		},
		Nav: []web.NavItem{
			{Label: "Vessel board", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Cleanings", Path: "/cleanings", Role: auth.Viewer},
			{Label: "Batches and proof", Path: "/batches", Role: auth.Viewer},
			{Label: "Vessels", Path: "/vessels", Role: auth.Viewer},
			{Label: "Programs", Path: "/programs", Role: auth.Viewer},
			{Label: "Products", Path: "/products", Role: auth.Viewer},
			{Label: "Changeover rules", Path: "/rules", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
