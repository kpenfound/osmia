package machine

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSpineHasAnExitFromEveryState(t *testing.T) {
	if err := Spine().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateNamesAStateTheManagerCannotLeave(t *testing.T) {
	var table Table
	table.Add("job",
		Row{From: states(None), To: "queued", Who: Owner},
		Row{From: states("queued"), To: "running", Who: Service},
		Row{From: states("running"), To: "ended", Who: Manager},
	)
	table.Terminal("job", "ended")
	err := table.Validate()
	if err == nil || !strings.Contains(err.Error(), "job state queued has no move the manager may take") {
		t.Fatalf("validate = %v", err)
	}
	if strings.Contains(err.Error(), "running") {
		t.Fatalf("running has a manager exit: %v", err)
	}
}

func TestValidateNamesADecisionOptionNoMoveReaches(t *testing.T) {
	table := Spine()
	table.Decide(DecisionSpec{Kind: "broken", Subjects: []Kind{Edge}, Chain: []Answerer{AnswerManager, AnswerOwner}, Options: []Option{
		{Name: "satisfy", Effect: Effect{Move: Satisfied}},
	}})
	err := table.Validate()
	if err == nil || !strings.Contains(err.Error(), "decision broken option satisfy moves its subject to satisfied") {
		t.Fatalf("validate = %v", err)
	}
}

func TestOwnerReservedMovesAreRefusedToTheManager(t *testing.T) {
	table := Spine()
	for _, move := range []struct{ from, to State }{{InShed, Ratified}, {Assembled, Delivered}, {Building, Gone}} {
		if _, err := table.Legal(Workstream, move.from, move.to, Manager); !errors.Is(err, ErrIllegal) {
			t.Fatalf("manager %s to %s = %v", move.from, move.to, err)
		}
		if _, err := table.Legal(Workstream, move.from, move.to, Owner); err != nil {
			t.Fatalf("owner %s to %s = %v", move.from, move.to, err)
		}
	}
}

func TestTheOwnerMayTakeEveryManagerMove(t *testing.T) {
	table := Spine()
	for _, m := range table.Moves() {
		if m.Who != Manager {
			continue
		}
		if _, err := table.Legal(m.Subject, m.From, m.To, Owner); err != nil {
			t.Fatalf("owner refused %s %s to %s: %v", m.Subject, m.From, m.To, err)
		}
	}
}

func TestARefusedMoveNamesTheMovesThatAreOpen(t *testing.T) {
	_, err := Spine().Legal(Workstream, Handed, Delivered, Manager)
	if err == nil || !strings.Contains(err.Error(), "from handed it can move to handed") {
		t.Fatalf("refusal = %v", err)
	}
}

func TestJevPicksNoWrittenOptionAndStandsInOnlyAtItsLevel(t *testing.T) {
	table := Spine()
	ratify, _ := table.Decision(Ratify)
	ratified, _ := ratify.Option("ratify")
	redraft, _ := ratify.Option("redraft")
	if !ratify.May(AnswerJev, ratified) || ratify.May(AnswerJev, redraft) {
		t.Fatal("at the owner threshold Jev ratifies and never writes a redraft note")
	}
	checks, _ := table.Decision(ChecksMissing)
	skip, _ := checks.Option("continue")
	if checks.May(AnswerManager, skip) || !checks.May(AnswerOwner, skip) {
		t.Fatal("only the owner continues without check results")
	}
	plan, _ := table.Decision(PlanRevision)
	if next, ok := plan.Next(AnswerJev); !ok || next != AnswerManager {
		t.Fatalf("after Jev comes %q", next)
	}
	if _, ok := plan.Next(AnswerOwner); ok {
		t.Fatal("nobody answers after the owner")
	}
}

func TestEveryDecisionEndsWithTheOwner(t *testing.T) {
	table := Spine()
	for _, kind := range table.DecisionKinds() {
		spec, _ := table.Decision(kind)
		if !slices.Contains(spec.Chain, AnswerOwner) {
			t.Fatalf("%s never reaches the owner", kind)
		}
	}
}

func TestASubjectWithNothingToMoveItIsStalled(t *testing.T) {
	now := time.Date(2027, 1, 4, 9, 0, 0, 0, time.UTC)
	if !(Liveness{}).Stalled(now) {
		t.Fatal("nothing moves it")
	}
	for name, live := range map[string]Liveness{
		"work":       {Work: 1},
		"decision":   {Decisions: 1},
		"dependency": {Dependency: true},
		"wait":       {Until: now.Add(time.Minute)},
	} {
		if live.Stalled(now) {
			t.Fatalf("%s keeps it live", name)
		}
	}
	if !(Liveness{Until: now.Add(-time.Minute)}).Stalled(now) {
		t.Fatal("an expired wait keeps nothing live")
	}
}
