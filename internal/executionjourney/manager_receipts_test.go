package executionjourney

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/kpenfound/osmia/internal/admission"
	"github.com/kpenfound/osmia/internal/coreadapter"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/jev"
	"github.com/kpenfound/osmia/internal/plan"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
	mcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func (f *managerFixture) originalOwnerReceipt(repo *trace.Repository) (trace.TaskDelivery, error) {
	manager, err := repo.ManagerThread(fixturekit.Stream)
	if err != nil {
		return trace.TaskDelivery{}, err
	}
	for _, queued := range manager.Turns {
		req := queued.Request
		if req.TurnID != f.sent[0].Turn {
			continue
		}
		if req.Project != repo.Project() || req.Workstream != fixturekit.Stream ||
			req.Actor != intake.OwnerActor || req.Cause != "owner-message" || req.Revision != 1 ||
			req.AgentID != manager.Identity.ID || req.ThreadID != manager.Identity.ThreadID ||
			req.Prompt != f.sent[0].Text || !req.At.Equal(f.sent[0].At) {
			return trace.TaskDelivery{}, fmt.Errorf("owner request lost its original scope or input: %+v", req)
		}
		delivery, err := repo.TaskDelivery(req.Task)
		if err != nil {
			return delivery, err
		}
		want := admission.Task{Family: "owner-input", Key: req.TurnID,
			Target: admission.Target{Project: string(repo.Project()), Workstream: string(req.Workstream), Kind: trace.Manager, ID: manager.Identity.ID},
			Cause:  req.Cause, Decision: "answer-owner",
			Evidence: []admission.Evidence{{Ref: req.ID, Version: "1"}, {Ref: "conversation-epoch", Version: fmt.Sprint(manager.Epoch)}}}
		if !reflect.DeepEqual(delivery.Request, req) || !reflect.DeepEqual(delivery.Task, want) ||
			delivery.Reference != (admission.Reference{Project: string(repo.Project()), Workstream: string(req.Workstream), Delivery: want.Identity()}) ||
			!delivery.PinnedIDs || len(delivery.Continuations) != 0 ||
			delivery.Assessment.Disposition != admission.Actionable || !delivery.Assessment.Complete ||
			!reflect.DeepEqual(delivery.Assessment.Evidence, want.Evidence) || !delivery.ObservedAt.Equal(req.At) {
			return delivery, fmt.Errorf("owner receipt differs from its original task and accepted request: %+v", delivery)
		}
		return delivery, nil
	}
	return trace.TaskDelivery{}, fmt.Errorf("original owner request is absent")
}

func (f *managerFixture) checkOwnerView(ctx context.Context, turn string, session *mcp.ClientSession) {
	delivery, err := f.originalOwnerReceipt(f.current)
	if err != nil {
		f.problem("manager owner receipt", err)
		return
	}
	snapshot, ok := f.views[turn]
	if !ok {
		f.problem("manager view has no recorded snapshot", turn)
		return
	}
	viewed, err := viewFiles(ctx, session, ".")
	if err != nil {
		f.problem("manager view cannot be read", err)
		return
	}
	docs, ok := snapshot.committed(viewed)
	if !ok {
		f.problem("manager view lists", slices.Sorted(maps.Keys(viewed)), "which no committed document order within its snapshot supplies")
		return
	}
	counts := map[string]int{}
	for _, doc := range docs {
		switch root, _, _ := strings.Cut(doc.Path, "/"); root {
		case plan.SpecPath:
			f.checkSpecDocument(doc)
		case "admissions":
			f.checkReceiptDocument(doc, delivery)
		case "judgments":
			f.checkClassificationDocument(doc)
		default:
			f.problem("manager view holds an unexpected document", doc.Header, doc.Path)
		}
		counts[doc.Path]++
	}
	for path, count := range counts {
		if count != 1 {
			f.problem("manager view document revisions", path, count)
		}
	}
	if counts[plan.SpecPath] != 1 || counts["admissions/"+delivery.Reference.Delivery+".json"] != 1 {
		f.problem("manager view lacks its specification or owner receipt", counts)
	}
	f.ownerReceipt = delivery
}

func viewFiles(ctx context.Context, session *mcp.ClientSession, directory string) (map[string]string, error) {
	listed, err := intakefixture.ReadTool(ctx, session, directory)
	if err != nil {
		return nil, err
	}
	files := map[string]string{}
	for name := range strings.SplitSeq(listed, "\n") {
		file := path.Join(directory, name)
		if strings.HasSuffix(name, "/") {
			nested, err := viewFiles(ctx, session, file)
			if err != nil {
				return nil, err
			}
			maps.Copy(files, nested)
			continue
		}
		if files[file], err = intakefixture.ReadTool(ctx, session, file); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func (f *managerFixture) checkSpecDocument(doc trace.Document) {
	want := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: plan.SpecDocument, Revision: 1, Project: f.id, Workstream: fixturekit.Stream, At: doc.At, Actor: intake.ArchitectActor, Cause: "fixture", Depth: 1}
	if !reflect.DeepEqual(doc.Header, want) || !doc.At.Equal(fixturekit.DemoStart) || doc.Path != plan.SpecPath || doc.Content != managerDemoSpec {
		f.problem("manager view specification differs", doc)
	}
}

func (f *managerFixture) checkReceiptDocument(doc trace.Document, delivery trace.TaskDelivery) {
	if doc.Path != "admissions/"+delivery.Reference.Delivery+".json" || doc.ID != delivery.Reference.Delivery || doc.Project != f.id || doc.Workstream != fixturekit.Stream ||
		doc.Cause != delivery.Request.Cause || doc.Actor != (trace.Actor{Kind: "service", ID: "admission"}) ||
		doc.Schema != "osmia.trace.document" || doc.Version != trace.Version || doc.Revision != 1 || !doc.At.Equal(delivery.Request.At) {
		f.problem("manager receipt document scope", doc.Header, doc.Path)
	}
	var viewed trace.TaskDelivery
	if err := json.Unmarshal([]byte(doc.Content), &viewed); err != nil || !reflect.DeepEqual(viewed, delivery) {
		f.problem("manager viewed admission identity and content", doc.Path, viewed, err)
	}
}

func (f *managerFixture) checkClassificationDocument(doc trace.Document) {
	if err := secondMasonClassification(f.current, doc); err != nil {
		f.problem("manager view judgment", doc.Path, err)
	}
}

func secondMasonClassification(repo *trace.Repository, doc trace.Document) error {
	th, err := repo.Thread(fixturekit.Stream, "agent_mason2")
	if err != nil {
		return err
	}
	if len(th.Turns) != 1 || th.Turns[0].Request.TurnID != "build2" {
		return fmt.Errorf("second mason's turns: %+v", th.Turns)
	}
	req := th.Turns[0].Request
	var record jev.Record
	if err := json.Unmarshal([]byte(doc.Content), &record); err != nil {
		return err
	}
	identity, err := json.Marshal([]any{req.ID, "mason-classification", 1, record.Digest})
	if err != nil {
		return err
	}
	id := fmt.Sprintf("judgment_%x", sha256.Sum256(identity))
	header := trace.Header{Schema: "osmia.trace.document", Version: trace.Version, ID: id, Revision: 1, Project: repo.Project(), Workstream: fixturekit.Stream,
		At: doc.At, Actor: trace.Actor{Kind: "service", ID: jev.Role}, Cause: req.ID, Depth: req.Depth + 1}
	if !reflect.DeepEqual(doc.Header, header) || doc.Path != jev.Path(id) {
		return fmt.Errorf("document %+v at %s, want %+v", doc.Header, doc.Path, header)
	}
	want := jev.Record{Scope: coreadapter.Scope{Project: string(repo.Project()), Workstream: string(fixturekit.Stream), Thread: req.ThreadID, Turn: req.TurnID, Role: th.Identity.Role},
		Task: "mason-classification", Version: 1, Model: record.Model, Sources: []jev.Source{{Kind: "turn-request", ID: req.ID, Revision: req.Revision}},
		Digest: fmt.Sprintf("%x", sha256.Sum256(record.Request)), RequestBytes: len(record.Request), Request: record.Request,
		State: jev.StateFallback, Attempt: 1, Reason: jev.ReasonUnconfigured, Detail: record.Detail}
	if !reflect.DeepEqual(record, want) {
		return fmt.Errorf("judgment %+v, want %+v", record, want)
	}
	var asked struct{ State struct{ Message string } }
	if err := json.Unmarshal(record.Request, &asked); err != nil || asked.State.Message != "Built" {
		return fmt.Errorf("judged message %q: %v", asked.State.Message, err)
	}
	return nil
}

func (f *managerFixture) classificationReceipt(repo *trace.Repository) (trace.Document, error) {
	docs, err := trace.Documents(repo, fixturekit.Stream, false, "judgments/")
	if err != nil {
		return trace.Document{}, err
	}
	var found []trace.Document
	for _, doc := range docs {
		var record jev.Record
		if err := json.Unmarshal([]byte(doc.Content), &record); err != nil {
			return trace.Document{}, err
		}
		if record.Scope.Turn == "build2" {
			found = append(found, doc)
		}
	}
	if len(found) != 1 {
		return trace.Document{}, fmt.Errorf("the second mason's turn has %d judgments", len(found))
	}
	if err := secondMasonClassification(repo, found[0]); err != nil {
		return trace.Document{}, err
	}
	th, err := repo.Thread(fixturekit.Stream, "agent_mason2")
	if err != nil {
		return trace.Document{}, err
	}
	if r := th.Turns[0].Response; r == nil || r.Classification == nil || r.Classification.Window != "Built" || r.Classification.By != trace.ClassifiedByRule || r.Classification.Judgment != "" {
		return trace.Document{}, fmt.Errorf("the second mason's response is not the judged one: %+v", r)
	}
	for _, doc := range f.views[f.sent[0].Turn].docs {
		if doc.Path == found[0].Path && !reflect.DeepEqual(doc, found[0]) {
			return trace.Document{}, fmt.Errorf("the judgment changed after the owner's view: %+v", doc)
		}
	}
	return found[0], nil
}

func (f *managerFixture) checkOwnerReceipt(repo *trace.Repository) {
	delivery, err := f.originalOwnerReceipt(repo)
	if err != nil || !reflect.DeepEqual(delivery, f.ownerReceipt) {
		f.problem("owner receipt changed across repository or service restart", delivery, err)
	}
	deliveries, err := repo.TaskDeliveries(fixturekit.Stream)
	if err != nil {
		f.problem("owner deliveries after restart", err)
	}
	count := 0
	for _, candidate := range deliveries {
		if candidate.Task.Family == "owner-input" && candidate.Task.Key == f.sent[0].Turn {
			count++
			if !reflect.DeepEqual(candidate, delivery) {
				f.problem("duplicate owner delivery differs", candidate)
			}
		}
	}
	if count != 1 {
		f.problem("original owner delivery count", count)
	}
	classification, err := f.classificationReceipt(repo)
	if err != nil || !reflect.DeepEqual(classification, f.classification) {
		f.problem("the second mason's classification changed across repository or service restart", classification, err)
	}
}
