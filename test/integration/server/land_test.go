package server_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	metricnoop "go.opentelemetry.io/otel/metric/noop"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/core/objectstore"
	"github.com/behinddwalls/scm/server/core/reflog"
	"github.com/behinddwalls/scm/server/core/repository"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/test/testutil/testrepo"
	"github.com/behinddwalls/scm/test/testutil/teststores"
)

// TestConcurrentLands is the guarantee that everything else rests on. Several
// servers share storage that fails at random, before and after it does what it
// was asked. Clients repeat their requests until they get an answer. Every
// change that was accepted must be in main exactly once, and nothing else may
// be.
func TestConcurrentLands(t *testing.T) {
	t.Run("sqlite and disk", func(t *testing.T) {
		blobs, refs := teststores.New(t)
		testConcurrentLands(t, blobs, refs)
	})
	t.Run("postgres and s3", func(t *testing.T) {
		blobs, refs := newServiceStores(t)
		testConcurrentLands(t, blobs, refs)
	})
}

func testConcurrentLands(t *testing.T, blobs teststores.Blobs, refs teststores.Refs) {
	const servers, clients, each = 3, 4, 8
	calm := testrepo.Open(t, blobs, refs)
	first := calm.StartMain("shared")

	var repos []*testrepo.Repo
	for range servers {
		repos = append(repos, testrepo.OpenFlaky(t, blobs, refs, 0.05))
	}

	var mu sync.Mutex
	accepted := map[string]object.ID{} // path to what landed
	conflicted := 0
	var wg sync.WaitGroup
	for client := range clients {
		wg.Go(func() {
			for i := range each {
				path := fmt.Sprintf("client%d/%d", client, i)
				// Every change also edits the shared file every fourth time, to
				// cause conflicts.
				changes := []object.Change{calm.Write(path, path)}
				if i%4 == 0 {
					changes = append(changes, calm.Write("shared", path))
				}
				id := calm.Commit(first, changes...)
				req := testrepo.Landing(id, fmt.Sprintf("client%d-%d", client, i))
				for try := 0; ; try++ {
					// Repeats go to another server.
					got, err := repos[(client+i+try)%servers].Refs.Land(t.Context(), req)
					if errors.Is(err, teststores.ErrInjected) || errors.Is(err, entity.ErrContention) {
						continue
					}
					if err != nil {
						t.Errorf("land %s: %v", path, err)
						return
					}
					mu.Lock()
					if len(got.Conflicts) > 0 {
						conflicted++
					} else {
						accepted[path] = got.Changeset
					}
					mu.Unlock()
					break
				}
			}
		})
	}
	wg.Wait()
	if conflicted == 0 || len(accepted)+conflicted != clients*each {
		t.Errorf("%d landed and %d conflicted, out of %d", len(accepted), conflicted, clients*each)
	}

	// The history holds each accepted change once, and nothing more.
	head := calm.Main()
	page, next, err := calm.Changesets.History(t.Context(), entity.HistoryRequest{Repo: testrepo.Name, From: head, PageSize: 1000})
	if err != nil || !next.IsZero() {
		t.Fatalf("history: %v", err)
	}
	if len(page) != len(accepted)+1 || page[len(page)-1].ID != first {
		t.Errorf("history has %d changesets, want %d", len(page), len(accepted)+1)
	}
	for _, c := range page[:len(page)-1] {
		found := false
		for _, ch := range c.Changes {
			if id, ok := accepted[ch.Path]; ok && id == c.ID {
				found = true
			}
		}
		if !found {
			t.Errorf("changeset %s in history was never reported as landed", c.ID)
		}
	}
	// Every file of an accepted change is there.
	got := calm.Contents(head)
	for path := range accepted {
		if got[path] != path {
			t.Errorf("%s is missing from main", path)
		}
	}
	for path := range got {
		if _, ok := accepted[path]; !ok && strings.HasPrefix(path, "client") {
			t.Errorf("%s is in main but was reported as a conflict", path)
		}
	}

	// The log has one entry per version, each following the one before.
	log := openLog(t, blobs, refs)
	ref, err := log.Settled(t.Context(), entity.MainRef)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Version != int64(len(accepted))+1 {
		t.Errorf("main is at version %d after %d lands", ref.Version, len(accepted))
	}
	var before object.ID
	for v := int64(1); v <= ref.Version; v++ {
		content, found, err := log.Stored(t.Context(), entity.MainRef, v)
		if err != nil || !found {
			t.Fatalf("log entry %d: found %v, %v", v, found, err)
		}
		entry, err := reflog.ParseEntry(content)
		if err != nil {
			t.Fatal(err)
		}
		if entry.Version != v || entry.Old != before {
			t.Errorf("log entry %d is %+v, want it to follow %s", v, entry, before)
		}
		before = entry.New
	}
	if before != head {
		t.Errorf("the log ends at %s, but main is at %s", before, head)
	}
}

// openLog returns the log of the repository, which no controller shows.
func openLog(t *testing.T, blobs teststores.Blobs, refs teststores.Refs) *reflog.Log {
	t.Helper()
	stores, err := repository.NewOpener(blobs, refs, tracenoop.NewTracerProvider(), metricnoop.NewMeterProvider())
	if err != nil {
		t.Fatal(err)
	}
	r, err := stores.Open(testrepo.Name)
	if err != nil {
		t.Fatal(err)
	}
	cache := objectstore.NewCache()
	return reflog.New(r, objectstore.New(r, cache), cache, reflog.NewTurns(time.Minute))
}
