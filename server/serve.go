package server

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"
)

// ShutdownTimeout lets a generation that is already running finish. It must stay
// below stop_grace_period in docker-compose.app.yml, or Docker kills the process first.
const ShutdownTimeout = 120 * time.Second

// Serve handles requests until ctx is cancelled, then waits for the running ones
func Serve(ctx context.Context, ln net.Listener, handler http.Handler, timeout time.Duration) error {
	srv := &http.Server{Handler: handler}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}

	log.Println("Shutting down, waiting for the running requests")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("a running request was interrupted by the shutdown: %w", err)
	}
	log.Println("Server stopped")
	return nil
}
