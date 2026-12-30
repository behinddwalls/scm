package handler

import (
	"context"

	"connectrpc.com/connect"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/proto"

	scmv1 "github.com/behinddwalls/scm/api/scm/v1"
	"github.com/behinddwalls/scm/extension/auth"
	"github.com/behinddwalls/scm/extension/refstore"
	"github.com/behinddwalls/scm/object"
	"github.com/behinddwalls/scm/repo"
)

// ServerService

func (s *service) GetInfo(ctx context.Context, _ *connect.Request[scmv1.GetInfoRequest]) (*connect.Response[scmv1.GetInfoResponse], error) {
	caller := callOf(ctx).caller
	return connect.NewResponse(&scmv1.GetInfoResponse{
		Version:     s.options.Version,
		MaxBlobSize: s.options.Repos.MaxBlobSize(),
		UserName:    caller.Name,
		UserEmail:   caller.Email,
	}), nil
}

// ChangesetService

func (s *service) CreateChangeset(ctx context.Context, req *connect.Request[scmv1.CreateChangesetRequest]) (*connect.Response[scmv1.CreateChangesetResponse], error) {
	r, by, err := s.open(ctx, req.Msg.Repo, auth.Write)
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
	id, c, err := r.CreateChangeset(ctx, by, repo.NewChange{Base: base, Changes: changes, Message: req.Msg.Message, Labels: req.Msg.Labels})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.CreateChangesetResponse{Changeset: changesetProto(id, c)}), nil
}

func (s *service) GetChangeset(ctx context.Context, req *connect.Request[scmv1.GetChangesetRequest]) (*connect.Response[scmv1.GetChangesetResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	id, c, err := r.Resolve(ctx, req.Msg.Revision)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.GetChangesetResponse{Changeset: changesetProto(id, c)}), nil
}

func (s *service) ListHistory(ctx context.Context, req *connect.Request[scmv1.ListHistoryRequest]) (*connect.Response[scmv1.ListHistoryResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	limit, err := pageSize(req.Msg.PageSize)
	if err != nil {
		return nil, err
	}
	start, err := historyStart(ctx, r, req.Msg.Revision, req.Msg.PageToken)
	if err != nil {
		return nil, err
	}
	ids, changesets, next, err := r.History(ctx, start, limit)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.ListHistoryResponse{Changesets: historyProto(ids, changesets), NextPageToken: next.String()}), nil
}

func (s *service) ListFileHistory(ctx context.Context, req *connect.Request[scmv1.ListFileHistoryRequest]) (*connect.Response[scmv1.ListFileHistoryResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	limit, err := pageSize(req.Msg.PageSize)
	if err != nil {
		return nil, err
	}
	start, err := historyStart(ctx, r, req.Msg.Revision, req.Msg.PageToken)
	if err != nil {
		return nil, err
	}
	ids, changesets, next, err := r.FileHistory(ctx, start, req.Msg.Path, limit)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.ListFileHistoryResponse{Changesets: historyProto(ids, changesets), NextPageToken: next.String()}), nil
}

// historyStart returns the changeset that a page of history starts at. The
// token is the changeset to continue from, so it does not matter where the ref
// has moved since.
func historyStart(ctx context.Context, r *repo.Repo, revision, token string) (object.ID, error) {
	start, err := parseOptionalID(token)
	if err == nil && start.IsZero() {
		start, _, err = r.Resolve(ctx, revision)
	}
	return start, err
}

// historyProto leaves out what the changesets changed, which can be a lot.
func historyProto(ids []object.ID, changesets []object.Changeset) []*scmv1.Changeset {
	out := make([]*scmv1.Changeset, len(ids))
	for i, c := range changesets {
		c.Changes = nil
		out[i] = changesetProto(ids[i], c)
	}
	return out
}

// FileService

const (
	treesAtOnce = 32
	// maxTreesSize is when GetTrees stops adding directories. It is half the
	// message limit, because it is only checked after each batch.
	maxTreesSize = maxMessageSize / 2
)

func (s *service) GetTrees(ctx context.Context, req *connect.Request[scmv1.GetTreesRequest]) (*connect.Response[scmv1.GetTreesResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	ids, err := parseIDs(req.Msg.Ids)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.GetTreesResponse{}
	size := 0
	for len(ids) > 0 {
		batch := ids[:min(len(ids), treesAtOnce)]
		ids = ids[len(batch):]
		trees := make([]*scmv1.Tree, len(batch))
		g, ctx := errgroup.WithContext(ctx)
		for i, id := range batch {
			g.Go(func() error {
				t, err := r.Tree(ctx, id)
				trees[i] = treeProto(id, t)
				return err
			})
		}
		if err := g.Wait(); err != nil {
			return nil, err
		}
		for _, t := range trees {
			size += proto.Size(t)
			if size > maxTreesSize && len(resp.Trees) > 0 {
				return connect.NewResponse(resp), nil
			}
			resp.Trees = append(resp.Trees, t)
		}
	}
	return connect.NewResponse(resp), nil
}

func (s *service) ListDirectory(ctx context.Context, req *connect.Request[scmv1.ListDirectoryRequest]) (*connect.Response[scmv1.ListDirectoryResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	id, c, err := r.Resolve(ctx, req.Msg.Revision)
	if err != nil {
		return nil, err
	}
	treeID, tree, err := r.Directory(ctx, c, req.Msg.Path)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.ListDirectoryResponse{ChangesetId: id.String(), Tree: treeProto(treeID, tree)}), nil
}

// RefService

func (s *service) GetRef(ctx context.Context, req *connect.Request[scmv1.GetRefRequest]) (*connect.Response[scmv1.GetRefResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	ref, err := r.Ref(ctx, req.Msg.Name)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.GetRefResponse{Ref: refProto(ref)}), nil
}

func (s *service) ListRefs(ctx context.Context, req *connect.Request[scmv1.ListRefsRequest]) (*connect.Response[scmv1.ListRefsResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Read)
	if err != nil {
		return nil, err
	}
	limit, err := pageSize(req.Msg.PageSize)
	if err != nil {
		return nil, err
	}
	refs, next, err := r.ListRefs(ctx, req.Msg.Prefix, req.Msg.PageToken, limit)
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
	r, by, err := s.open(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	id, err := object.ParseID(req.Msg.ChangesetId)
	if err != nil {
		return nil, err
	}
	ref, err := r.CreateRef(ctx, by, req.Msg.Name, id)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&scmv1.CreateRefResponse{Ref: refProto(ref)}), nil
}

func (s *service) Land(ctx context.Context, req *connect.Request[scmv1.LandRequest]) (*connect.Response[scmv1.LandResponse], error) {
	r, by, err := s.open(ctx, req.Msg.Repo, auth.Write)
	if err != nil {
		return nil, err
	}
	id, err := object.ParseID(req.Msg.ChangesetId)
	if err != nil {
		return nil, err
	}
	expected, err := parseOptionalID(req.Msg.ExpectedHeadId)
	if err != nil {
		return nil, err
	}
	result, err := r.Land(ctx, by, repo.LandRequest{Ref: req.Msg.Ref, Changeset: id, RequestID: req.Msg.RequestId, ExpectedHead: expected})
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
		ref := refstore.Ref{Name: req.Msg.Ref, Version: result.Version, Changeset: result.Changeset}
		resp.Result = &scmv1.LandResponse_Landed{Landed: &scmv1.Landed{ChangesetId: result.Changeset.String(), Ref: refProto(ref)}}
	}
	return connect.NewResponse(resp), nil
}

// ImportService

func importedProto(gitCommit string, id object.ID) *scmv1.ImportedCommit {
	return &scmv1.ImportedCommit{GitCommit: gitCommit, ChangesetId: id.String()}
}

func (s *service) FindImportedCommits(ctx context.Context, req *connect.Request[scmv1.FindImportedCommitsRequest]) (*connect.Response[scmv1.FindImportedCommitsResponse], error) {
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Import)
	if err != nil {
		return nil, err
	}
	if err := checkCount(len(req.Msg.GitCommits)); err != nil {
		return nil, err
	}
	ids, err := r.ImportedCommits(ctx, req.Msg.GitCommits)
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
	r, _, err := s.open(ctx, req.Msg.Repo, auth.Import)
	if err != nil {
		return nil, err
	}
	if err := checkCount(len(req.Msg.Commits)); err != nil {
		return nil, err
	}
	commits := make([]repo.GitCommit, len(req.Msg.Commits))
	for i, c := range req.Msg.Commits {
		changes, err := parseChanges(c.Changes)
		if err != nil {
			return nil, err
		}
		commits[i] = repo.GitCommit{
			ID:        c.GitCommit,
			Parents:   c.ParentGitCommits,
			Changes:   changes,
			Author:    parseSignature(c.Author),
			Committer: parseSignature(c.Committer),
			Message:   c.Message,
		}
	}
	ids, err := r.ImportCommits(ctx, commits)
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
	r, by, err := s.open(ctx, req.Msg.Repo, auth.Import)
	if err != nil {
		return nil, err
	}
	git, main, err := r.FinishImport(ctx, by, req.Msg.Branch, req.Msg.HeadGitCommit, req.Msg.UpdateMain)
	if err != nil {
		return nil, err
	}
	resp := &scmv1.FinishImportResponse{GitRef: refProto(git), MainUpdated: main.Changeset == git.Changeset}
	if !main.Changeset.IsZero() {
		resp.Main = refProto(main)
	}
	return connect.NewResponse(resp), nil
}
