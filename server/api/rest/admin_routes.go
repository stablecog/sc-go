package rest

import (
	"github.com/go-chi/chi/v5"
	"github.com/stablecog/sc-go/server/middleware"
)

// MountAdminRoutes registers the /v1/admin routes. The admin MCP server
// dispatches its tool calls to these routes, so every tool's path must be
// registered here.
func (c *RestAPI) MountAdminRoutes(r chi.Router, mw *middleware.Middleware) {
	r.Route("/whoami", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelGalleryAdmin))
		r.Use(middleware.Logger)
		r.Get("/", c.HandleAdminWhoami)
	})
	r.Route("/gallery", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelGalleryAdmin))
		r.Use(middleware.Logger)
		r.Put("/", c.HandleReviewGallerySubmission)
	})
	r.Route("/outputs", func(r chi.Router) {
		// TODO - this is auth level gallery admin, but delete route manually enforces super admin
		r.Use(mw.AuthMiddleware(middleware.AuthLevelGalleryAdmin))
		r.Use(middleware.Logger)
		r.Delete("/", c.HandleDeleteGenerationOutput)
		r.Get("/", c.HandleQueryGenerationsForAdmin)
		r.Get("/detail", c.HandleGetGenerationOutputForAdmin)
	})
	r.Route("/users", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/", c.HandleQueryUsers)
		r.Get("/detail", c.HandleGetUserDetailForAdmin)
		r.Get("/operations", c.HandleQueryUserOperationsForAdmin)
		r.Post("/ban", c.HandleBanUser)
	})
	r.Route("/credit", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/types", c.HandleQueryCreditTypes)
		r.Post("/add", c.HandleAddCreditsToUser)
	})
	r.Route("/domains", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/disposable", c.HandleGetDisposableDomains)
		r.Post("/ban", c.HandleBanDomains)
	})
	r.Route("/clip", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin, middleware.AuthLevelAPIToken))
		r.Use(middleware.Logger)
		r.Post("/text", c.HandleEmbedText)
	})
	r.Route("/system", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/status", c.HandleSystemStatus)
		r.Get("/health", c.HandleSystemHealthForAdmin)
		r.Post("/change-backend", c.HandleSystemChangeBackend)
	})
	r.Route("/stats", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/", c.HandleGetStatsForAdmin)
	})
	r.Route("/models", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/", c.HandleQueryGenerationModelsForAdmin)
		r.Put("/", c.HandleUpdateGenerationModelForAdmin)
		r.Post("/", c.HandleCreateGenerationModelForAdmin)
		r.Delete("/", c.HandleDeleteGenerationModelForAdmin)
	})
	r.Route("/generate", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Post("/", c.HandleCreateGenerationForAdmin)
	})
	r.Route("/schedulers", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/", c.HandleQuerySchedulersForAdmin)
		r.Post("/", c.HandleCreateSchedulerForAdmin)
		r.Delete("/", c.HandleDeleteSchedulerForAdmin)
	})
	r.Route("/upscale-models", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/", c.HandleQueryUpscaleModelsForAdmin)
		r.Post("/", c.HandleCreateUpscaleModelForAdmin)
		r.Put("/", c.HandleUpdateUpscaleModelForAdmin)
		r.Delete("/", c.HandleDeleteUpscaleModelForAdmin)
	})
	r.Route("/logs", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/", c.HandleQueryLogsForAdmin)
		r.Get("/labels", c.HandleQueryLogLabelsForAdmin)
	})
	r.Route("/mcp", func(r chi.Router) {
		r.Use(mw.AuthMiddleware(middleware.AuthLevelSuperAdmin))
		r.Use(middleware.Logger)
		r.Get("/audit", c.HandleQueryMcpAuditLogForAdmin)
	})
}
