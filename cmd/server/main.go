package main

import (
	"content-alchemist/config"
	"content-alchemist/server"
	"content-alchemist/server/middlewares"
	"content-alchemist/server/routers"
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/signal"
	"syscall"

	"github.com/go-chi/chi"
	"github.com/go-chi/chi/middleware"
)

func main() {
	r := chi.NewRouter()

	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(middlewares.CORSMiddleware)

	healthHandler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"status":"ok","version":%q}`, config.APP_VERSION)
	}
	r.Get("/healthz", healthHandler)
	r.Get("/think-root/api/healthz", healthHandler)

	r.Group(func(r chi.Router) {
		r.Use(middlewares.RateLimit)
		r.Use(middlewares.CheckToken)

		r.Post("/think-root/api/manual-generate/", routers.ManualGenerate)
		r.Post("/think-root/api/auto-generate/", routers.AutoGenerate)
		r.Post("/think-root/api/test-llm/", routers.TestLLM)
		r.Post("/think-root/api/get-repository/", routers.GetRepository)
		r.Post("/think-root/api/archive-repository/", routers.ArchiveRepository)
		r.Post("/think-root/api/archive-old-repositories/", routers.ArchiveOldRepositories)
		r.Post("/think-root/api/backfill-metadata/", routers.BackfillMetadata)
		r.Post("/think-root/api/get-archived-repositories/", routers.GetArchivedRepositories)
		r.Patch("/think-root/api/promote-repository/", routers.PromoteRepository)
		r.Patch("/think-root/api/update-posted/", routers.UpdatePostedStatus)
		r.Patch("/think-root/api/update-repository-text/", routers.UpdateRepositoryText)
		r.Delete("/think-root/api/delete-repository/", routers.DeleteRepository)
	})

	// Docker sends SIGTERM to stop the container
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	ln, err := net.Listen("tcp", ":"+config.SERVER_PORT)
	if err != nil {
		log.Fatalf("Server failed to start: %v", err)
	}
	log.Printf("Server listen on port %s (app version: %s)\n\n",
		config.SERVER_PORT, config.APP_VERSION)

	if err := server.Serve(ctx, ln, r, server.ShutdownTimeout); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
