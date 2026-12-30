package handler

import (
	"context"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/example/scm-server/auth"
	"github.com/behinddwalls/scm/platform/base/object"
	"github.com/behinddwalls/scm/server/entity"
)

// ServerService

func (s *service) GetInfo(ctx context.Context, _ *connect.Request[scmv1.GetInfoRequest]) (*connect.Response[scmv1.GetInfoResponse], error) {
	caller := callOf(ctx).caller
	return connect.NewResponse(&scmv1.GetInfoResponse{
		Version:     s.options.Version,
		MaxBlobSize: s.options.Controllers.MaxBlobSize(),
		UserName:    caller.Name,
		UserEmail:   caller.Email,
	}), nil
}

// ChangesetService

func (s *service) CreateChangeset(ctx context.Context, req *connect.Request[scmv1.CreateChangesetRequest]) (*connect.Response[scmv1.CreateChangesetResponse], error) {
	by, err := s.allow(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	base, err := parseOptionalID(req.Msg.BaseId)
	if err != nil {
		return nil, err
	}
	changes, err := parseChanges(req.Msg.Changes)
	if err != nil {
		return nil, err
	}
	c, err := s.options.Controllers.Changesets.Create(ctx, entity.CreateChangesetRequest{
		Repo: req.Msg.Repo, By: by, Base: base, Changes: changes, Message: req.Msg.Message, Labels: req.Msg.Labels,
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.CreateChangesetResponse{Changeset: changesetProto(c)}), nil
}

func (s *service) GetChangeset(ctx context.Context, req *connect.Request[scmv1.GetChangesetRequest]) (*connect.Response[scmv1.GetChangesetResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	c, err := s.options.Controllers.Changesets.Get(ctx, req.Msg.Repo, req.Msg.Revision)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.GetChangesetResponse{Changeset: changesetProto(c)}), nil
}

func (s *service) ListHistory(ctx context.Context, req *connect.Request[scmv1.ListHistoryRequest]) (*connect.Response[scmv1.ListHistoryResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	from, err := parseOptionalID(req.Msg.PageToken)
	if err != nil {
		return nil, err
	}
	page, next, err := s.options.Controllers.Changesets.History(ctx, entity.HistoryRequest{
		Repo: req.Msg.Repo, Revision: req.Msg.Revision, From: from, PageSize: int(req.Msg.PageSize),
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.ListHistoryResponse{Changesets: historyProto(page), NextPageToken: next.String()}), nil
}

func (s *service) ListFileHistory(ctx context.Context, req *connect.Request[scmv1.ListFileHistoryRequest]) (*connect.Response[scmv1.ListFileHistoryResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	from, err := parseOptionalID(req.Msg.PageToken)
	if err != nil {
		return nil, err
	}
	page, next, err := s.options.Controllers.Changesets.FileHistory(ctx, entity.HistoryRequest{
		Repo: req.Msg.Repo, Revision: req.Msg.Revision, From: from, PageSize: int(req.Msg.PageSize),
	}, req.Msg.Path)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.ListFileHistoryResponse{Changesets: historyProto(page), NextPageToken: next.String()}), nil
}

// historyProto leaves out what the changesets changed, which can be a lot.
func historyProto(page []entity.Changeset) []*scmv1.Changeset {
	out := make([]*scmv1.Changeset, len(page))
	for i, c := range page {
		c.Changes = nil
		out[i] = changesetProto(c)
	}
	return out
}

// FileService

// maxTreesSize is when GetTrees stops adding directories. The client asks again for
// the rest.
const maxTreesSize = maxMessageSize / 2

func (s *service) GetTrees(ctx context.Context, req *connect.Request[scmv1.GetTreesRequest]) (*connect.Response[scmv1.GetTreesResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	ids, err := parseIDs(req.Msg.Ids)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.GetTreesResponse{}
	size := 0
	for tree, err := range s.options.Controllers.Files.Trees(ctx, req.Msg.Repo, ids) {
		if err != nil {
			return nil, err
		}
		t := treeProto(tree)
		size += proto.Size(t)
		if size > maxTreesSize && len(resp.Trees) > 0 {
			break
		}
		resp.Trees = append(resp.Trees, t)
	}
	return connect.NewResponse(resp), nil
}

func (s *service) ListDirectory(ctx context.Context, req *connect.Request[scmv1.ListDirectoryRequest]) (*connect.Response[scmv1.ListDirectoryResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	id, tree, err := s.options.Controllers.Files.Directory(ctx, req.Msg.Repo, req.Msg.Revision, req.Msg.Path)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.ListDirectoryResponse{ChangesetId: id.String(), Tree: treeProto(tree)}), nil
}

// RefService

func (s *service) GetRef(ctx context.Context, req *connect.Request[scmv1.GetRefRequest]) (*connect.Response[scmv1.GetRefResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	ref, err := s.options.Controllers.Refs.Get(ctx, req.Msg.Repo, req.Msg.Name)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.GetRefResponse{Ref: refProto(ref)}), nil
}

func (s *service) ListRefs(ctx context.Context, req *connect.Request[scmv1.ListRefsRequest]) (*connect.Response[scmv1.ListRefsResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	refs, next, err := s.options.Controllers.Refs.List(ctx, entity.ListRefsRequest{
		Repo: req.Msg.Repo, Prefix: req.Msg.Prefix, After: req.Msg.PageToken, PageSize: int(req.Msg.PageSize),
	})
	if err != nil {
		return nil, err
	}
	resp := &scmv1.ListRefsResponse{NextPageToken: next}
	for _, ref := range refs {
		resp.Refs = append(resp.Refs, refProto(ref))
	}
	return connect.NewResponse(resp), nil
}

func (s *service) CreateRef(ctx context.Context, req *connect.Request[scmv1.CreateRefRequest]) (*connect.Response[scmv1.CreateRefResponse], error) {
	by, err := s.allow(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	id, err := parseID(req.Msg.ChangesetId)
	if err != nil {
		return nil, err
	}
	ref, err := s.options.Controllers.Refs.Create(ctx, entity.CreateRefRequest{Repo: req.Msg.Repo, By: by, Name: req.Msg.Name, Changeset: id})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.CreateRefResponse{Ref: refProto(ref)}), nil
}

func (s *service) Land(ctx context.Context, req *connect.Request[scmv1.LandRequest]) (*connect.Response[scmv1.LandResponse], error) {
	by, err := s.allow(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	id, err := parseID(req.Msg.ChangesetId)
	if err != nil {
		return nil, err
	}
	expected, err := parseOptionalID(req.Msg.ExpectedHeadId)
	if err != nil {
		return nil, err
	}
	result, err := s.options.Controllers.Refs.Land(ctx, entity.LandRequest{
		Repo: req.Msg.Repo, By: by, Ref: req.Msg.Ref, Changeset: id, RequestID: req.Msg.RequestId, ExpectedHead: expected,
	})
	if err != nil {
		return nil, err
	}
	resp := &scmv1.LandResponse{}
	switch {
	case result.HeadMoved:
		resp.Result = &scmv1.LandResponse_HeadMoved{HeadMoved: &scmv1.HeadMoved{HeadId: result.Head.String()}}
	case len(result.Conflicts) > 0:
		resp.Result = &scmv1.LandResponse_Conflict{Conflict: &scmv1.LandConflict{Paths: result.Conflicts, HeadId: result.Head.String()}}
	default:
		ref := entity.Ref{Name: req.Msg.Ref, Version: result.Version, Changeset: result.Changeset}
		resp.Result = &scmv1.LandResponse_Landed{Landed: &scmv1.Landed{ChangesetId: result.Changeset.String(), Ref: refProto(ref)}}
	}
	return connect.NewResponse(resp), nil
}

// ImportService

func importedProto(gitCommit string, id object.ID) *scmv1.ImportedCommit {
	return &scmv1.ImportedCommit{GitCommit: gitCommit, ChangesetId: id.String()}
}

func (s *service) FindImportedCommits(ctx context.Context, req *connect.Request[scmv1.FindImportedCommitsRequest]) (*connect.Response[scmv1.FindImportedCommitsResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Import)
	if err != nil {
		return nil, err
	}
	ids, err := s.options.Controllers.Imports.Find(ctx, req.Msg.Repo, req.Msg.GitCommits)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.FindImportedCommitsResponse{}
	for i, id := range ids {
		if !id.IsZero() {
			resp.Commits = append(resp.Commits, importedProto(req.Msg.GitCommits[i], id))
		}
	}
	return connect.NewResponse(resp), nil
}

func (s *service) ImportCommits(ctx context.Context, req *connect.Request[scmv1.ImportCommitsRequest]) (*connect.Response[scmv1.ImportCommitsResponse], error) {
	_, err := s.allow(ctx, req.Msg.Repo, auth.Import)
	if err != nil {
		return nil, err
	}
	if err := entity.ValidateCount(len(req.Msg.Commits)); err != nil {
		return nil, err
	}
	commits := make([]entity.GitCommit, len(req.Msg.Commits))
	for i, c := range req.Msg.Commits {
		changes, err := parseChanges(c.Changes)
		if err != nil {
			return nil, err
		}
		commits[i] = entity.GitCommit{
			ID:        c.GitCommit,
			Parents:   c.ParentGitCommits,
			Changes:   changes,
			Author:    parseSignature(c.Author),
			Committer: parseSignature(c.Committer),
			Message:   c.Message,
		}
	}
	ids, err := s.options.Controllers.Imports.Commits(ctx, req.Msg.Repo, commits)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.ImportCommitsResponse{}
	for i, id := range ids {
		resp.Commits = append(resp.Commits, importedProto(commits[i].ID, id))
	}
	return connect.NewResponse(resp), nil
}

func (s *service) FinishImport(ctx context.Context, req *connect.Request[scmv1.FinishImportRequest]) (*connect.Response[scmv1.FinishImportResponse], error) {
	by, err := s.allow(ctx, req.Msg.Repo, auth.Import)
	if err != nil {
		return nil, err
	}
	git, main, err := s.options.Controllers.Imports.Finish(ctx, entity.FinishImportRequest{
		Repo: req.Msg.Repo, By: by, Branch: req.Msg.Branch, Commit: req.Msg.HeadGitCommit, UpdateMain: req.Msg.UpdateMain,
	})
	if err != nil {
		return nil, err
	}
	resp := &scmv1.FinishImportResponse{GitRef: refProto(git), MainUpdated: main.Changeset == git.Changeset}
	if !main.Changeset.IsZero() {
		resp.Main = refProto(main)
	}
	return connect.NewResponse(resp), nil
}
