// Command scm-server is the server for scm. This package is the only place that
// knows which stores there are. To use one of your own, change stores.go in a
// copy of this repository. The package can't be copied out of it, because it
// uses an internal one.
package main

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/behinddwalls/scm/internal/repo"
	"github.com/behinddwalls/scm/server"
)

// version is set when a release is built.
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
	if command == "recover" && len(args) != 3 {
		return errors.New("recover takes a repository and a ref, such as scm-server recover project main")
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
		return recoverRef(ctx, c, args[1], args[2])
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

	s, err := server.New(server.Options{Blobs: blobs, Refs: refs, Auth: tokens, Logger: logger, Version: buildVersion(), Tracers: t.tracers, Meters: t.meters})
	if err != nil {
		return err
	}
	l, err := net.Listen("tcp", c.listen)
	if err != nil {
		return err
	}
	logger.Info("serving", "address", l.Addr().String(), "version", buildVersion(), "refstore", c.refStore, "blobstore", c.blobStore, "traces", c.traces, "metrics", c.metrics)
	err = s.Run(ctx, l)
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

// recoverRef moves a ref to the end of its log, after its database was restored
// from a backup.
func recoverRef(ctx context.Context, c config, repoName, ref string) error {
	blobs, err := newBlobs(ctx, c)
	if err != nil {
		return err
	}
	refs, closeRefs, err := newRefs(ctx, c)
	if err != nil {
		return err
	}
	defer closeRefs()
	service, err := repo.NewService(repo.Options{Blobs: blobs, Refs: refs})
	if err != nil {
		return err
	}
	r, err := service.Repo(repoName)
	if err != nil {
		return err
	}
	from, to, err := r.Recover(ctx, ref)
	switch {
	case err != nil:
		return err
	case to == 0:
		return fmt.Errorf("repository %s has no ref %s, and no log of one", repoName, ref)
	case from == to:
		fmt.Printf("%s was already at the end of its log, version %d\n", ref, to)
	default:
		fmt.Printf("%s moved from version %d to %d\n", ref, from, to)
	}
	return nil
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
