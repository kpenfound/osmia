package runtime_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

type deliveryGateway struct{ controller *control.Controller }

func (g deliveryGateway) Admit(ctx context.Context, req control.AdmissionRequest) (control.Admission, error) {
	return g.controller.Admit(ctx, req, control.Conditions{Online: true, Reconciled: true})
}
func (g deliveryGateway) Complete(ctx context.Context, outcome control.Outcome) error {
	return g.controller.Complete(ctx, outcome)
}

type deliveryFixture struct {
	f        *fixture
	store    *state.Store
	controls *control.Controller
	local    recovery.Local
	gateway  deliveryGateway
}

func deliverySetup(t *testing.T) *deliveryFixture {
	t.Helper()
	f := setup(t, "complete")
	ctx := context.Background()
	root, err := config.ResolveRoot(filepath.Join(f.base, "server"), "")
	must(t, err)
	store, err := state.Open(ctx, root)
	must(t, err)
	t.Cleanup(func() { store.Close() })
	_, err = store.Register(ctx, transport.KitchenID("delivery"), "delivery")
	must(t, err)
	f.order, err = store.CreateOrder(ctx, "delivery-order", transport.KitchenID("delivery"), f.order.Request)
	must(t, err)
	_, err = f.runtime.Prepare(ctx, f.order, "claude")
	must(t, err)
	controls, err := control.Open(filepath.Join(f.base, "controls"), store, nil)
	must(t, err)
	gateway := deliveryGateway{controls}
	local := recovery.Local{Directory: filepath.Join(f.base, "delivery"), Runtime: f.runtime, Journal: f.journal, Gateway: gateway, Readiness: func(context.Context, state.OrderID) (control.Readiness, error) {
		return control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}, nil
	}, ReconcileAdmission: controls.Reconcile}
	return &deliveryFixture{f, store, controls, local, gateway}
}

func (d *deliveryFixture) upload(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	must(t, d.f.runtime.Flush(ctx, d.f.order.ID))
	req, err := d.f.journal.Request(ctx, false)
	must(t, err)
	server, err := transport.NewServer(filepath.Join(d.f.base, "server-transport"), d.store, nil, time.Minute)
	must(t, err)
	defer server.Close()
	hello, err := d.f.journal.Hello(ctx, 1, nil)
	must(t, err)
	_, session, err := server.Connect(ctx, "delivery", "kitchen", hello)
	must(t, err)
	for _, id := range req.Inventory.Receipts {
		envelope, err := d.f.journal.Envelope(ctx, id)
		must(t, err)
		_, err = server.Enqueue(ctx, d.f.order.Kitchen, envelope)
		must(t, err)
	}
	out, err := server.Sync(ctx, "delivery", session, req)
	must(t, err)
	must(t, d.f.journal.Acknowledge(ctx, out.Uploaded))
	remaining, err := d.f.journal.Request(ctx, true)
	must(t, err)
	if len(remaining.Uploads) != 0 {
		t.Fatal("synchronization did not drain acknowledged evidence")
	}
	_, err = server.Sync(ctx, "delivery", session, remaining)
	must(t, err)
}

func (d *deliveryFixture) start(t *testing.T) {
	t.Helper()
	b := backend{start: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		must(t, o(kr.Observation{ID: "end", At: time.Now().UTC(), Kind: state.TurnEnded, NativeSession: "native-conversation"}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI accepted exact input", NativeSession: "native-conversation"}, nil
	}}
	dispatcher := control.Dispatcher{Runtime: d.f.runtime, Gateway: d.gateway, Readiness: d.local.Readiness}
	result, err := dispatcher.Start(context.Background(), d.f.order.ID, d.f.request, b)
	must(t, err)
	if result.Acceptance != kr.Accepted {
		t.Fatal(result)
	}
	d.upload(t)
}

func (d *deliveryFixture) input(t *testing.T, id, text string, wake bool) transport.Envelope {
	t.Helper()
	e := state.Event{ID: state.EventID(id), At: time.Now().UTC()}
	if wake {
		e.Wake = &state.Wake{Conversation: d.f.order.Conversation, Reason: text}
	} else {
		e.Message = &state.Message{Conversation: d.f.order.Conversation, Author: state.Owner, Text: text}
	}
	entry, err := d.store.Append(context.Background(), d.f.order.ID, e)
	must(t, err)
	envelope := transport.Envelope{ID: "event:" + id, Order: d.f.order.ID, Entry: &entry}
	must(t, d.f.journal.Receive(context.Background(), []transport.Envelope{envelope}, time.Now().UTC()))
	return envelope
}

func (d *deliveryFixture) inspect() recovery.Inspector {
	return recovery.Inspection{Environment: d.f.env, PullRequests: func(context.Context, workspace.Clone, string) ([]state.PullRequestFact, error) { return nil, nil }}.Inspect
}

func TestKitchenDeliveryQueuesWakeThenContinuesNativeConversation(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	before, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	must(t, d.f.runtime.Observe(d.f.order.ID, before.Attempt.ID, kr.Observation{ID: "active", At: time.Now().UTC(), Kind: state.TurnStarted}))
	envelope := d.input(t, "wake", "Review the failed check", true)
	calls := 0
	b := backend{resume: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		calls++
		if l.NativeSession != "native-conversation" || l.Directory != before.Workspace.Directory || l.Task != "Review the failed check" {
			t.Fatal("wake changed native conversation or input")
		}
		must(t, o(kr.Observation{ID: "end", At: time.Now().UTC(), Kind: state.TurnEnded}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI acknowledged intended native conversation", NativeSession: l.NativeSession}, nil
	}}
	if err := d.local.Deliver(ctx, envelope, b); !errors.Is(err, recovery.ErrHeld) || calls != 0 {
		t.Fatal("wake launched during active work")
	}
	must(t, d.f.runtime.Observe(d.f.order.ID, before.Attempt.ID, kr.Observation{ID: "end-again", At: time.Now().UTC(), Kind: state.TurnEnded}))
	d.upload(t)
	must(t, d.local.Reconcile(ctx, d.f.order.ID, d.inspect()))
	must(t, d.local.Deliver(ctx, envelope, b))
	d.upload(t)
	status, err := (recovery.Server{Store: d.store}).View(ctx, d.f.order.ID)
	must(t, err)
	if calls != 1 || len(status.Deliveries) != 1 || status.Deliveries[0].Stage != "submitted" || status.Deliveries[0].ReceivedAt == nil || status.Deliveries[0].SubmittedAt == nil {
		t.Fatalf("delivery lost proof: %+v", status)
	}
	must(t, d.f.journal.Close())
	d.f.journal, err = transport.OpenJournal(filepath.Join(d.f.base, "transport"))
	must(t, err)
	d.local.Journal = d.f.journal
	_ = d.local.Deliver(ctx, envelope, b)
	if calls != 1 {
		t.Fatal("restart repeated submitted input")
	}
}

func TestKitchenDeliveryUncertaintyPreservesSideEffectsAndOwnerChoice(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	envelope := d.input(t, "reply", "Keep the filters inline", false)
	before, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	clone := before.Workspace.Clones[0]
	calls := 0
	b := backend{resume: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		calls++
		must(t, o(kr.Observation{ID: "activity", At: time.Now().UTC(), Kind: kr.Narration, Text: "Pushed the change", NativeSession: l.NativeSession}))
		git(t, clone.Directory, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "ordinary side effect")
		git(t, clone.Directory, "push", "origin", "HEAD:refs/heads/recovery-work")
		return kr.Submission{Acceptance: kr.Unknown, Evidence: "lost CLI acknowledgement after push", NativeSession: l.NativeSession}, errors.New("connection interrupted")
	}}
	if err := d.local.Deliver(ctx, envelope, b); err == nil {
		t.Fatal("unknown submission silently succeeded")
	}
	d.upload(t)
	head := git(t, clone.Directory, "rev-parse", "HEAD")
	if err := d.local.Reconcile(ctx, d.f.order.ID, d.inspect()); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("unknown submission released recovery")
	}
	_ = d.local.Deliver(ctx, envelope, b)
	if calls != 1 || git(t, clone.Directory, "rev-parse", "HEAD") != head {
		t.Fatal("uncertainty replayed git side effects")
	}
	server := recovery.Server{Directory: filepath.Join(d.f.base, "server-recovery"), Store: d.store}
	resent, err := server.Choose(ctx, d.f.order.ID, recovery.Choice{Operation: "owner-resend", Action: "resend", Target: "reply"})
	must(t, err)
	if resent.Entry.Event.ID == envelope.Entry.Event.ID {
		t.Fatal("resend overwrote original uncertainty")
	}
	record, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	if record.NativeSession != before.NativeSession || record.Workspace.Directory != before.Workspace.Directory || record.Phase != kr.Uncertain {
		t.Fatal("owner resend replaced unresolved execution")
	}
	inspection := recovery.Inspection{Environment: d.f.env, PullRequests: func(_ context.Context, c workspace.Clone, actual string) ([]state.PullRequestFact, error) {
		if actual != head || !strings.Contains(git(t, c.Directory, "ls-remote", "--heads", "origin", "recovery-work"), head) {
			t.Fatal("reconciliation missed pushed work")
		}
		return []state.PullRequestFact{{Project: c.Selection.Project, Repository: c.Selection.Repository, Number: 17, Head: head, Branch: "recovery-work", State: "open", Association: state.Provenance{Source: "fake external PR host", ObservedAt: time.Now().UTC()}}}, nil
	}, Session: func(_ context.Context, r kr.Record) (kr.Submission, kr.Phase, error) {
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "Native CLI journal proves exact message acceptance and observed turn end", NativeSession: r.NativeSession}, kr.Quiet, nil
	}}
	must(t, d.local.Reconcile(ctx, d.f.order.ID, inspection.Inspect))
	d.upload(t)
	view, err := d.store.View(ctx, d.f.order.ID)
	must(t, err)
	found := false
	for _, e := range view.Activity {
		if e.Event.Observation != nil && e.Event.Observation.PullRequest != nil && e.Event.Observation.PullRequest.Number == 17 {
			found = true
		}
	}
	if !found {
		t.Fatal("reconnect lost PR side effect evidence")
	}
}

func TestKitchenSafeReplacementPreservesDirectoryAndTranscript(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	envelope := d.input(t, "reply", "Continue with the requested fix", false)
	before, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	b := backend{resume: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		return kr.Submission{Acceptance: kr.NotStarted, Evidence: "Installed CLI cannot resume; no task process started", ResumeUnavailable: true}, errors.New("resume unsupported")
	}}
	_ = d.local.Deliver(ctx, envelope, b)
	d.upload(t)
	server := recovery.Server{Directory: filepath.Join(d.f.base, "server-recovery"), Store: d.store}
	status, err := server.View(ctx, d.f.order.ID)
	must(t, err)
	if len(status.ReplacementOffers) != 1 {
		t.Fatalf("safe unavailable result has no offer: %+v", status)
	}
	queued := d.input(t, "queued", "Also preserve the saved filters", false)
	wake := d.input(t, "queued-wake", "Review the result", true)
	result, err := server.Choose(ctx, d.f.order.ID, recovery.Choice{Operation: "replacement", Action: "replace", Target: status.ReplacementOffers[0].Event.ID})
	must(t, err)
	command := transport.Envelope{ID: "event:" + string(result.Entry.Event.ID), Order: d.f.order.ID, Entry: &result.Entry}
	must(t, d.f.journal.Receive(ctx, []transport.Envelope{command}, time.Now().UTC()))
	must(t, d.local.ApplyChoice(ctx, command))
	must(t, d.f.journal.Close())
	d.f.journal, err = transport.OpenJournal(filepath.Join(d.f.base, "transport"))
	must(t, err)
	d.f.options.Journal = d.f.journal
	d.f.runtime, err = kr.Open(d.f.options)
	must(t, err)
	d.local.Journal, d.local.Runtime = d.f.journal, d.f.runtime
	must(t, d.local.ApplyChoice(ctx, command))
	after, err := d.f.runtime.Prepare(ctx, d.f.order, "claude")
	must(t, err)
	if after.Workspace.Directory != before.Workspace.Directory || after.Conversation == before.Conversation || len(after.Originals) != 1 || after.Originals[0].NativeSession != before.NativeSession || !strings.Contains(after.Task, "owner-chosen replacement") || after.NativeSession != "" || after.Begun {
		t.Fatalf("replacement lost provenance: %+v", after)
	}
	if git(t, after.Workspace.Clones[0].Directory, "rev-parse", "HEAD") != before.Workspace.Clones[0].StartingCommit {
		t.Fatal("replacement changed existing work")
	}
	starts, resumes := 0, 0
	replacementBackend := backend{start: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		starts++
		if l.Directory != before.Workspace.Directory || l.NativeSession != "" || strings.Count(l.Task, "Continue with the requested fix") != 1 {
			t.Fatal("replacement start lost provenance or its pending owner input")
		}
		must(t, o(kr.Observation{ID: "replacement-end", At: time.Now().UTC(), Kind: state.TurnEnded, NativeSession: "replacement-native"}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI accepted replacement context", NativeSession: "replacement-native"}, nil
	}, resume: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		texts := []string{"Also preserve the saved filters", "Review the result"}
		if resumes >= len(texts) || l.Task != texts[resumes] || l.NativeSession != "replacement-native" || l.Directory != before.Workspace.Directory {
			t.Fatalf("pending input reached wrong conversation or repeated: %+v", l)
		}
		resumes++
		must(t, o(kr.Observation{ID: "reply-end", At: time.Now().UTC(), Kind: state.TurnEnded}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI accepted pending input in owner-chosen replacement", NativeSession: l.NativeSession}, nil
	}}
	dispatcher := control.Dispatcher{Runtime: d.f.runtime, Gateway: d.gateway, Readiness: d.local.Readiness}
	_, err = dispatcher.Start(ctx, d.f.order.ID, d.f.request, replacementBackend)
	must(t, err)
	d.upload(t)
	must(t, d.local.Reconcile(ctx, d.f.order.ID, d.inspect()))
	for _, pending := range []transport.Envelope{envelope, queued, wake} {
		must(t, d.local.Deliver(ctx, pending, replacementBackend))
		d.upload(t)
		must(t, d.local.Reconcile(ctx, d.f.order.ID, d.inspect()))
		must(t, d.local.Deliver(ctx, pending, replacementBackend))
	}
	status, err = server.View(ctx, d.f.order.ID)
	must(t, err)
	if starts != 1 || resumes != 2 || len(status.Deliveries) != 3 {
		t.Fatalf("replacement discarded or duplicated queued input: %+v", status)
	}
	for _, delivered := range status.Deliveries {
		if delivered.Stage != "submitted" || delivered.Conversation != before.Conversation || delivered.DestinationConversation != after.Conversation || delivered.ReceivedAt == nil || delivered.SubmittedAt == nil {
			t.Fatalf("replacement delivery lost acceptance provenance: %+v", delivered)
		}
	}
}

func TestKitchenReplacementLaunchReconcilesPendingInputBeforeRetry(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	input := d.input(t, "pending", "Continue with the requested fix", false)
	unsupported := backend{resume: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		return kr.Submission{Acceptance: kr.NotStarted, Evidence: "Native resume unavailable before work", ResumeUnavailable: true}, nil
	}}
	must(t, d.local.Deliver(ctx, input, unsupported))
	d.upload(t)
	server := recovery.Server{Directory: filepath.Join(d.f.base, "owner-recovery"), Store: d.store}
	status, err := server.View(ctx, d.f.order.ID)
	must(t, err)
	choice, err := server.Choose(ctx, d.f.order.ID, recovery.Choice{Operation: "replace", Action: "replace", Target: status.ReplacementOffers[0].Event.ID})
	must(t, err)
	command := transport.Envelope{ID: "event:" + string(choice.Entry.Event.ID), Order: d.f.order.ID, Entry: &choice.Entry}
	must(t, d.f.journal.Receive(ctx, []transport.Envelope{command}, time.Now().UTC()))
	must(t, d.local.ApplyChoice(ctx, command))
	starts := 0
	b := backend{start: func(_ context.Context, l kr.Launch, _ kr.Observer) (kr.Submission, error) {
		starts++
		if strings.Count(l.Task, "Continue with the requested fix") != 1 {
			t.Fatal("pending input was lost or repeated in replacement task")
		}
		return kr.Submission{Acceptance: kr.Unknown, Evidence: "Replacement launch acknowledgement lost", NativeSession: "replacement-native"}, nil
	}, resume: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		t.Fatal("pending input was replayed after replacement launch")
		return kr.Submission{}, nil
	}}
	dispatcher := control.Dispatcher{Runtime: d.f.runtime, Gateway: d.gateway, Readiness: d.local.Readiness}
	_, err = dispatcher.Start(ctx, d.f.order.ID, d.f.request, b)
	must(t, err)
	if err := d.local.Reconcile(ctx, d.f.order.ID, d.inspect()); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("unknown replacement launch did not hold recovery")
	}
	d.upload(t)
	status, err = server.View(ctx, d.f.order.ID)
	must(t, err)
	if status.Deliveries[0].Stage != string(state.SubmissionUncertain) || status.Deliveries[0].DestinationConversation != choice.Conversation.ID || status.Deliveries[0].SubmittedAt != nil {
		t.Fatalf("replacement acknowledgement loss invented submission: %+v", status)
	}
	if err := d.local.Deliver(ctx, input, b); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("uncertain replacement input did not remain held")
	}
	inspection := recovery.Inspection{Environment: d.f.env, PullRequests: func(context.Context, workspace.Clone, string) ([]state.PullRequestFact, error) { return nil, nil }, Session: func(_ context.Context, r kr.Record) (kr.Submission, kr.Phase, error) {
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "Native session proves replacement task acceptance", NativeSession: r.NativeSession}, kr.Quiet, nil
	}}
	must(t, d.local.Reconcile(ctx, d.f.order.ID, inspection.Inspect))
	must(t, d.local.Deliver(ctx, input, b))
	d.upload(t)
	status, err = server.View(ctx, d.f.order.ID)
	must(t, err)
	if starts != 1 || status.Deliveries[0].Stage != string(state.Submitted) || status.Deliveries[0].UncertainAt == nil || status.Deliveries[0].SubmittedAt == nil || status.Deliveries[0].Conversation != d.f.order.Conversation || status.Deliveries[0].DestinationConversation != choice.Conversation.ID {
		t.Fatalf("replacement recovery lost delivery provenance: %+v", status)
	}
}

func TestKitchenReplacementDoesNotReplaySettledOrUncertainInputs(t *testing.T) {
	for _, acceptance := range []kr.Acceptance{kr.Accepted, kr.Unknown} {
		t.Run(string(acceptance), func(t *testing.T) {
			d := deliverySetup(t)
			d.start(t)
			ctx := context.Background()
			prior := d.input(t, "prior", "Keep the existing branch", false)
			b := backend{resume: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
				must(t, o(kr.Observation{ID: "end", At: time.Now().UTC(), Kind: state.TurnEnded}))
				return kr.Submission{Acceptance: acceptance, Evidence: "Retained CLI submission evidence", NativeSession: l.NativeSession}, nil
			}}
			must(t, d.local.Deliver(ctx, prior, b))
			d.upload(t)
			if acceptance == kr.Unknown {
				record, err := d.f.runtime.Read(d.f.order.ID)
				must(t, err)
				must(t, d.f.runtime.Reconcile(d.f.order.ID, record.Attempt.ID, kr.Submission{Acceptance: kr.Accepted, Evidence: "Native session recovered before delivery receipt reconciliation", NativeSession: record.NativeSession}, kr.Quiet, time.Now().UTC()))
				must(t, d.controls.Reconcile(ctx, control.Reconciliation{Order: d.f.order.ID, Invocation: record.Attempt.ID, Status: "quiet", Acceptance: string(kr.Accepted), Evidence: "Recovered native session"}))
			}
			trigger := d.input(t, "trigger", "Continue", false)
			resumeCalls := 0
			unsupported := backend{resume: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
				resumeCalls++
				return kr.Submission{Acceptance: kr.NotStarted, Evidence: "Native resume unavailable before work", ResumeUnavailable: true}, nil
			}}
			err := d.local.Deliver(ctx, trigger, unsupported)
			if acceptance == kr.Unknown {
				if !errors.Is(err, control.ErrHeld) || resumeCalls != 0 {
					t.Fatalf("unresolved delivery bypassed admission: %v, calls %d", err, resumeCalls)
				}
				d.upload(t)
				status, err := (recovery.Server{Store: d.store}).View(ctx, d.f.order.ID)
				must(t, err)
				if len(status.ReplacementOffers) != 0 || status.Deliveries[0].Stage != string(state.SubmissionUncertain) {
					t.Fatalf("uncertainty was replayed or offered replacement: %+v", status)
				}
				if err := d.local.Deliver(ctx, prior, b); !errors.Is(err, recovery.ErrHeld) {
					t.Fatal("unresolved input did not retain its delivery hold")
				}
				return
			}
			must(t, err)
			d.upload(t)
			server := recovery.Server{Directory: filepath.Join(d.f.base, "owner-recovery"), Store: d.store}
			status, err := server.View(ctx, d.f.order.ID)
			must(t, err)
			result, err := server.Choose(ctx, d.f.order.ID, recovery.Choice{Operation: "replace", Action: "replace", Target: status.ReplacementOffers[0].Event.ID})
			must(t, err)
			command := transport.Envelope{ID: "event:" + string(result.Entry.Event.ID), Order: d.f.order.ID, Entry: &result.Entry}
			must(t, d.f.journal.Receive(ctx, []transport.Envelope{command}, time.Now().UTC()))
			must(t, d.local.ApplyChoice(ctx, command))
			neverReplay := backend{start: func(_ context.Context, _ kr.Launch, o kr.Observer) (kr.Submission, error) {
				must(t, o(kr.Observation{ID: "replacement-end", At: time.Now().UTC(), Kind: state.TurnEnded, NativeSession: "replacement-native"}))
				return kr.Submission{Acceptance: kr.Accepted, Evidence: "Replacement context accepted", NativeSession: "replacement-native"}, nil
			}, resume: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
				t.Fatal("replacement replayed an input without a safe pending disposition")
				return kr.Submission{}, nil
			}}
			dispatcher := control.Dispatcher{Runtime: d.f.runtime, Gateway: d.gateway, Readiness: d.local.Readiness}
			_, err = dispatcher.Start(ctx, d.f.order.ID, d.f.request, neverReplay)
			must(t, err)
			err = d.local.Deliver(ctx, prior, neverReplay)
			must(t, err)
		})
	}
}

func TestKitchenOwnerResendWaitsForQuiescenceAndKeepsUnknownHistory(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	envelope := d.input(t, "uncertain-reply", "Use inline filters", false)
	calls := 0
	b := backend{resume: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		calls++
		if calls == 1 {
			return kr.Submission{Acceptance: kr.Unknown, Evidence: "Acknowledgement lost", NativeSession: l.NativeSession}, errors.New("lost response")
		}
		if l.NativeSession != "native-conversation" || l.Task != "Use inline filters" {
			t.Fatal("resend changed native conversation")
		}
		must(t, o(kr.Observation{ID: "end", At: time.Now().UTC(), Kind: state.TurnEnded}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI acknowledged explicit resend", NativeSession: l.NativeSession}, nil
	}}
	_ = d.local.Deliver(ctx, envelope, b)
	d.upload(t)
	server := recovery.Server{Directory: filepath.Join(d.f.base, "owner-recovery"), Store: d.store}
	result, err := server.Choose(ctx, d.f.order.ID, recovery.Choice{Operation: "resend", Action: "resend", Target: envelope.Entry.Event.ID})
	must(t, err)
	entries, err := d.store.Entries(ctx, d.f.order.ID, 0)
	must(t, err)
	var command transport.Envelope
	for _, e := range entries {
		if e.Event.Control != nil && e.Event.Control.Kind == "delivery-resend" {
			entry := e
			command = transport.Envelope{ID: "event:" + string(e.Event.ID), Order: d.f.order.ID, Entry: &entry}
		}
	}
	must(t, d.f.journal.Receive(ctx, []transport.Envelope{command}, time.Now().UTC()))
	if err := d.local.ApplyChoice(ctx, command); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("owner choice bypassed process reconciliation")
	}
	inspection := recovery.Inspection{Environment: d.f.env, PullRequests: func(context.Context, workspace.Clone, string) ([]state.PullRequestFact, error) { return nil, nil }, Session: func(_ context.Context, r kr.Record) (kr.Submission, kr.Phase, error) {
		return kr.Submission{Acceptance: kr.Unknown, Evidence: "Submission still unknown; native journal proves no running turn", NativeSession: r.NativeSession}, kr.Quiet, nil
	}}
	if err := d.local.Reconcile(ctx, d.f.order.ID, inspection.Inspect); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("quiescence manufactured original submission certainty")
	}
	must(t, d.local.ApplyChoice(ctx, command))
	released, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	prior := released.Resends[len(released.Resends)-1].Attempt
	must(t, d.controls.Complete(ctx, control.Outcome{Order: d.f.order.ID, Invocation: prior, Acceptance: "accepted", Evidence: "Delayed acknowledgement for the original input"}))
	must(t, d.controls.Reconcile(ctx, control.Reconciliation{Order: d.f.order.ID, Invocation: prior, Acceptance: "accepted", Status: "active", Evidence: "Delayed pre-interruption process observation"}))
	afterRelease, err := d.controls.Order(ctx, d.f.order.ID)
	must(t, err)
	if afterRelease.Reservation.Status != "quiet" {
		t.Fatal("delayed evidence reopened a released invocation")
	}
	resent := transport.Envelope{ID: "event:" + string(result.Entry.Event.ID), Order: d.f.order.ID, Entry: &result.Entry}
	must(t, d.f.journal.Receive(ctx, []transport.Envelope{resent}, time.Now().UTC()))
	must(t, d.local.Deliver(ctx, resent, b))
	d.upload(t)
	record, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	unknown := false
	for _, a := range record.History {
		if a.Submission.Acceptance == kr.Unknown {
			unknown = true
		}
	}
	if calls != 2 || !unknown || record.NativeSession != "native-conversation" {
		t.Fatal("resend lost original uncertainty or repeated automatically")
	}
}

func TestKitchenMissingDirectoryIsVisibleWithoutReplacement(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	before, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	savedDirectory := filepath.Join(d.f.base, "retained-directory")
	must(t, os.Rename(before.Workspace.Directory, savedDirectory))
	if err := d.local.Reconcile(ctx, d.f.order.ID, d.inspect()); !errors.Is(err, recovery.ErrLocalUnavailable) {
		t.Fatal("missing directory did not hold recovery")
	}
	d.upload(t)
	status, err := (recovery.Server{Store: d.store}).View(ctx, d.f.order.ID)
	must(t, err)
	after, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	if status.LocalState != "unavailable" || len(status.ReplacementOffers) != 0 || after.NativeSession != before.NativeSession || after.Conversation != before.Conversation {
		t.Fatal("local loss was presented as a replacement or successful resume")
	}
	must(t, os.Rename(savedDirectory, before.Workspace.Directory))
	must(t, d.local.Reconcile(ctx, d.f.order.ID, d.inspect()))
	d.upload(t)
	repaired, err := (recovery.Server{Store: d.store}).View(ctx, d.f.order.ID)
	must(t, err)
	if repaired.LocalState != "retained" {
		t.Fatal("successful inspection left local availability stale")
	}
}

func TestKitchenWakeReferencingReplyDoesNotSubmitTwice(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	reply := d.input(t, "reply", "Keep filters inline", false)
	entry, err := d.store.Append(ctx, d.f.order.ID, state.Event{ID: "linked-wake", At: time.Now().UTC(), Wake: &state.Wake{Conversation: d.f.order.Conversation, Reason: "Owner reply", Message: reply.Entry.Event.ID}})
	must(t, err)
	wake := transport.Envelope{ID: "event:linked-wake", Order: d.f.order.ID, Entry: &entry}
	must(t, d.f.journal.Receive(ctx, []transport.Envelope{wake}, time.Now().UTC()))
	calls := 0
	b := backend{resume: func(_ context.Context, l kr.Launch, o kr.Observer) (kr.Submission, error) {
		calls++
		must(t, o(kr.Observation{ID: "end", At: time.Now().UTC(), Kind: state.TurnEnded}))
		return kr.Submission{Acceptance: kr.Accepted, Evidence: "CLI acknowledged reply", NativeSession: l.NativeSession}, nil
	}}
	if err := d.local.Deliver(ctx, wake, b); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("wake passed its referenced pending reply")
	}
	must(t, d.local.Deliver(ctx, reply, b))
	must(t, d.local.Deliver(ctx, wake, b))
	d.upload(t)
	status, err := (recovery.Server{Store: d.store}).View(ctx, d.f.order.ID)
	must(t, err)
	if calls != 1 || len(status.Deliveries) != 2 || status.Deliveries[1].Stage != "submitted" {
		t.Fatal("linked wake duplicated or discarded its reply")
	}
}
