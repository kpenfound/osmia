package lifecycle_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/lifecycle"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func diagnoseLifecycleCleanup(t *testing.T, f *journey.ProductionDesignFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lines := make(chan string, 1)
	go func() {
		defer close(lines)
		log := func(label string, value any, err error) {
			encoded, marshalErr := json.Marshal(value)
			if len(encoded) > 24000 {
				encoded = append(encoded[:24000], []byte(" [truncated]")...)
			}
			select {
			case lines <- fmt.Sprintf("cleanup diagnostic %s: %s error=%v marshal=%v", label, encoded, err, marshalErr):
			case <-ctx.Done():
			}
		}
		state, diagnostics := f.S.Store.Snapshot()
		log("runtime", state, nil)
		log("runtime diagnostics", diagnostics, nil)
		log("clock and engine starts", []any{f.Clock.Now(), f.Runs()}, nil)
		log("activity", service.InspectForTest(f.S.Core()).ActivityView(), nil)
		inspect := func(repo *trace.Repository, stream config.WorkstreamID) {
			label := string(repo.Project()) + "/" + string(stream)
			states, err := repo.WorkflowStates(stream)
			log(label+" workflow", states, err)
			threads, err := repo.Threads(stream)
			log(label+" thread read", len(threads), err)
			for _, th := range threads {
				log(label+" thread", []any{th.Identity, th.Session, th.Status, th.Active, th.Epoch}, nil)
				for _, turn := range th.Turns {
					turn.Request.Prompt, turn.Request.SystemPrompt, turn.Request.Context = "", "", ""
					log(label+" turn", turn, nil)
				}
			}
			ops, err := repo.Operations(stream)
			log(label+" operation read", len(ops), err)
			for _, op := range ops {
				if op.Acknowledged {
					log(label+" acknowledged operation", []any{op.Operation, op.Result, op.Acknowledged}, nil)
				} else {
					log(label+" unsettled operation", op, nil)
				}
			}
			deliveries, err := repo.TaskDeliveries(stream)
			log(label+" delivery read", len(deliveries), err)
			for _, delivery := range deliveries {
				log(label+" delivery", []any{delivery.Reference, delivery.Task, delivery.Assessment, delivery.ObservedAt, delivery.Request.Header}, nil)
			}
			questions, err := repo.Questions(stream)
			log(label+" questions", questions, err)
			base, err := repo.WorkstreamBase(stream)
			log(label+" base", base, err)
			cleanup := &lifecycle.WorkspaceCleanup{Cfg: f.S.About(repo), Repository: repo}
			busy, manager, err := cleanup.Busy(stream)
			log(label+" busy", []any{busy, manager}, err)
			pending, err := cleanup.Pending(stream)
			log(label+" pending", pending, err)
			for _, dir := range append([]string{"units", "branches", "drifts", lifecycle.ReviewInputsDirectory}, lifecycle.TurnDirectories...) {
				path := filepath.Join(f.S.Current().Root.String(), dir, string(repo.Project()), string(stream))
				_, err := os.Stat(path)
				log(label+" workspace "+dir, err == nil, err)
			}
		}
		for _, project := range []config.ProjectID{f.Project, f.Project2} {
			repo, err := f.S.Repository(project)
			if err != nil {
				log("repository", project, err)
				continue
			}
			streams, err := repo.Workstreams()
			log("streams", streams, err)
			for _, stream := range streams {
				inspect(repo, stream)
			}
		}
		repo, err := f.S.Repository(f.Project2)
		if err == nil {
			target, host, _, release, err := f.S.ManagerRepository(ctx, repo, f.Stream2)
			if err == nil {
				defer release()
				inspect(target, host)
				inbox, err := target.Inbox()
				log("shared inbox", inbox, err)
			} else {
				log("shared manager", host, err)
			}
		}
	}()
	for size := 0; size < 256000; {
		select {
		case line, ok := <-lines:
			if !ok {
				return
			}
			if len(line) > 256000-size {
				t.Log("cleanup diagnostics reached output bound")
				return
			}
			t.Log(line)
			size += len(line)
		case <-ctx.Done():
			t.Logf("cleanup diagnostics stopped: %v", ctx.Err())
			return
		}
	}
	t.Log("cleanup diagnostics reached output bound")
}
