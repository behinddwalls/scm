package controller

import (
	"context"
	"fmt"
	"strings"

	"go.opentelemetry.io/otel/metric"

	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
	"github.com/behinddwalls/scm/server/extension/refstore"
)

// RefController reads refs, creates them, and lands changesets on them.
type RefController struct {
	*shared
	attempts metric.Int64Histogram
}

// Get reads a ref.
func (c *RefController) Get(ctx context.Context, repo, name string) (entity.Ref, error) {
	r, err := c.open(repo)
	if err != nil {
		return entity.Ref{}, err
	}
	return r.log.Ref(ctx, name)
}

// List returns one page of refs, and where the next one continues, which is empty
// at the end.
func (c *RefController) List(ctx context.Context, req entity.ListRefsRequest) (refs []entity.Ref, next string, err error) {
	r, err := c.open(req.Repo)
	if err != nil {
		return nil, "", err
	}
	limit, err := pageSize(req.PageSize)
	if err != nil {
		return nil, "", err
	}
	return r.log.List(ctx, req.Prefix, req.After, limit)
}

// Create creates a ref that points at an existing changeset. If the ref is
// there and points at it already, that is a success too, because an earlier
// request may have done it without its caller knowing.
func (c *RefController) Create(ctx context.Context, req entity.CreateRefRequest) (entity.Ref, error) {
	r, err := c.open(req.Repo)
	if err != nil {
		return entity.Ref{}, err
	}
	if err := refstore.ValidateName(req.Name); err != nil {
		return entity.Ref{}, entity.Invalid(err)
	}
	if strings.HasPrefix(req.Name, entity.ImportPrefix) {
		return entity.Ref{}, entity.Invalidf("refs starting with %q can only be made by importing", entity.ImportPrefix)
	}
	if err := r.objects.Reader().Requested(ctx, object.KindChangeset, req.Changeset); err != nil {
		return entity.Ref{}, err
	}
	return r.log.Move(ctx, req.By, req.Name, "create", func(current entity.Ref) (object.ID, error) {
		if !current.Changeset.IsZero() && current.Changeset != req.Changeset {
			return object.ID{}, fmt.Errorf("ref %s: %w", req.Name, entity.ErrAlreadyExists)
		}
		return req.Changeset, nil
	})
}
