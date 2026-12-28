package server

import (
	"fmt"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/internal/repo"
	"github.com/behinddwalls/scm/object"
)

// maxIDs is how many IDs or commits one request can name.
const maxIDs = 1000

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{repo.ErrInvalid}, args...)...)
}

func checkCount(n int) error {
	if n > maxIDs {
		return invalidf("the request names %d items, over the limit of %d", n, maxIDs)
	}
	return nil
}

func parseIDs(texts []string) ([]object.ID, error) {
	if err := checkCount(len(texts)); err != nil {
		return nil, err
	}
	ids := make([]object.ID, len(texts))
	for i, text := range texts {
		var err error
		if ids[i], err = object.ParseID(text); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// parseOptionalID reads an ID that may be left out.
func parseOptionalID(text string) (object.ID, error) {
	if text == "" {
		return object.ID{}, nil
	}
	return object.ParseID(text)
}

func pageSize(n int32) (int, error) {
	switch {
	case n == 0:
		return 100, nil
	case n < 0 || n > 1000:
		return 0, invalidf("page size %d is not between 1 and 1,000", n)
	}
	return int(n), nil
}

// The API's modes have the same numbers as the object package's.
var _ = [1]struct{}{}[scmv1.Mode_MODE_DIRECTORY-scmv1.Mode(object.ModeDir)]

func parseChanges(changes []*scmv1.Change) ([]object.Change, error) {
	out := make([]object.Change, len(changes))
	for i, c := range changes {
		if c.Mode < 0 || c.Mode > scmv1.Mode_MODE_DIRECTORY {
			return nil, invalidf("%s has unknown mode %d", c.Path, c.Mode)
		}
		id, err := parseOptionalID(c.BlobId)
		if err != nil {
			return nil, err
		}
		out[i] = object.Change{Path: c.Path, Deleted: c.Deleted, Mode: object.Mode(c.Mode), ID: id}
	}
	return out, nil
}

func parseSignature(s *scmv1.Signature) object.Signature {
	return object.Signature{Name: s.GetName(), Email: s.GetEmail(), Unix: s.GetUnixSeconds(), OffsetMinutes: int(s.GetOffsetMinutes())}
}

func signatureProto(s object.Signature) *scmv1.Signature {
	return &scmv1.Signature{Name: s.Name, Email: s.Email, UnixSeconds: s.Unix, OffsetMinutes: int32(s.OffsetMinutes)}
}

func changesetProto(id object.ID, c object.Changeset) *scmv1.Changeset {
	out := &scmv1.Changeset{
		Id:        id.String(),
		TreeId:    c.Tree.String(),
		Changes:   make([]*scmv1.Change, len(c.Changes)),
		Author:    signatureProto(c.Author),
		Committer: signatureProto(c.Committer),
		Message:   c.Message,
		Labels:    c.Labels,
	}
	for _, p := range c.Parents {
		out.ParentIds = append(out.ParentIds, p.String())
	}
	for i, ch := range c.Changes {
		out.Changes[i] = &scmv1.Change{Path: ch.Path, Deleted: ch.Deleted, Mode: scmv1.Mode(ch.Mode), BlobId: ch.ID.String()}
	}
	return out
}

func treeProto(id object.ID, t object.Tree) *scmv1.Tree {
	out := &scmv1.Tree{Id: id.String(), Entries: make([]*scmv1.TreeEntry, len(t.Entries))}
	for i, e := range t.Entries {
		out.Entries[i] = &scmv1.TreeEntry{Name: e.Name, Mode: scmv1.Mode(e.Mode), Id: e.ID.String()}
	}
	return out
}

func refProto(r refstore.Ref) *scmv1.Ref {
	return &scmv1.Ref{Name: r.Name, ChangesetId: r.Changeset.String(), Version: r.Version}
}
