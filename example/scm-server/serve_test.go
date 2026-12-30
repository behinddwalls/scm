package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// startAPI runs serveAPI. stop asks it to stop, and stopped gets its result.
func startAPI(t *testing.T, api http.Handler, ready func(context.Context) error) (url string, stop func(), stopped <-chan error) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serveAPI(ctx, l, api, ready, slog.New(slog.DiscardHandler)) }()
	return "http://" + l.Addr().String(), cancel, done
}

// TestHealth checks that readiness depends on the stores and health does not.
func TestHealth(t *testing.T) {
	var broken atomic.Bool
	url, stop, stopped := startAPI(t, http.NotFoundHandler(), func(context.Context) error {
		if broken.Load() {
			return errors.New("down")
		}
		return nil
	})
	get := func(path string, want int) {
		t.Helper()
		resp, err := http.Get(url + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s returned %d, want %d", path, resp.StatusCode, want)
		}
	}
	get("/readyz", http.StatusOK)
	broken.Store(true)
	get("/readyz", http.StatusServiceUnavailable)
	get("/healthz", http.StatusOK)
	stop()
	if err := <-stopped; err != nil {
		t.Errorf("serveAPI returned %v", err)
	}
}

// TestStops checks that stopping lets a request in progress finish.
func TestStops(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	url, stop, stopped := startAPI(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(entered)
		<-release
		io.WriteString(w, "done")
	}), func(context.Context) error { return nil })
	answered := make(chan error, 1)
	go func() {
		resp, err := http.Get(url + "/call")
		if err == nil {
			var body []byte
			body, err = io.ReadAll(resp.Body)
			resp.Body.Close()
			if string(body) != "done" {
				err = errors.Join(err, errors.New("the answer was cut off"))
			}
		}
		answered <- err
	}()
	<-entered
	stop()
	select {
	case err := <-stopped:
		t.Fatalf("serveAPI returned %v with a request in progress", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-answered; err != nil {
		t.Errorf("the request in progress failed: %v", err)
	}
	if err := <-stopped; err != nil {
		t.Errorf("serveAPI returned %v", err)
	}
}
