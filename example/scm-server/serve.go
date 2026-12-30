package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

const (
	// shutdownTime is how long requests in progress get to finish. Container
	// runtimes kill a process 10 seconds after asking it to stop.
	shutdownTime = 8 * time.Second
	// readyTime is how long the stores get to answer a health check.
	readyTime = 3 * time.Second
)

// serveAPI serves the API and the health checks on a listener until ctx ends. It
// then takes no more requests and gives those in progress a few seconds to finish.
// ready tells whether the stores answer.
func serveAPI(ctx context.Context, l net.Listener, api http.Handler, ready func(context.Context) error, logger *slog.Logger) error {
	var stopping atomic.Bool
	mux := http.NewServeMux()
	mux.Handle("/", api)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), readyTime)
		defer cancel()
		if stopping.Load() {
			http.Error(w, "stopping", http.StatusServiceUnavailable)
			return
		}
		if err := ready(ctx); err != nil {
			logger.WarnContext(ctx, "not ready", "error", err)
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})

	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true) // for gRPC, and to carry many streams on one connection
	h := &http.Server{
		Handler:           mux,
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	failed := make(chan error, 1)
	go func() { failed <- h.Serve(l) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	stopping.Store(true)
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTime)
	defer cancel()
	if err := h.Shutdown(stopCtx); err != nil {
		// Long transfers are cut off, and their clients start them again.
		logger.Warn("stopping with requests still in progress", "error", err)
		return h.Close()
	}
	return nil
}
