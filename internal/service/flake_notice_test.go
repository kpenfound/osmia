package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/flakes"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/kpenfound/osmia/internal/servicetest/intakefixture"
	"github.com/kpenfound/osmia/internal/trace"
)

const beforeFlakeNotice = "flake-before-notice"

type flakeNotice struct {
	Transition trace.Transition
	Event      trace.Event
}

func (n flakeNotice) String() string {
	return fmt.Sprintf("%s cause=%s actor=%s/%s unit=%s at=%s event=%s", n.Transition.Subject, n.Transition.Cause, n.Transition.Actor.Kind, n.Transition.Actor.ID, n.Transition.Unit, n.Transition.At.Format("15:04:05.000000"), n.Event.ID)
}

func flakeNotices(repository *trace.Repository, stream config.WorkstreamID) ([]flakeNotice, error) {
	transitions, err := trace.Read[trace.Transition](repository, stream)
	if err != nil {
		return nil, err
	}
	entries, err := repository.Outbox(stream)
	if err != nil {
		return nil, err
	}
	var out []flakeNotice
	for _, tr := range transitions {
		if !strings.HasPrefix(tr.Subject, "flake-notice-") {
			continue
		}
		events := slices.DeleteFunc(slices.Clone(entries), func(e trace.OutboxEntry) bool { return e.TransitionID != tr.ID })
		if len(events) != 1 {
			return nil, fmt.Errorf("notice transition %s carries %d events", tr.ID, len(events))
		}
		out = append(out, flakeNotice{Transition: tr, Event: events[0].Event})
	}
	return out, nil
}

func flakyRuns(repository *trace.Repository, stream config.WorkstreamID) ([]string, error) {
	runs, err := execution.CheckRuns(repository, stream)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range runs {
		if len(r.Flaky) > 0 {
			out = append(out, flakes.RunKey(stream, execution.CheckPath(r.Unit, r.Run)))
		}
	}
	slices.Sort(out)
	return out, nil
}

func checkFlakeNotices(repository *trace.Repository, os ...flakes.Occurrence) error {
	stream := os[0].Source.Workstream
	runs, err := flakyRuns(repository, stream)
	if err != nil {
		return err
	}
	var required []string
	for _, o := range os {
		required = append(required, o.Run)
	}
	slices.Sort(required)
	if !slices.Equal(runs, required) {
		return fmt.Errorf("workstream %s recorded the flaky runs %v, want %v", stream, runs, required)
	}
	notices, err := flakeNotices(repository, stream)
	if err != nil {
		return err
	}
	if len(notices) != len(os) {
		return fmt.Errorf("workstream %s has %d notices, want one for each of %v", stream, len(notices), required)
	}
	for _, o := range os {
		subject := flakeNoticeSubject(o.Run)
		i := slices.IndexFunc(notices, func(n flakeNotice) bool { return n.Transition.Subject == subject })
		if i < 0 {
			return fmt.Errorf("run %s has no notice under %s", o.Run, subject)
		}
		n := notices[i]
		tr := n.Transition
		if tr.ID != subject || tr.Cause != subject || tr.Actor != flakeActor || tr.Workstream != stream || tr.Unit != o.Source.Unit || tr.Revision != 1 || tr.From != "" || tr.To != "sent" || !strings.Contains(tr.Reason, o.RunPath()) {
			return fmt.Errorf("the notice transition of run %s: %+v", o.Run, tr)
		}
		if n.Event.ID != trace.EventID(subject, "flake") || n.Event.Kind != trace.NoticeKind {
			return fmt.Errorf("the notice event of run %s: %+v", o.Run, n.Event)
		}
		for _, other := range os {
			if strings.Contains(n.Event.Body, other.ID) != (other.ID == o.ID) {
				return fmt.Errorf("the notice of run %s names occurrence %s: %s", o.Run, other.ID, n.Event.Body)
			}
		}
	}
	return nil
}

func (l *flakeFixLive) settledNotices(t *testing.T, os ...flakes.Occurrence) []string {
	t.Helper()
	repository := l.repository()
	stream := os[0].Source.Workstream
	for _, o := range os {
		intakefixture.Soon(t, "the notice of "+o.Run+" to be marked", func() bool { return l.current(t, o).Noticed != nil })
	}
	if err := checkFlakeNotices(repository, os...); err != nil {
		t.Fatalf("%v\n%s", err, l.noticeDiagnostics(stream))
	}
	notices, err := flakeNotices(repository, stream)
	fixturekit.Must(t, err)
	var out []string
	for _, n := range notices {
		out = append(out, fmt.Sprintf("%+v", n))
	}
	if l.faults != nil {
		l.faults.note(fmt.Sprintf("test read %d settled notices", len(out)))
	}
	return out
}

func (l *flakeFixLive) noticeDiagnostics(stream config.WorkstreamID) string {
	const limit = 16 << 10
	repository := l.repository()
	var b strings.Builder
	section := func(name string, items []string, err error) {
		fmt.Fprintf(&b, "%s (%d, error %v):\n", name, len(items), err)
		for _, item := range items {
			fmt.Fprintf(&b, "  %s\n", item)
		}
	}
	runs, err := flakyRuns(repository, stream)
	section("flaky runs", runs, err)
	recorded, err := execution.CheckRuns(repository, stream)
	var checked []string
	for _, r := range recorded {
		checked = append(checked, fmt.Sprintf("%s run=%d status=%s candidate=%s base=%s report=%d operation=%s error=%q", r.Unit, r.Run, r.Status, r.Candidate, r.Base, r.Report, r.Operation, r.Error))
	}
	section("check runs", checked, err)
	occurrences, err := flakeStoreOf(repository).Occurrences()
	var items []string
	for _, o := range occurrences {
		noticed := "no"
		if o.Noticed != nil {
			noticed = o.Noticed.At.Format("15:04:05.000000")
		}
		items = append(items, fmt.Sprintf("%s run=%s source=%+v decision=%s/%s noticed=%s announced=%+v surfaced=%+v moot=%+v", o.ID, o.Run, o.Source, o.Decision.State, o.Decision.Workstream, noticed, o.Announced, o.Surfaced, o.Moot))
	}
	section("occurrences", items, err)
	notices, err := flakeNotices(repository, stream)
	items = nil
	for _, n := range notices {
		items = append(items, n.String())
	}
	section("notices", items, err)
	transitions, err := trace.Read[trace.Transition](repository, stream)
	items = nil
	for _, tr := range transitions {
		if strings.HasPrefix(tr.Subject, "flake-decision-") {
			items = append(items, fmt.Sprintf("%s to=%s actor=%s at=%s", tr.Subject, tr.To, tr.Actor.ID, tr.At.Format("15:04:05.000000")))
		}
	}
	section("decision entries", items, err)
	items = nil
	for _, tr := range transitions {
		if tr.Unit != "" && !strings.HasPrefix(tr.Subject, "flake-") {
			items = append(items, fmt.Sprintf("%s %s->%s actor=%s cause=%s reason=%s", tr.ID, tr.From, tr.To, tr.Actor.ID, tr.Cause, tr.Reason))
		}
	}
	section("unit transitions", items, err)
	if l.faults != nil {
		order := l.faults.order()
		dropped := max(0, len(order)-60)
		section(fmt.Sprintf("recorder steps, %d earlier omitted", dropped), order[dropped:], nil)
	}
	if b.Len() > limit {
		return b.String()[:limit] + "\n[truncated]"
	}
	return b.String()
}

func TestFlakeNoticeOfAJoinedRunSettlesOnEitherSideOfItsMarks(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"marks before the notice", "notice before the marks"} {
		for _, how := range []string{"write succeeds", "service restarts"} {
			t.Run(order+"/"+how, func(t *testing.T) {
				t.Parallel()
				l := startFlakeFixLive(t, "flake-notice-"+strings.ReplaceAll(order+how, " ", "-"), flakyOutcome(flakyTraceTest))
				first := l.occurrence(t, l.stream, resumeRun)
				l.awaitNoticeOf(t, l.stream, first.ID)
				want := expectedFlakeFixWorkstream(l.repository().Project(), l.group, 0)
				l.decide(t, l.stream, "open", openInput(first.ID, ""))
				l.awaitEntry(t, first)
				first = l.current(t, first)
				if err := checkFlakeNotices(l.repository(), first); err != nil {
					t.Fatalf("%v\n%s", err, l.noticeDiagnostics(l.stream))
				}

				id := flakes.OccurrenceID(flakes.RunKey(l.stream, execution.CheckPath("extra", 1)), l.group)
				held := beforeFlakeNotice
				if order == "notice before the marks" {
					held = "flake-announce-origin " + id
				}
				faults := l.failing(func(name string) bool { return name == held })
				joined := l.awaitState(t, l.occurrence(t, l.stream, recordUnitFlakyRun(t, l.repository(), l.stream, "extra", 1, flakyTraceOther)), flakes.Joined)
				if joined.ID != id {
					t.Fatalf("occurrence %s, want %s", joined.ID, id)
				}
				marked := func() bool {
					o := l.current(t, joined)
					return o.IsAnnounced(flakes.DestinationOrigin) && len(o.Surfaced) == 1
				}
				noticed := func() bool { return l.current(t, joined).Noticed != nil }
				reached, withheld := marked, noticed
				if order == "notice before the marks" {
					reached, withheld = noticed, marked
				}
				intakefixture.Soon(t, "the earlier of the notice and the marks", reached)
				for range 2 {
					l.pass(t)
				}
				if !reached() || withheld() || faults.attempts(held) == 0 {
					t.Fatalf("the order was not held at %s:\n%s", held, l.noticeDiagnostics(l.stream))
				}
				expected, entries := []flakes.Occurrence{first}, 1
				if order == "notice before the marks" {
					expected, entries = append(expected, joined), 0
				}
				notices, err := flakeNotices(l.repository(), l.stream)
				fixturekit.Must(t, err)
				var subjects, wantSubjects []string
				for _, n := range notices {
					subjects = append(subjects, n.Transition.Subject)
				}
				for _, o := range expected {
					wantSubjects = append(wantSubjects, flakeNoticeSubject(o.Run))
				}
				slices.Sort(subjects)
				slices.Sort(wantSubjects)
				if !slices.Equal(subjects, wantSubjects) || len(l.entries(t, joined)) != entries || len(flakeSurfacings(t, l.repository(), want)) != 1 {
					t.Fatalf("while held at %s, notices %v, want %v, with %d decision entries, want %d:\n%s", held, subjects, wantSubjects, len(l.entries(t, joined)), entries, l.noticeDiagnostics(l.stream))
				}

				if how == "write succeeds" {
					faults.set(nil)
				} else {
					l.restart(t)
				}
				intakefixture.Soon(t, "both the notice and the marks", func() bool { return marked() && noticed() })
				l.settledFootprint(t, want, first, joined)
				for _, o := range []flakes.Occurrence{first, joined} {
					if got := l.entries(t, o); len(got) != 1 {
						t.Fatalf("occurrence %s has %d entries", o.ID, len(got))
					}
				}
				if n := len(flakeSurfacings(t, l.repository(), want)); n != 1 {
					t.Fatalf("%d surfacings to %s", n, want)
				}
			})
		}
	}
}

func TestFlakeNoticesRefuseAnUnattributedNotice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, stream, repository := newFlakeFixture(t, "flake-notice-unattributed", flakyOutcome(flakyTraceTest))
	runChecks(t, f.s, repository, stream)
	passFlakes(t, f, repository)
	first := flakeOccurrences(t, repository)[0]
	fixturekit.Must(t, checkFlakeNotices(repository, first))

	recorder := flakeRecorderOf(f, repository)
	repeat := flakeNoticeSubject(first.Run)
	fixturekit.Must(t, recorder.post(ctx, stream, first.Source.Unit, repeat, repeat, "again", "again "+first.ID))
	fixturekit.Must(t, checkFlakeNotices(repository, first))

	path := recordUnitFlakyRun(t, repository, stream, "extra", 1, flakyTraceOther)
	if err := checkFlakeNotices(repository, first); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("a flaky run without its notice: %v", err)
	}
	passFlakes(t, f, repository)
	second := flakeOccurrences(t, repository)[1]
	fixturekit.Must(t, checkFlakeNotices(repository, first, second))
	if err := checkFlakeNotices(repository, first); err == nil {
		t.Fatal("a required run was left out of the checked set")
	}

	other := flakeNoticeSubject(flakes.RunKey(stream, execution.CheckPath("unrecorded", 1)))
	fixturekit.Must(t, recorder.post(ctx, stream, "unrecorded", other, other, "no run recorded this", "no run recorded this"))
	if err := checkFlakeNotices(repository, first, second); err == nil || !strings.Contains(err.Error(), "3 notices") {
		t.Fatalf("a notice no run recorded: %v", err)
	}
}
