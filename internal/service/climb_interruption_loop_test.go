package service

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kpenfound/agentcore/agent"
	"github.com/kpenfound/osmia/internal/climb"
	"github.com/kpenfound/osmia/internal/execution"
	"github.com/kpenfound/osmia/internal/intake"
	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClimbDiscardsInterruptedRolesAndKeepsPriorBest(t *testing.T) {
	t.Parallel()
	c := newClimbFixtureWith(t, newEvaluatorEngine(100, 103, 101, 90, 80), false, nil, climbLoopSpec)
	defer c.stop(t)
	c.playAttempt(1, map[string]string{"src/first.go": "package src\n"}, "batch reads")
	c.playAttempt(3, map[string]string{"src/third.go": "package src\n"}, "cache records")
	var masons, reviews atomic.Int32
	c.shedFixture.engine.Mu.Lock()
	fallback := c.shedFixture.engine.Turns["*"]
	c.shedFixture.engine.Turns["*"] = func(ctx context.Context, req agent.Request, turn *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		if strings.HasPrefix(req.Name, "climb-mason-2-") {
			masons.Add(1)
			return nil, context.Canceled
		}
		if strings.HasPrefix(req.Name, "reviewer-climb-attempt-3-review") {
			reviews.Add(1)
			return nil, context.Canceled
		}
		return fallback(ctx, req, turn, tools)
	}
	c.shedFixture.engine.Mu.Unlock()
	stream := c.ratified(t)
	c.diagnose(t, stream)
	c.awaitInner(t, stream, climb.InnerAwaitingApproval)
	card, _ := c.card(t)
	_, err := c.c.ApproveClimb(context.Background(), stream, approvalOf(card))
	fixturekit.Must(t, err)
	c.awaitAttempts(t, stream, 3)
	c.awaitClimb(t, stream, climb.InnerConcluding)
	attempts := c.attemptsRecorded(t, stream)
	if len(attempts) != 3 || attempts[0].Outcome != climb.OutcomeKept || attempts[1].Cause != climb.CauseNoCandidate || attempts[2].Cause != climb.CauseRejected {
		t.Fatalf("interruption outcomes: %+v", attempts)
	}
	if masons.Load() != execution.MaxRecoveries || reviews.Load() != execution.MaxRecoveries {
		t.Fatalf("unexpected invocation allowance: mason=%d reviewer=%d", masons.Load(), reviews.Load())
	}
	if !strings.Contains(attempts[1].Reason, "interrupted in a row") || !strings.Contains(attempts[2].ReviewNotes, "without a verdict") {
		t.Fatalf("interruption diagnosis lost: %+v", attempts)
	}
	if tip := c.git(t, "rev-parse", intake.FeatureBranch(stream)); tip != attempts[0].Commit {
		t.Fatalf("discarded attempts changed prior best: %s want %s", tip, attempts[0].Commit)
	}
	for _, n := range []int{2, 3} {
		agent := execution.ClimbMasonAgent
		if n == 3 {
			agent = reviewerAgent(climb.AttemptUnit(n))
		}
		th, err := c.repository().Thread(stream, agent)
		fixturekit.Must(t, err)
		ref := ""
		for _, q := range th.Turns {
			if q.Request.Unit != climb.AttemptUnit(n) {
				continue
			}
			if ref == "" {
				ref = q.Request.Task.Delivery
			}
			if q.Request.Task.Delivery != ref || ref == "" {
				t.Fatal("interruption minted a delivery")
			}
		}
	}
	if attempts[2].Parent != attempts[0].Commit {
		t.Fatalf("discard did not preserve best ancestry: %+v", attempts)
	}
}

func TestClimbAcceptedEffectsWinAtTheInterruptionThreshold(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(climbLoopSpec, `"max_attempts": 3`, `"max_attempts": 1`, 1)
	c := newClimbFixtureWith(t, newEvaluatorEngine(100, 103, 101, 90), false, nil, spec)
	defer c.stop(t)
	c.playAttempt(1, map[string]string{"src/surviving.go": "package src\n"}, "retain accepted effects")
	var masons, reviews atomic.Int32
	engine := c.shedFixture.engine
	engine.Mu.Lock()
	report := engine.Turns["climb-mason-1-1"]
	review := engine.Turns["*"]
	delete(engine.Turns, "climb-mason-1-1")
	engine.Turns["*"] = func(ctx context.Context, req agent.Request, turn *agent.Turn, tools *mcp.ClientSession) (*agent.Result, error) {
		if strings.HasPrefix(req.Name, "climb-mason-1-") {
			if masons.Add(1) < execution.MaxRecoveries {
				return nil, context.Canceled
			}
			result, err := report(ctx, req, turn, tools)
			if err != nil {
				return result, err
			}
			return result, context.Canceled
		}
		if strings.HasPrefix(req.Name, "reviewer-climb-attempt-1-review") {
			if reviews.Add(1) < execution.MaxRecoveries {
				return nil, context.Canceled
			}
			result, err := review(ctx, req, turn, tools)
			if err != nil {
				return result, err
			}
			return result, context.Canceled
		}
		return review(ctx, req, turn, tools)
	}
	engine.Mu.Unlock()
	stream := c.ratified(t)
	c.diagnose(t, stream)
	c.awaitInner(t, stream, climb.InnerAwaitingApproval)
	card, _ := c.card(t)
	_, err := c.c.ApproveClimb(context.Background(), stream, approvalOf(card))
	fixturekit.Must(t, err)
	c.awaitAttempts(t, stream, 1)
	c.awaitClimb(t, stream, climb.InnerConcluding)
	attempts := c.attemptsRecorded(t, stream)
	if len(attempts) != 1 || attempts[0].Outcome != climb.OutcomeKept || masons.Load() != execution.MaxRecoveries || reviews.Load() != execution.MaxRecoveries {
		t.Fatalf("accepted effects lost to interruption bound: %+v, mason=%d reviewer=%d", attempts, masons.Load(), reviews.Load())
	}
	if content := c.git(t, "show", attempts[0].Commit+":src/surviving.go"); content != "package src" {
		t.Fatalf("accepted view was not captured: %q", content)
	}
}
