package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	wire "github.com/kpenfound/osmia/internal/api"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/readview"
	"github.com/kpenfound/osmia/internal/runtime"
	"github.com/kpenfound/osmia/internal/trace"
)

type workgroupFeedAuthority struct {
	manager      *trace.Repository
	host, bundle config.WorkstreamID
	members      []trace.CrossRepoMember
	close        func()
}

func workgroupAuthorityError(err error) *APIError {
	var wrapped apiErrAsError
	if errors.As(err, &wrapped) {
		return wrapped.Api
	}
	code := Internal
	if errors.Is(err, errWorkgroupJoining) || errors.Is(err, trace.ErrMembershipChanged) || errors.Is(err, trace.ErrLocked) || errors.Is(err, trace.ErrMemberRetired) {
		code = Conflict
	}
	return &APIError{Code: code, Message: err.Error()}
}

func (s *Service) openWorkgroupFeed(ctx context.Context, raw string) (workgroupFeedAuthority, *APIError) {
	return s.openWorkgroupFeedMode(ctx, raw, true)
}

func (s *Service) openWorkgroupFeedForRead(ctx context.Context, raw string) (workgroupFeedAuthority, *APIError) {
	return s.openWorkgroupFeedMode(ctx, raw, false)
}

func (s *Service) openWorkgroupFeedMode(ctx context.Context, raw string, needContext bool) (workgroupFeedAuthority, *APIError) {
	managerRepository := s.managerRepository
	if !needContext {
		managerRepository = s.managerRepositoryForRead
	}
	id, err := config.ParseWorkgroupID(raw)
	if err != nil {
		return workgroupFeedAuthority{}, &APIError{Code: Validation, Message: "workgroup must be a workgroup ID: g_ followed by 32 lowercase hexadecimal digits"}
	}
	cfg, projects := s.runtimes()
	for _, active := range projects {
		if !cfg.Active(active.id) {
			continue
		}
		groups, _, err := trace.Workgroups(active.repository)
		if err != nil {
			return workgroupFeedAuthority{}, workgroupAuthorityError(err)
		}
		for _, group := range groups {
			if group.ID != id {
				continue
			}
			members := make([]trace.CrossRepoMember, 0, len(group.Members))
			for _, member := range group.Members {
				members = append(members, trace.CrossRepoMember{Workstream: member, Project: active.repository})
			}
			live := false
			for _, member := range members {
				if _, archived := s.archivedWorkstream(string(member.Workstream)); !archived {
					live = true
					break
				}
			}
			if !live && needContext {
				return workgroupFeedAuthority{}, workgroupAuthorityError(lifecycle.ErrNoLiveWorkgroupContext)
			}
			manager, host, bundle, close, err := managerRepository(ctx, active.repository, group.Members[0])
			if err != nil {
				return workgroupFeedAuthority{}, workgroupAuthorityError(err)
			}
			return workgroupFeedAuthority{manager, host, bundle, members, close}, nil
		}
	}
	for _, active := range projects {
		if !cfg.Active(active.id) {
			continue
		}
		group, _, err := active.repository.CrossRepoWorkgroup(id)
		if err != nil {
			return workgroupFeedAuthority{}, workgroupAuthorityError(err)
		}
		if group.ID == "" {
			directory, err := cfg.Root.WorkgroupTrace(id)
			if err != nil {
				return workgroupFeedAuthority{}, workgroupAuthorityError(err)
			}
			if _, err := os.Stat(directory); err == nil {
				return workgroupFeedAuthority{}, workgroupAuthorityError(errWorkgroupJoining)
			} else if !errors.Is(err, os.ErrNotExist) {
				return workgroupFeedAuthority{}, workgroupAuthorityError(err)
			}
			break
		}
		members, err := s.crossRepoMemberRepos(ctx, group)
		if err != nil {
			return workgroupFeedAuthority{}, workgroupAuthorityError(err)
		}
		slices.SortFunc(members, func(a, b trace.CrossRepoMember) int {
			return slices.Index(group.Members, a.Workstream) - slices.Index(group.Members, b.Workstream)
		})
		member, err := s.firstLiveWorkgroupMember(group)
		if err != nil {
			return workgroupFeedAuthority{}, workgroupAuthorityError(err)
		}
		if member == "" {
			if needContext || group.Conversation == nil {
				return workgroupFeedAuthority{}, workgroupAuthorityError(lifecycle.ErrNoLiveWorkgroupContext)
			}
			_, _, origin, api := s.conversationTrace(string(group.Conversation.Workstream))
			if api != nil {
				return workgroupFeedAuthority{}, workgroupAuthorityError(apiErrAsError{Api: api})
			}
			manager, host, bundle, close, err := managerRepository(ctx, origin, group.Conversation.Workstream)
			if err != nil {
				return workgroupFeedAuthority{}, workgroupAuthorityError(err)
			}
			return workgroupFeedAuthority{manager, host, bundle, members, close}, nil
		}
		for _, m := range members {
			if m.Workstream != member {
				continue
			}
			manager, host, bundle, close, err := managerRepository(ctx, m.Project, member)
			if err != nil {
				return workgroupFeedAuthority{}, workgroupAuthorityError(err)
			}
			return workgroupFeedAuthority{manager, host, bundle, members, close}, nil
		}
		return workgroupFeedAuthority{}, workgroupAuthorityError(errWorkgroupJoining)
	}
	return workgroupFeedAuthority{}, &APIError{Code: Validation, Message: fmt.Sprintf("workgroup %s is not in an active project", id)}
}

func (s *Service) workgroupSend(ctx context.Context, raw string, req SendRequest) (ConversationEntry, *APIError) {
	return s.sendManager(ctx, "", req, func() (*trace.Repository, config.WorkstreamID, config.WorkstreamID, func(), error) {
		a, api := s.openWorkgroupFeed(ctx, raw)
		if api != nil {
			return nil, "", "", nil, apiErrAsError{Api: api}
		}
		return a.manager, a.host, a.bundle, a.close, nil
	})
}

func (s *Service) workgroupFeed(ctx context.Context, raw string) (WorkgroupFeedResponse, *APIError) {
	a, api := s.openWorkgroupFeedForRead(ctx, raw)
	if api != nil {
		return WorkgroupFeedResponse{}, api
	}
	defer a.close()
	generations := []func() uint64{func() uint64 { return a.manager.GenerationFor(a.host) }, s.storeGeneration}
	out, err := readview.Consistent(func() (WorkgroupFeedResponse, error) {
		designed, err := s.designHistory(a.manager, a.host)
		if err != nil {
			return WorkgroupFeedResponse{}, err
		}
		entries, err := managerFeedEntries(a.manager, a.host, designed...)
		if err != nil {
			return WorkgroupFeedResponse{}, err
		}
		repos := map[config.WorkstreamID]config.ProjectID{}
		for _, m := range a.members {
			repos[m.Workstream] = m.Project.Project()
		}
		thread, err := a.manager.ManagerThread(a.host)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return WorkgroupFeedResponse{}, err
		}
		for _, q := range thread.Turns {
			member := q.Request.Workstream
			if id, addressed := addressedMember(q.Request); addressed {
				if id != "" {
					member = id
				}
			} else if member == a.host {
				continue
			}
			if _, ok := repos[member]; !ok {
				continue
			}
			for i := range entries {
				if entries[i].Turn == q.Request.TurnID && entries[i].Kind != "action" {
					entries[i].Workstream, entries[i].Repo = member, repos[member]
				}
			}
		}
		entries = slices.DeleteFunc(entries, func(e FeedEntry) bool { return e.Kind == "action" })
		type actionIdentity struct {
			Entry  ConversationEntry
			Member config.WorkstreamID
		}
		seen := map[actionIdentity]bool{}
		emit := func(e ConversationEntry, member config.WorkstreamID) {
			key := actionIdentity{e, member}
			if seen[key] {
				return
			}
			seen[key] = true
			if _, ok := repos[member]; !ok {
				member = ""
			}
			entries = append(entries, FeedEntry{Kind: e.Kind, At: e.At, Turn: e.Turn, Text: e.Text, State: e.State, Workstream: member, Repo: repos[member]})
		}
		if _, err := managerActionsWithIdentity(a.manager, a.host, emit); err != nil {
			return WorkgroupFeedResponse{}, err
		}
		for _, archive := range managerArchiveActionsOf(s.memberArchives(), func(archived runtime.Archive) bool {
			return slices.Contains(workstreamsOf(a.members), archived.Workstream)
		}) {
			emit(archive.ConversationEntry, archive.Workstream)
		}
		summaries := []WorkgroupMemberSummary{}
		for _, m := range a.members {
			type memberRead struct {
				summary WorkgroupMemberSummary
				actions []actionIdentity
				briefs  []FeedEntry
			}
			member, err := readview.Consistent(func() (memberRead, error) {
				var out memberRead
				var err error
				out.summary, err = s.workgroupMemberSummary(m)
				if err != nil || out.summary.Archived {
					return out, err
				}
				_, err = managerActionsWithIdentity(a.manager, m.Workstream, func(e ConversationEntry, stream config.WorkstreamID) {
					out.actions = append(out.actions, actionIdentity{e, stream})
				})
				if err != nil {
					return out, err
				}
				out.briefs, err = briefEntries(m.Project, m.Workstream)
				return out, err
			}, func() uint64 { return m.Project.GenerationFor(m.Workstream) }, func() uint64 { return a.manager.GenerationFor(m.Workstream) }, s.storeGeneration)
			if err != nil {
				return WorkgroupFeedResponse{}, err
			}
			summaries = append(summaries, member.summary)
			for _, action := range member.actions {
				emit(action.Entry, action.Member)
			}
			for _, b := range member.briefs {
				b.Workstream, b.Repo = m.Workstream, m.Project.Project()
				entries = append(entries, b)
			}
		}
		refs, err := trace.Read[trace.ImageReference](a.manager, a.host)
		if err != nil {
			return WorkgroupFeedResponse{}, err
		}
		for _, ref := range refs {
			var source *trace.Repository
			for _, m := range a.members {
				if m.Workstream == ref.Member {
					source = m.Project
					break
				}
			}
			if source == nil {
				return WorkgroupFeedResponse{}, fmt.Errorf("image reference names an unknown member")
			}
			entry := FeedEntry{Kind: "image", At: ref.At, Turn: ref.Turn, Workstream: ref.Member, Repo: source.Project(), Image: &wire.FeedImage{ID: ref.ImageID}}
			if _, archived := s.archivedWorkstream(string(ref.Member)); archived {
				entry.Image.Placeholder = fmt.Sprintf("image removed when %s was archived", ref.Member)
			} else {
				v, err := source.StoredImage(ref.Member, ref.ImageID)
				if err != nil {
					return WorkgroupFeedResponse{}, err
				}
				entry.Image.URL, entry.Image.ContentType = imageURL(ref.Member, ref.ImageID), v.ContentType
			}
			entries = append(entries, entry)
		}
		slices.SortStableFunc(entries, func(a, b FeedEntry) int { return a.At.Compare(b.At) })
		return WorkgroupFeedResponse{Workgroup: config.WorkgroupID(raw), Entries: entries, Members: summaries}, nil
	}, generations...)
	if err != nil {
		return WorkgroupFeedResponse{}, workgroupAuthorityError(err)
	}
	return out, nil
}

func workstreamsOf(members []trace.CrossRepoMember) []config.WorkstreamID {
	out := make([]config.WorkstreamID, 0, len(members))
	for _, m := range members {
		out = append(out, m.Workstream)
	}
	return out
}

func (s *Service) workgroupMemberSummary(m trace.CrossRepoMember) (WorkgroupMemberSummary, error) {
	summary := WorkgroupMemberSummary{Workstream: m.Workstream, Repo: m.Project.Project(), Units: map[string]int{}}
	if archive, ok := s.archivedWorkstream(string(m.Workstream)); ok {
		if archive.Project != summary.Repo {
			return summary, trace.ErrConflict
		}
		w := WorkstreamStatus{Workstream: m.Workstream, Project: archive.Project, State: &archive.State}
		if err := presentArchivedWorkstream(m.Project, &w, archive); err != nil {
			return summary, err
		}
		summary.State, summary.DisplayState, summary.Wait, summary.PRLink, summary.Archived, summary.ArchivedBy = w.State, w.DisplayState, w.Wait, archive.DeliveryLink, true, archivedBy(archive)
		return summary, nil
	}
	rows, unreadable, api := s.projectStatuses(&activeProject{id: m.Project.Project(), repository: m.Project})
	if api != nil {
		return summary, apiErrAsError{Api: api}
	}
	if d, ok := unreadable[m.Workstream]; ok {
		return summary, fmt.Errorf("%s", d.Message)
	}
	for _, row := range rows {
		w := row.status
		if w.Workstream != m.Workstream {
			continue
		}
		summary.State, summary.DisplayState, summary.Wait = w.State, w.DisplayState, w.Wait
		for _, u := range w.Units {
			summary.Units[u.State]++
		}
		for _, a := range w.Agents {
			if !trace.ManagerLike(a.Role) && (a.State == "running" || a.State == "captured") {
				summary.Running = true
			}
		}
		if summary.Wait == "" {
			for _, gate := range w.Gates {
				if gate.Reason != "" {
					summary.Wait = gate.Reason
					break
				}
			}
		}
		evidence, err := readMemberEvidence(m.Project, m.Workstream)
		if err != nil {
			return summary, err
		}
		if evidence.Published {
			summary.PRLink = evidence.Publication.URL
		}
		return summary, nil
	}
	return summary, fmt.Errorf("%w: member %s has no live status", errWorkgroupJoining, m.Workstream)
}

const addressedNote = "The owner addressed workstream "

// addressedMember reports whether the owner's message addressed a member of the
// workgroup, and which one, from the note the manager's turn carries. The note
// leads the request's context; a request saved before it moved there carries it
// in the first line of its system prompt. The ID is empty when the note names
// no valid workstream.
func addressedMember(req trace.TurnRequest) (config.WorkstreamID, bool) {
	line, _, _ := strings.Cut(req.Context, "\n")
	tail, found := strings.CutPrefix(line, addressedNote)
	if !found {
		line, _, _ = strings.Cut(req.SystemPrompt, "\n")
		_, tail, found = strings.Cut(line, " "+addressedNote)
	}
	if !found {
		return "", false
	}
	address, _, _ := strings.Cut(tail, ",")
	id, err := config.ParseWorkstreamID(address)
	if err != nil {
		return "", true
	}
	return id, true
}
