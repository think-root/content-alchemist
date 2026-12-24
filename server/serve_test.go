package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

// startSlow serves one request that lasts until release is closed, and stops the
// server while that request is running
func startSlow(t *testing.T, timeout time.Duration) (release chan struct{}, body chan string, served chan error, addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr = ln.Addr().String()
	release, body, served = make(chan struct{}), make(chan string, 1), make(chan error, 1)
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() {
		served <- Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-release
			io.WriteString(w, "finished")
		}), timeout)
	}()
	go func() {
		resp, err := http.Get("http://" + addr)
		if err != nil {
			body <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		body <- string(b)
	}()

	<-started
	cancel()
	return release, body, served, addr
}

func TestShutdownWaitsForRunningRequest(t *testing.T) {
	release, body, served, addr := startSlow(t, 5*time.Second)

	select {
	case err := <-served:
		t.Fatalf("server stopped before the request finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if conn, err := net.Dial("tcp", addr); err == nil {
		conn.Close()
		t.Error("server still accepts new requests while stopping")
	}

	close(release)
	if got := <-body; got != "finished" {
		t.Errorf("running request got %q, want it to finish", got)
	}
	if err := <-served; err != nil {
		t.Errorf("clean shutdown returned %v", err)
	}
}

func TestShutdownReportsInterruptedRequest(t *testing.T) {
	release, _, served, _ := startSlow(t, 50*time.Millisecond)
	defer close(release)

	if err := <-served; err == nil {
		t.Error("want an error when a request does not finish in time")
	}
}
