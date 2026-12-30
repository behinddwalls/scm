// Command scm-server is an example of a server that is built with scm. It reads
// settings from the environment, picks stores and an auth provider, and serves the
// API with JSON logs, telemetry and health checks.
//
// To run a server of your own, copy this folder into your repository and change
// what you need, such as stores.go to use a store of yours. It imports nothing
// that your code can't, except in services_test.go, which you leave out.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/extension/auth/static"
	"github.com/behinddwalls/scm/handler"
	"github.com/behinddwalls/scm/repo"
)

// version is set by building with --stamp.
var version = ""

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv); err != nil {
		fmt.Fprintln(os.Stderr, "scm-server:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string) error {
	command := "serve"
	if len(args) > 0 {
		command = args[0]
	}
	if command == "recover" && len(args) != 2 && len(args) != 3 {
		return errors.New("recover takes a repository, and a ref unless it is for all of them, such as scm-server recover project main")
	}
	if command != "recover" && len(args) > 1 {
		return fmt.Errorf("%s takes no arguments, and settings come from the environment (see scm-server help)", command)
	}
	switch command {
	case "version":
		fmt.Println(buildVersion())
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	c, err := readConfig(getenv)
	if err != nil {
		return err
	}
	switch command {
	case "serve":
		return serve(ctx, c, slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	case "migrate":
		return migrate(ctx, c)
	case "healthcheck":
		return healthcheck(ctx, c)
	case "recover":
		ref := ""
		if len(args) == 3 {
			if ref = args[2]; ref == "" {
				return errors.New("the ref to recover is empty; leave it out to recover all of them")
			}
		}
		return recoverRefs(ctx, c, os.Stdout, args[1], ref)
	}
	return fmt.Errorf("unknown command %q (see scm-server help)", command)
}

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.Main.Version
	}
	return "unknown"
}

func serve(ctx context.Context, c config, logger *slog.Logger) error {
	tokens, err := newAuth(c)
	if err != nil {
		return err
	}
	blobs, err := newBlobs(ctx, c)
	if err != nil {
		return err
	}
	refs, closeRefs, err := newRefs(ctx, c)
	if err != nil {
		return err
	}
	defer closeRefs()

	t, err := startTelemetry(ctx, c, logger)
	if err != nil {
		return err
	}
	defer t.stop(logger)

	repos, err := repo.NewService(repo.Options{Blobs: blobs, Refs: refs, Tracers: t.tracers, Meters: t.meters})
	if err != nil {
		return err
	}
	api, err := handler.New(handler.Options{Repos: repos, Auth: tokens, Logger: logger, Version: buildVersion(), Tracers: t.tracers, Meters: t.meters})
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", c.listen)
	if err != nil {
		return err
	}
	logger.Info("serving", "address", l.Addr().String(), "version", buildVersion(), "refstore", c.refStore, "blobstore", c.blobStore, "traces", c.traces, "metrics", c.metrics)
	// All repositories share the same stores, so any name will do.
	ready := func(ctx context.Context) error { return repos.Ready(ctx, "ready") }
	err = serveAPI(ctx, l, api, ready, logger)
	logger.Info("stopped", "error", err)
	return err
}

func newAuth(c config) (auth.Provider, error) {
	if c.adminToken == "" {
		return nil, errors.New("SCM_ADMIN_TOKEN is empty; set it to a long random value, which clients log in with")
	}
	if strings.ContainsFunc(c.adminToken, unicode.IsSpace) {
		return nil, errors.New("SCM_ADMIN_TOKEN contains white space, perhaps a line break at its end, so clients could not log in with it")
	}
	tokens := []static.Token{{
		SHA256: static.Hash(c.adminToken),
		Name:   c.adminName,
		Email:  c.adminEmail,
		Access: auth.Import,
		Repos:  []string{static.AllRepos},
	}}
	if c.tokensFile != "" {
		f, err := os.Open(c.tokensFile)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		more, err := static.ReadTokens(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.tokensFile, err)
		}
		tokens = append(tokens, more...)
	}
	return static.New(tokens)
}

// recoverRefs moves one ref of a repository to the end of its log, or all refs if
// ref is empty, after their database was restored from a backup.
func recoverRefs(ctx context.Context, c config, w io.Writer, repoName, ref string) error {
	blobs, err := newBlobs(ctx, c)
	if err != nil {
		return err
	}
	refs, closeRefs, err := newRefs(ctx, c)
	if err != nil {
		return err
	}
	defer closeRefs()
	repos, err := repo.NewService(repo.Options{Blobs: blobs, Refs: refs})
	if err != nil {
		return err
	}
	r, err := repos.Repo(repoName)
	if err != nil {
		return err
	}
	if ref != "" {
		from, to, err := r.Recover(ctx, ref)
		if err != nil {
			return err
		}
		printRecovery(w, repo.Recovery{Ref: ref, From: from, To: to})
		return nil
	}
	all, err := r.RecoverAll(ctx)
	for _, one := range all {
		printRecovery(w, one)
	}
	if len(all) > 0 {
		fmt.Fprintf(w, "Refs made after the backup are not in this list. For each of them, run: scm-server recover %s <ref>\n", repoName)
	}
	return err
}

func printRecovery(w io.Writer, r repo.Recovery) {
	switch {
	case r.Err != nil:
		fmt.Fprintf(w, "%s was not recovered: %v\n", r.Ref, r.Err)
	case r.From == r.To:
		fmt.Fprintf(w, "%s was already at the end of its log, version %d\n", r.Ref, r.To)
	default:
		fmt.Fprintf(w, "%s moved from version %d to %d\n", r.Ref, r.From, r.To)
	}
}

// healthcheck lets a container that has no shell or curl check itself.
func healthcheck(ctx context.Context, c config) error {
	host, port, err := net.SplitHostPort(c.listen)
	if err != nil {
		return fmt.Errorf("SCM_LISTEN: %w", err)
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "localhost" // it listens on every address
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/readyz", nil)
	if err != nil {
		return err
	}
	// A proxy set for the server's own calls must not be used here.
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server is not ready: %s", resp.Status)
	}
	return nil
}
