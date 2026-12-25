package flow

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/redact"
	"github.com/kpenfound/osmia/internal/store"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *Factory) inspectGit(group store.Subject) turns.Tool {
	return turns.Tool{Name: "inspect_git", Description: "For a project name in this group or its references, fetch the current upstream base tip and optionally check ancestry of a full commit ID. With diff=true compare the member's sealed base with its assembled head instead.", Schema: schema(`"project":{"type":"string"},"commit":{"type":"string"},"diff":{"type":"boolean"}`, "project"), Call: func(ctx context.Context, input json.RawMessage) (string, error) {
		var in struct {
			Project, Commit string
			Diff            bool
		}
		if json.Unmarshal(input, &in) != nil || in.Project == "" {
			return "", &core.Refused{Reason: "name a workgroup project"}
		}
		var project ProjectData
		var id, base, head string
		err := f.Store.View(ctx, func(r *store.Reader) error {
			g, err := r.Subject(group.ID)
			if err != nil {
				return err
			}
			d, err := decode[WorkgroupData](g)
			if err != nil {
				return err
			}
			members, err := r.Members(g.ID)
			if err != nil {
				return err
			}
			for _, m := range members {
				s, p, err := f.Project(r, m.Project)
				if err != nil {
					return err
				}
				if s.Name != in.Project {
					continue
				}
				id, project = s.ID, p
				data, err := Workstream(m)
				if err != nil {
					return err
				}
				if data.Seal != nil {
					base, head = data.Seal.Base, data.Head
				}
				return nil
			}
			for _, ref := range d.References {
				s, p, err := f.Project(r, ref)
				if err != nil {
					return err
				}
				if s.Name == in.Project {
					id, project = s.ID, p
					return nil
				}
			}
			return &core.Refused{Reason: "project is not a member or an open reference"}
		})
		if err != nil {
			return "", err
		}
		git := f.Git(id, project)
		if in.Diff {
			if base == "" || head == "" {
				return "", &core.Refused{Reason: "no sealed candidate to compare"}
			}
			patch, err := git.Diff(ctx, base, head)
			if err != nil {
				return "", err
			}
			if len(patch) > readLimit {
				patch = patch[:readLimit] + "\n[excerpt]"
			}
			return fmt.Sprintf("%s %s..%s\n%s", project.Upstream, base, head, redact.Scrub(patch)), nil
		}
		tip, err := f.upstreamBase(ctx, git, project)
		if err != nil {
			return "", &core.Refused{Reason: "upstream observation unavailable: " + redact.Scrub(err.Error())}
		}
		source := ReferenceSource{Upstream: project.Upstream, Branch: project.BaseBranch, Fetched: f.Now().UTC()}
		result := source.describe(tip)
		if in.Commit == "" {
			return result, nil
		}
		if _, err := hex.DecodeString(in.Commit); err != nil || len(in.Commit) != len(tip) {
			return "", &core.Refused{Reason: "give a full hexadecimal commit ID"}
		}
		known, err := git.Known(ctx, in.Commit)
		if err != nil {
			return "", err
		}
		if !known {
			return result + "; requested object unavailable, ancestry unknown", nil
		}
		yes, err := git.Ancestor(ctx, in.Commit, tip)
		if err != nil {
			return "", err
		}
		if !yes {
			return result + "; " + in.Commit + " is not an ancestor of " + tip, nil
		}
		commit, err := git.Commit(ctx, in.Commit)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s; %s is an ancestor of %s. Parents: %s. %s", result, in.Commit, tip, strings.Join(commit.Parents, ", "), redact.Scrub(firstLine(commit.Message))), nil
	}}
}

type evidenceReader interface {
	Evidence(ctx context.Context, pushed PushedCommit, check, test string) (string, error)
}

func (f *Factory) checkEvidence(group store.Subject) turns.Tool {
	return turns.Tool{Name: "check_evidence", Description: "List the CI checks on a pushed workgroup commit with their states. Name a check from the list to read redacted output from its log, where the owner allows it. If the project's CI records tests separately, also name one test. Otherwise you get the end of the whole log of a failed job, never one test's output. Omit commit for the current push.", Schema: schema(`"workstream":{"type":"string"},"commit":{"type":"string"},"check":{"type":"string"},"test":{"type":"string"}`, "workstream"), Call: func(ctx context.Context, input json.RawMessage) (string, error) {
		var in struct{ Workstream, Commit, Check, Test string }
		if json.Unmarshal(input, &in) != nil {
			return "", &core.Refused{Reason: "provide a workstream ID"}
		}
		var p ProjectData
		err := f.Store.View(ctx, func(r *store.Reader) error {
			ws, err := f.inGroup(r, group, in.Workstream)
			if err != nil || ws.ID != ws.Workstream {
				return &core.Refused{Reason: "choose a workstream in this group"}
			}
			_, p, err = f.Project(r, ws.Project)
			if err != nil {
				return err
			}
			data, err := Workstream(ws)
			if err != nil {
				return err
			}
			if data.PullRequest != nil && (in.Commit == "" || in.Commit == data.PullRequest.Pushed) {
				in.Commit = data.PullRequest.Pushed
				if in.Commit != "" {
					return nil
				}
			}
			ops, err := r.OperationsOn(ws.ID)
			if err != nil {
				return err
			}
			for _, op := range ops {
				var watch watchInput
				if op.Action == "watch-checks" && json.Unmarshal(op.Input, &watch) == nil && in.Commit != "" && watch.Commit == in.Commit {
					return nil
				}
			}
			return &core.Refused{Reason: "no matching push recorded for this workstream"}
		})
		if err != nil {
			return "", err
		}
		reader, ok := f.Statuses[p.CI].(evidenceReader)
		if !ok {
			if _, err := f.GitHostOf(p); err != nil && f.Statuses[p.CI] == nil && p.CI != NoCI {
				return "", &core.Refused{Reason: err.Error()}
			}
			return "", &core.Refused{Reason: "the project's CI does not provide this evidence"}
		}
		report, err := reader.Evidence(ctx, PushedCommit{Repository: headRepository(p), Upstream: p.Upstream, Commit: in.Commit}, in.Check, in.Test)
		if err != nil {
			return "", &core.Refused{Reason: redact.Scrub(err.Error())}
		}
		return fmt.Sprintf("%s@%s\n%s", p.Upstream, in.Commit, redact.Scrub(report)), nil
	}}
}
