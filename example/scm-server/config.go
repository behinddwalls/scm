package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// config is everything that can be set from outside. It comes from environment
// variables, because the server runs in a container.
type config struct {
	listen  string
	dataDir string

	adminToken string
	adminName  string
	adminEmail string
	tokensFile string

	refStore    string
	postgresURL string

	blobStore   string
	s3Endpoint  string
	s3Bucket    string
	s3Region    string
	s3PathStyle bool

	// Whether to send these to a collector. OpenTelemetry reads where to.
	traces  bool
	metrics bool
}

const usage = `scm-server is an example of a server for scm.

Usage:
  scm-server [serve]       run the server
  scm-server migrate       prepare the Postgres database, before serving
  scm-server healthcheck   ask a server on this machine whether it is ready
  scm-server recover <repo> [<ref>]
                           bring back what a ref, or every ref, lost when their
                           database was restored from a backup
  scm-server version       print the version

Settings, from the environment:
  SCM_ADMIN_TOKEN    access token that may do everything (required to serve)
  SCM_ADMIN_NAME     name recorded for changes made with it (default "admin")
  SCM_ADMIN_EMAIL    email address recorded with that name
  SCM_TOKENS_FILE    JSON file with more access tokens
  SCM_LISTEN         address to listen on (default ":8080")
  SCM_DATA_DIR       directory for the sqlite and disk stores (default "/data")
  SCM_REFSTORE       "sqlite" (default) or "postgres"
  SCM_POSTGRES_URL   database for postgres
  SCM_BLOBSTORE      "disk" (default) or "s3"
  SCM_S3_BUCKET      bucket for s3, which must exist
  SCM_S3_REGION      region of the bucket (default "us-east-1")
  SCM_S3_ENDPOINT    address of an S3-compatible server, if it is not AWS
  SCM_S3_PATH_STYLE  "true" if that server needs the bucket in the path

To send traces and metrics to an OpenTelemetry collector, set the standard
OTEL_EXPORTER_OTLP_ENDPOINT, such as http://collector:4318, or
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT or OTEL_EXPORTER_OTLP_METRICS_ENDPOINT for
only one of them. OTEL_TRACES_EXPORTER=none or OTEL_METRICS_EXPORTER=none turns
one off, and OTEL_SDK_DISABLED=true both. The protocol is always http/protobuf.

S3 credentials come from the usual places, such as AWS_ACCESS_KEY_ID and
AWS_SECRET_ACCESS_KEY.
`

// readConfig checks the settings that every command shares.
func readConfig(getenv func(string) string) (config, error) {
	or := func(name, fallback string) string {
		if v := getenv(name); v != "" {
			return v
		}
		return fallback
	}
	c := config{
		listen:      or("SCM_LISTEN", ":8080"),
		dataDir:     or("SCM_DATA_DIR", "/data"),
		adminToken:  getenv("SCM_ADMIN_TOKEN"),
		adminName:   or("SCM_ADMIN_NAME", "admin"),
		adminEmail:  getenv("SCM_ADMIN_EMAIL"),
		tokensFile:  getenv("SCM_TOKENS_FILE"),
		refStore:    or("SCM_REFSTORE", "sqlite"),
		postgresURL: getenv("SCM_POSTGRES_URL"),
		blobStore:   or("SCM_BLOBSTORE", "disk"),
		s3Endpoint:  getenv("SCM_S3_ENDPOINT"),
		s3Bucket:    getenv("SCM_S3_BUCKET"),
		s3Region:    or("SCM_S3_REGION", "us-east-1"),
	}
	var err error
	if c.s3PathStyle, err = strconv.ParseBool(or("SCM_S3_PATH_STYLE", "false")); err != nil {
		return config{}, fmt.Errorf("SCM_S3_PATH_STYLE is %q, not true or false", getenv("SCM_S3_PATH_STYLE"))
	}
	for _, choice := range []struct {
		name, value string
		allowed     []string
	}{
		{"SCM_REFSTORE", c.refStore, []string{"sqlite", "postgres"}},
		{"SCM_BLOBSTORE", c.blobStore, []string{"disk", "s3"}},
	} {
		if !slices.Contains(choice.allowed, choice.value) {
			return config{}, fmt.Errorf("%s is %q, not %s", choice.name, choice.value, strings.Join(choice.allowed, " or "))
		}
	}
	if c.traces, err = exports(getenv, "TRACES"); err != nil {
		return config{}, err
	}
	if c.metrics, err = exports(getenv, "METRICS"); err != nil {
		return config{}, err
	}
	if c.refStore == "postgres" && c.postgresURL == "" {
		return config{}, fmt.Errorf("SCM_REFSTORE is postgres, but SCM_POSTGRES_URL is empty")
	}
	if c.blobStore == "s3" && c.s3Bucket == "" {
		return config{}, fmt.Errorf("SCM_BLOBSTORE is s3, but SCM_S3_BUCKET is empty")
	}
	return c, nil
}

// exports tells whether the standard OpenTelemetry variables ask for a signal,
// TRACES or METRICS, to be sent.
func exports(getenv func(string) string, signal string) (bool, error) {
	if strings.EqualFold(getenv("OTEL_SDK_DISABLED"), "true") {
		return false, nil
	}
	if getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") == "" {
		return false, nil
	}
	name := "OTEL_" + signal + "_EXPORTER"
	switch exporter := getenv(name); exporter {
	case "none":
		return false, nil
	case "", "otlp":
	default:
		return false, fmt.Errorf("%s is %q, not otlp or none", name, exporter)
	}
	for _, name := range []string{"OTEL_EXPORTER_OTLP_" + signal + "_PROTOCOL", "OTEL_EXPORTER_OTLP_PROTOCOL"} {
		if protocol := getenv(name); protocol == "http/protobuf" {
			break // the signal's own setting comes first
		} else if protocol != "" {
			return false, fmt.Errorf("%s is %q, but only http/protobuf is supported", name, protocol)
		}
	}
	return true, nil
}
