package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/kitchen/control"
	"github.com/kpenfound/osmia/internal/kitchen/home"
	"github.com/kpenfound/osmia/internal/kitchen/recovery"
	kr "github.com/kpenfound/osmia/internal/kitchen/runtime"
	"github.com/kpenfound/osmia/internal/kitchen/skills"
	"github.com/kpenfound/osmia/internal/kitchen/state"
	"github.com/kpenfound/osmia/internal/kitchen/transport"
	"github.com/kpenfound/osmia/internal/kitchen/workspace"
)

type deliveryCrashInput struct {
	Order    state.Order
	Intent   skills.Intent
	Envelope transport.Envelope
}

func TestKitchenMessageCrashAfterPushReconcilesWithoutReplay(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	envelope := d.input(t, "crash-reply", "Apply the requested change", false)
	data, err := json.Marshal(deliveryCrashInput{d.f.order, d.f.request.Intent, envelope})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(d.f.base, "delivery-crash.json"), data, 0600))
	executable, err := os.Executable()
	must(t, err)
	cmd := exec.Command(executable, "-test.run=^TestKitchenDeliveryCrashLauncher$", "--", "--delivery-crash", d.f.base, supplier(t))
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 24 {
		t.Fatalf("fixture did not reach crash after local push: %v %s", err, output)
	}
	record, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	clone := record.Workspace.Clones[0]
	head := git(t, clone.Directory, "rev-parse", "HEAD")
	if record.Attempt.Submission.Acceptance != kr.Unknown || head == clone.StartingCommit {
		t.Fatal("crash did not retain uncertain invocation and local work")
	}
	if err := d.local.Reconcile(ctx, d.f.order.ID, d.inspect()); !errors.Is(err, recovery.ErrHeld) {
		t.Fatal("restart permitted an unknown launch")
	}
	calls := 0
	b := backend{resume: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		calls++
		return kr.Submission{}, nil
	}}
	_ = d.local.Deliver(ctx, envelope, b)
	d.upload(t)
	view, err := (recovery.Server{Store: d.store}).View(ctx, d.f.order.ID)
	must(t, err)
	if calls != 0 || len(view.Deliveries) != 1 || view.Deliveries[0].Stage != "submission-uncertain" || git(t, clone.Directory, "rev-parse", "HEAD") != head {
		t.Fatal("recovery replayed work or lost uncertainty")
	}
	must(t, d.f.journal.Close())
	d.f.journal, err = transport.OpenJournal(filepath.Join(d.f.base, "transport"))
	must(t, err)
	d.local.Journal = d.f.journal
	pending, err := d.f.journal.Pending(ctx)
	must(t, err)
	if len(pending) != 1 || pending[0].ID != envelope.ID {
		t.Fatal("restart discarded unresolved input")
	}
}

func TestKitchenDeliveryCrashLauncher(t *testing.T) {
	at := slices.Index(os.Args, "--delivery-crash")
	admissionCrash := false
	if at < 0 {
		at = slices.Index(os.Args, "--admission-crash")
		admissionCrash = true
	}
	initialCrash := false
	if at < 0 {
		at = slices.Index(os.Args, "--initial-admission-crash")
		initialCrash = true
		admissionCrash = true
	}
	if at < 0 {
		return
	}
	base, supplierPath := os.Args[at+1], os.Args[at+2]
	data, err := os.ReadFile(filepath.Join(base, "delivery-crash.json"))
	must(t, err)
	var input deliveryCrashInput
	must(t, json.Unmarshal(data, &input))
	env, err := home.Prepare(home.Options{Home: filepath.Join(base, "home"), PersonalHome: filepath.Join(base, "personal"), Launcher: "/bin/true", Environ: []string{"PATH=" + filepath.Join(base, "bin") + ":/usr/local/go/bin:/usr/bin:/bin"}})
	must(t, err)
	manager, err := workspace.Open(filepath.Join(base, "clone-records"), filepath.Join(base, "directories"), env)
	must(t, err)
	consumer, err := skills.Open(filepath.Join(base, "skills-state"), skills.ProcessAdapter{Executable: supplierPath, Arguments: []string{"complete"}}, approved{})
	must(t, err)
	journal, err := transport.OpenJournal(filepath.Join(base, "transport"))
	must(t, err)
	defer journal.Close()
	runtime, err := kr.Open(kr.Options{Directory: filepath.Join(base, "execution-records"), Workspaces: manager, Environment: env, Skills: consumer, Journal: journal})
	must(t, err)
	root, err := config.ResolveRoot(filepath.Join(base, "server"), "")
	must(t, err)
	store, err := state.Open(context.Background(), root)
	must(t, err)
	defer store.Close()
	controls, err := control.Open(filepath.Join(base, "controls"), store, nil)
	must(t, err)
	local := recovery.Local{Directory: filepath.Join(base, "delivery"), Runtime: runtime, Journal: journal, Gateway: deliveryGateway{controls}, Readiness: func(context.Context, state.OrderID) (control.Readiness, error) {
		return control.Readiness{Authenticated: true, Prepared: true, Reconciled: true}, nil
	}, ReconcileAdmission: controls.Reconcile}
	if admissionCrash {
		local.Gateway = crashAdmission{deliveryGateway{controls}}
	}
	record, err := runtime.Read(input.Order.ID)
	must(t, err)
	b := backend{resume: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		clone := record.Workspace.Clones[0]
		git(t, clone.Directory, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "ordinary chef change")
		git(t, clone.Directory, "push", "origin", "HEAD:refs/heads/recovery-crash")
		os.Exit(24)
		return kr.Submission{}, nil
	}}
	if initialCrash {
		dispatcher := control.Dispatcher{Runtime: runtime, Gateway: local.Gateway, Readiness: local.Readiness}
		_, _ = dispatcher.Start(context.Background(), input.Order.ID, skills.Request{Intent: input.Intent, Home: env.Home, Environment: env, Targets: map[string]string{"claude": "fixture-claude", "codex": "fixture-codex"}}, b)
	} else {
		_ = local.Deliver(context.Background(), input.Envelope, b)
	}
	t.Fatal("crash boundary not reached")
}

type lostAdmission struct{ deliveryGateway }

func (g lostAdmission) Admit(ctx context.Context, request control.AdmissionRequest) (control.Admission, error) {
	_, err := g.deliveryGateway.Admit(ctx, request)
	if err != nil {
		return control.Admission{}, err
	}
	return control.Admission{}, errors.New("network lost after durable admission")
}

func TestKitchenLostAdmissionAcknowledgementDoesNotStrandCapacity(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	ctx := context.Background()
	envelope := d.input(t, "reply", "Continue with this change", false)
	d.local.Gateway = lostAdmission{d.gateway}
	calls := 0
	b := backend{resume: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		calls++
		return kr.Submission{}, nil
	}}
	_ = d.local.Deliver(ctx, envelope, b)
	status, err := d.controls.Order(ctx, d.f.order.ID)
	must(t, err)
	if calls != 0 || status.Reservation == nil || status.Reservation.Status != "quiet" || status.Reservation.Acceptance != "not-started" {
		t.Fatalf("pre-backend failure stranded capacity: %+v", status)
	}
}

type crashAdmission struct{ deliveryGateway }

func (g crashAdmission) Admit(ctx context.Context, request control.AdmissionRequest) (control.Admission, error) {
	grant, err := g.deliveryGateway.Admit(ctx, request)
	if err == nil && grant.Allowed {
		os.Exit(25)
	}
	return grant, err
}

func TestKitchenCrashBetweenAdmissionAndInvocationReleasesReservation(t *testing.T) {
	d := deliverySetup(t)
	d.start(t)
	envelope := d.input(t, "admission-reply", "Continue with the fix", false)
	data, err := json.Marshal(deliveryCrashInput{d.f.order, d.f.request.Intent, envelope})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(d.f.base, "delivery-crash.json"), data, 0600))
	executable, err := os.Executable()
	must(t, err)
	cmd := exec.Command(executable, "-test.run=^TestKitchenDeliveryCrashLauncher$", "--", "--admission-crash", d.f.base, supplier(t))
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 25 {
		t.Fatalf("admission boundary not reached: %v %s", err, output)
	}
	must(t, d.local.Reconcile(context.Background(), d.f.order.ID, d.inspect()))
	d.upload(t)
	status, err := d.controls.Order(context.Background(), d.f.order.ID)
	must(t, err)
	view, err := (recovery.Server{Store: d.store}).View(context.Background(), d.f.order.ID)
	must(t, err)
	if status.Reservation == nil || status.Reservation.Status != "quiet" || status.Reservation.Acceptance != "not-started" || len(view.Deliveries) != 1 || view.Deliveries[0].Stage != "proven-not-submitted" {
		t.Fatalf("pre-launch crash stranded admission: %+v %+v", status, view)
	}
}

func TestKitchenInitialAdmissionCrashIsProvenNotStarted(t *testing.T) {
	d := deliverySetup(t)
	data, err := json.Marshal(deliveryCrashInput{Order: d.f.order, Intent: d.f.request.Intent})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(d.f.base, "delivery-crash.json"), data, 0600))
	executable, err := os.Executable()
	must(t, err)
	cmd := exec.Command(executable, "-test.run=^TestKitchenDeliveryCrashLauncher$", "--", "--initial-admission-crash", d.f.base, supplier(t))
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 25 {
		t.Fatalf("initial admission boundary not reached: %v %s", err, output)
	}
	must(t, d.local.Reconcile(context.Background(), d.f.order.ID, d.inspect()))
	record, err := d.f.runtime.Read(d.f.order.ID)
	must(t, err)
	status, err := d.controls.Order(context.Background(), d.f.order.ID)
	must(t, err)
	if record.Begun || record.UnsubmittedAdmission == nil || status.Reservation == nil || status.Reservation.Status != "quiet" || status.Reservation.Acceptance != "not-started" {
		t.Fatalf("initial admission was not reconciled: %+v %+v", record, status)
	}
	d.start(t)
}

func TestKitchenInitialLostAdmissionAcknowledgementRetainsNoStartProof(t *testing.T) {
	d := deliverySetup(t)
	dispatcher := control.Dispatcher{Runtime: d.f.runtime, Gateway: lostAdmission{d.gateway}, Readiness: d.local.Readiness}
	calls := 0
	b := backend{start: func(context.Context, kr.Launch, kr.Observer) (kr.Submission, error) {
		calls++
		return kr.Submission{}, nil
	}}
	_, err := dispatcher.Start(context.Background(), d.f.order.ID, d.f.request, b)
	if err == nil || calls != 0 {
		t.Fatal("lost admission reached backend")
	}
	must(t, d.local.Reconcile(context.Background(), d.f.order.ID, d.inspect()))
	status, err := d.controls.Order(context.Background(), d.f.order.ID)
	must(t, err)
	if status.Reservation == nil || status.Reservation.Status != "quiet" || status.Reservation.Acceptance != "not-started" {
		t.Fatal("lost acknowledgement discarded positive no-start evidence")
	}
	d.start(t)
}
