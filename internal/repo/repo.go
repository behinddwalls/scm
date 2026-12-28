// Package repo implements version control on top of the storage extensions:
// creating changesets, landing them on refs, and reading them back.
//
// Everything is written so that a crash at any point leaves a repository that
// works. Objects are written before anything points at them, and the only
// change made in place is a conditional write to one ref.
package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/behinddwalls/scm/extension/blobstore"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
)

var (
	// ErrInvalid means that the request can never succeed as it stands.
	ErrInvalid = errors.New("invalid request")
	// ErrNotFound means that something the request names does not exist.
	ErrNotFound = errors.New("not found")
	// ErrAlreadyExists means that a ref to be created is already there.
	ErrAlreadyExists = errors.New("already exists")
	// ErrContention means that others kept moving the ref first. Trying again
	// is safe.
	ErrContention = errors.New("too many changes to the ref at once")
	// ErrUnknownFormat means that a newer server has written to the repository
	// in a way that this one does not know. Only upgrading this one helps.
	ErrUnknownFormat = errors.New("written by a newer server")
	// ErrBehind means that a ref's log has moves that the database lacks. The
	// ref can't move until someone calls Recover.
	ErrBehind = errors.New("the database is older than the log, and scm-server recover can repair it")
	// ErrDamaged means that stored data is not what was written, or that
	// something stored refers to an object that is not there. Trying again does
	// not help. Someone has to look at the storage.
	ErrDamaged = errors.New("damaged data in storage")
)

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)
}

// invalid marks an error from checking a request as ErrInvalid. It keeps the
// text, because that says what is invalid.
func invalid(err error) error { return invalidError{err} }

type invalidError struct{ error }

func (e invalidError) Unwrap() []error { return []error{ErrInvalid, e.error} }

// damagedf returns an ErrDamaged. It wraps no other error, so that a bad ID in
// storage, for example, is not taken for one in the request.
func damagedf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDamaged, fmt.Sprintf(format, args...))
}

// GitCommitLabel holds the git commit that a changeset was imported from. Only
// importing sets it, so it also shows that a changeset came from git.
const GitCommitLabel = "git-commit"

// RebasedFromLabel holds the changeset that a rebased one was made from. Only
// landing sets it, so it also shows which changesets have landed as a copy.
const RebasedFromLabel = "rebased-from"

// Options configures a Service.
type Options struct {
	Blobs blobstore.Factory
	Refs  refstore.Factory
	// MaxBlobSize is the largest file accepted, in bytes.
	MaxBlobSize int64
	// Meters receives metrics. Without it, there are none.
	Meters metric.MeterProvider
	// Now is the clock. It defaults to time.Now.
	Now func() time.Time
}

// Service gives access to repositories. It is safe for concurrent use.
type Service struct {
	options Options
	cache   *cache
	landing keyedLock
	lands   metric.Int64Histogram
	// maxMoveTime is the constant of that name, except in tests.
	maxMoveTime time.Duration
}

// NewService returns a Service.
func NewService(o Options) (*Service, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Meters == nil {
		o.Meters = noop.NewMeterProvider()
	}
	lands, err := o.Meters.Meter("github.com/behinddwalls/scm/internal/repo").Int64Histogram("scm.land.attempts",
		metric.WithDescription("How many attempts each land took, by result. More than one means that others moved the ref first, or that a write failed."),
		metric.WithUnit("{attempt}"),
		metric.WithExplicitBucketBoundaries(1, 2, 3, 5, 10, maxAttempts))
	if err != nil {
		return nil, err
	}
	return &Service{options: o, cache: newCache(cacheBytes), lands: lands, maxMoveTime: maxMoveTime}, nil
}

// Repo is one repository.
type Repo struct {
	service *Service
	name    string
	blobs   blobstore.Store
	refs    refstore.Store
}

// Repo opens a repository. It need not hold anything yet.
func (s *Service) Repo(name string) (*Repo, error) {
	if err := ValidateRepoName(name); err != nil {
		return nil, err
	}
	blobs, err := s.options.Blobs.For(blobstore.Config{Repo: name})
	if err != nil {
		return nil, fmt.Errorf("open blob store of %s: %w", name, err)
	}
	refs, err := s.options.Refs.For(refstore.Config{Repo: name})
	if err != nil {
		return nil, fmt.Errorf("open ref store of %s: %w", name, err)
	}
	return &Repo{service: s, name: name, blobs: blobs, refs: refs}, nil
}

// ValidateRepoName checks a repository name.
func ValidateRepoName(name string) error {
	ok := len(name) >= 1 && len(name) <= 100
	for i, c := range []byte(name) {
		alphanumeric := 'a' <= c && c <= 'z' || '0' <= c && c <= '9'
		ok = ok && (alphanumeric || i > 0 && strings.IndexByte("._-", c) >= 0)
	}
	if !ok {
		return invalidf("repository name %q must be 1 to 100 lower-case letters, digits, '.', '_' or '-', and start with a letter or digit", name)
	}
	return nil
}

// Person is who a request is made by.
type Person struct {
	Name  string
	Email string
}

func (r *Repo) signature(p Person) object.Signature {
	return object.Signature{Name: p.Name, Email: p.Email, Unix: r.service.options.Now().Unix()}
}

// Resolve returns the changeset that a revision stands for. A revision is a
// changeset ID or the name of a ref.
func (r *Repo) Resolve(ctx context.Context, revision string) (object.ID, object.Changeset, error) {
	s := r.reader()
	id, err := object.ParseID(revision)
	if err == nil {
		err = s.requested(ctx, object.KindChangeset, id)
	} else {
		var ref refstore.Ref
		ref, err = r.Ref(ctx, revision)
		id = ref.Changeset
	}
	if err != nil {
		return object.ID{}, object.Changeset{}, err
	}
	c, err := s.changeset(ctx, id)
	return id, c, err
}
