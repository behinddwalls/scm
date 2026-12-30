package handler

import (
	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
)

// parseID reads an ID that a client sent.
func parseID(text string) (object.ID, error) {
	id, err := object.ParseID(text)
	if err != nil {
		return object.ID{}, entity.Invalid(err)
	}
	return id, nil
}

func parseIDs(texts []string) ([]object.ID, error) {
	if err := entity.ValidateCount(len(texts)); err != nil {
		return nil, err
	}
	ids := make([]object.ID, len(texts))
	for i, text := range texts {
		var err error
		if ids[i], err = parseID(text); err != nil {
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
	return parseID(text)
}

// The API's modes have the same numbers as the object package's.
var _ = [1]struct{}{}[scmv1.Mode_MODE_DIRECTORY-scmv1.Mode(object.ModeDir)]

func parseChanges(changes []*scmv1.Change) ([]object.Change, error) {
	out := make([]object.Change, len(changes))
	for i, c := range changes {
		if c.Mode < 0 || c.Mode > scmv1.Mode_MODE_DIRECTORY {
			return nil, entity.Invalidf("%s has unknown mode %d", c.Path, c.Mode)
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

func changesetProto(c entity.Changeset) *scmv1.Changeset {
	out := &scmv1.Changeset{
		Id:        c.ID.String(),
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

func treeProto(t entity.Tree) *scmv1.Tree {
	out := &scmv1.Tree{Id: t.ID.String(), Entries: make([]*scmv1.TreeEntry, len(t.Entries))}
	for i, e := range t.Entries {
		out.Entries[i] = &scmv1.TreeEntry{Name: e.Name, Mode: scmv1.Mode(e.Mode), Id: e.ID.String()}
	}
	return out
}

func refProto(r entity.Ref) *scmv1.Ref {
	return &scmv1.Ref{Name: r.Name, ChangesetId: r.Changeset.String(), Version: r.Version}
}
