package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/delivery"
	"github.com/kpenfound/osmia/internal/hearsay"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestPublishTerminalPullRequestWithoutCurrentWorkCoverage(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*publisherFixture)
		terminal bool
		label    string
		state    string
	}{
		{"legacy merge", func(f *publisherFixture) {
			f.document(fixturekit.Stream, delivery.OwnPullRequestOutcomeDocument, 2, delivery.OwnPullRequestOutcomePath,
				`{"pull_request":7,"outcome":"merged","merge_commit":"m"}`, hr(13), ownerActor)
		}, true, "(merged)", "completed"},
		{"assembled legacy merge", func(f *publisherFixture) {
			f.document(fixturekit.Stream, delivery.OwnPullRequestOutcomeDocument, 2, delivery.OwnPullRequestOutcomePath,
				`{"pull_request":7,"outcome":"merged","merge_commit":"m"}`, hr(13), ownerActor)
			f.setFeature(fixturekit.Stream, "assembled", "assembled", "Current work awaits delivery", hr(14))
		}, true, "(merged)", "started"},
		{"newer work", func(f *publisherFixture) {
			f.document(fixturekit.Stream, "spec", 2, "spec.md", "# Upload limits\n\nCap uploads at 20 MiB.\n", hr(13), ownerActor)
		}, true, "(merged)", "completed"},
		{"closed", func(f *publisherFixture) {
			f.document(fixturekit.Stream, delivery.OwnPullRequestOutcomeDocument, 2, delivery.OwnPullRequestOutcomePath,
				`{"pull_request":7,"outcome":"closed"}`, hr(13), ownerActor)
		}, true, "(closed without merging)", "completed"},
		{"earlier number", func(f *publisherFixture) {
			f.document(fixturekit.Stream, delivery.OwnPullRequestOutcomeDocument, 2, delivery.OwnPullRequestOutcomePath,
				`{"pull_request":6,"outcome":"merged"}`, hr(13), ownerActor)
		}, false, "(open)", "completed"},
		{"changed repository", func(f *publisherFixture) {
			publication, found, err := delivery.CurrentOwnPublication(f.repo, fixturekit.Stream)
			fixturekit.Must(f.t, err)
			if !found {
				f.t.Fatal("missing publication")
			}
			publication.Fork = "other/r"
			fixturekit.ResolutionDocument(f.t, f.repo, fixturekit.Stream, delivery.PublicationDocument, delivery.PublicationPath, publication, hr(13), ownerActor)
		}, false, "(open)", "completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPublisherFixture(t)
			f.document(fixturekit.Stream, "spec", 1, "spec.md", "# Upload limits\n\nCap uploads at 10 MiB.\n", hr(1), ownerActor)
			f.recordMerge(fixturekit.Stream)
			tc.change(f)
			recorded, err := delivery.RecordedOwnPullRequest(f.repo, fixturekit.Stream)
			fixturekit.Must(t, err)
			if recorded.Finished() != tc.terminal || recorded.Covered || recorded.Delivered {
				t.Fatalf("terminal evidence: %+v", recorded)
			}
			if tc.terminal && recorded.Discrepancy == "" {
				t.Fatal("unproven delivery lost its discrepancy")
			}
			active, err := trace.MemberDocumentsActive(f.repo, fixturekit.Stream)
			fixturekit.Must(t, err)
			if !active {
				t.Fatal("unproven delivery retired current work")
			}
			before := f.workstreamRecord(fixturekit.Stream)
			if before.Versions[0].State != tc.state {
				t.Fatalf("terminal presentation changed workstream state: %+v", before.Versions[0])
			}
			if !strings.Contains(before.Versions[0].Description, tc.label) {
				t.Fatalf("terminal presentation: %s", before.Versions[0].Description)
			}
			recoverHooks := f.down()
			f.cleanup(fixturekit.Stream)
			if f.keptWorkstreamRecord(fixturekit.Stream).Current() != before.Current() {
				t.Fatal("cleanup changed pending presentation")
			}
			f.restart()
			if f.keptWorkstreamRecord(fixturekit.Stream).Current() != before.Current() {
				t.Fatal("restart changed pending presentation")
			}
			recoverHooks()
			posts, _ := f.pass()
			stream := find(posts, "workstream", "workstream", string(fixturekit.Stream))
			if stream == nil || !strings.Contains(stream.Str("description"), tc.label) {
				t.Fatal("recovery lost terminal presentation")
			}
			var wire hearsay.Wire
			fixturekit.Must(t, json.Unmarshal([]byte(stream.Raw), &wire))
			if wire.Digest() != before.Current() {
				t.Fatal("recovery changed pending content")
			}
			if len(f.keptKeys()) != 0 {
				t.Fatal("posted records remain pending")
			}
			f.restart()
			if again, _ := f.pass(); len(again) != 0 {
				t.Fatal("recovery reposted unchanged records")
			}
		})
	}
}

func (f *publisherFixture) workstreamRecord(stream config.WorkstreamID) hearsay.Record {
	f.t.Helper()
	in, err := collectPublishInputs(context.Background(), f.repo, f.cfg)
	fixturekit.Must(f.t, err)
	for _, rec := range workstreamRecords(in) {
		if rec.Key == "workstream/"+string(stream) {
			return rec
		}
	}
	f.t.Fatal("missing workstream record")
	return hearsay.Record{}
}
