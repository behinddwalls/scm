package reflog

import (
	"errors"
	"testing"
	"time"

	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/objectstore"
	"github.com/behinddwalls/scm/server/core/repository"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

func TestParseEntry(t *testing.T) {
	for content, want := range map[string]error{
		`{"version": 7}`:                nil, // from before entries had a format
		`{"format": 1, "version": 7}`:   nil,
		`{"format": 2, "version": 7}`:   entity.ErrUnknownFormat,
		`{"format": 2, "version": "7"}`: entity.ErrUnknownFormat, // which this server can't even read
	} {
		if entry, err := ParseEntry([]byte(content)); !errors.Is(err, want) || err == nil && entry.Version != 7 {
			t.Errorf("%s gave %+v, %v, want %v", content, entry, err, want)
		}
	}
}

// TestSettleAfterReading checks that Settled writes all records of a move, even if
// its log entry is already stored and has been read.
func TestSettleAfterReading(t *testing.T) {
	blobs, refs := teststores.New(t)
	open := func() *Log {
		t.Helper()
		stores, err := repository.NewOpener(blobs, refs, tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider())
		if err != nil {
			t.Fatal(err)
		}
		r, err := stores.Open("test")
		if err != nil {
			t.Fatal(err)
		}
		cache := objectstore.NewCache()
		return New(r, objectstore.New(r, cache), cache, NewTurns(time.Minute))
	}
	first, mine := object.Sum(object.KindChangeset, []byte("first")), object.Sum(object.KindChangeset, []byte("mine"))
	stopped := open()
	current, err := stopped.Move(t.Context(), entity.Person{Name: "Ada"}, entity.MainRef, "create", func(entity.Ref) (object.ID, error) { return first, nil })
	if err != nil {
		t.Fatal(err)
	}
	next, err := nextRow(current, Entry{New: mine, RequestID: "mine", Requested: mine, Copies: []Copy{{Original: first, Copy: mine}}})
	if err != nil {
		t.Fatal(err)
	}
	// A server that stops after moving the ref and storing only the log entry.
	if err := errors.Join(stopped.repo.Refs.Update(t.Context(), next, current.Version),
		stopped.objects.PutRecord(t.Context(), logKey(entity.MainRef, next.Version), next.Entry)); err != nil {
		t.Fatal(err)
	}

	l := open()
	if _, found, err := l.Stored(t.Context(), entity.MainRef, next.Version); err != nil || !found {
		t.Fatalf("the log entry is stored: %v, %v", found, err)
	}
	if got, err := l.Settled(t.Context(), entity.MainRef); err != nil || got.Version != next.Version {
		t.Fatalf("Settled returned %+v, %v, want version %d", got, err, next.Version)
	}
	if entry, err := l.LandRecord(t.Context(), entity.MainRef, "mine"); err != nil || entry == nil || entry.New != mine {
		t.Errorf("the land record is %+v, %v", entry, err)
	}
	if as, err := l.CopyOf(t.Context(), entity.MainRef, first); err != nil || as != mine {
		t.Errorf("the record of the copy is %v, %v", as, err)
	}
}
