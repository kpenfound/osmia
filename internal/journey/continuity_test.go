package journey

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kpenfound/agentcore/agent/agenttest"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/fleet"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/sessions"
	"github.com/kpenfound/osmia/internal/turns"
)

func (f *factory) startWorker(slots int, sandbox string, client *http.Client) {
	ctx, stop := context.WithCancel(f.t.Context())
	done := make(chan error, 1)
	w := fleet.Worker{Server: f.url, Name: "workshop", Slots: slots, Sandbox: sandbox, Root: f.t.TempDir(), Sessions: f.agents, HTTP: client, Poll: 50 * time.Millisecond}
	go func() { done <- w.Run(ctx) }()
	f.t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			f.t.Error(err)
		}
	})
}

func limitedFactory(t *testing.T, remote bool, fallback string, sandbox config.Sandbox) *factory {
	t.Helper()
	return newFactory(t, func(c *config.Config) {
		c.Sandbox = sandbox
		if remote {
			c.Capacity.LocalSlots = new(int)
		}
		c.Budget.Retries = 0
		c.Profiles["default"] = config.Profile{Agent: "claude", Fallback: fallback}
		c.Profiles["backup"] = config.Profile{Agent: "codex"}
	})
}

func TestRemoteGitTurnWaitsForTheLastProfilesLimit(t *testing.T) {
	for _, fallback := range []string{"", "backup"} {
		t.Run("fallback="+fallback, func(t *testing.T) {
			f := limitedFactory(t, true, fallback, config.Sandbox{Provider: config.SandboxNone})
			until := time.Now().Add(time.Hour).UTC()
			f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
				if err := os.WriteFile(filepath.Join(req.View, "progress"), []byte(req.Profile.Agent), 0600); err != nil {
					return "", err
				}
				reset := until
				if req.Profile.Fallback != "" {
					reset = until.Add(-time.Minute)
				}
				return "", fmt.Errorf("provider: %w", &turns.Limited{Profile: req.Role.Profile, Why: "quota on " + req.Profile.Agent, Until: reset})
			})
			f.startWorker(1, "none", nil)
			f.handInDirect("limit")
			b := f.eventually("the limited builder to wait", func(b server.Board) bool {
				return len(b.Decisions) > 0 || len(b.Turns) == 1 && !b.Turns[0].NotBefore.IsZero()
			})
			want, count := "default", 1
			if fallback != "" {
				want, count = fallback, 2
			}
			if len(b.Decisions) > 0 || len(b.Turns) != 1 {
				t.Fatalf("expected a queued turn, got %s", f.describe())
			}
			turn := b.Turns[0]
			if turn.State != "queued" || turn.Attempt != 0 || !turn.NotBefore.Equal(until) || turn.Profile != want || !strings.Contains(turn.Error, "profile "+want+" has no capacity: quota") || len(f.agents.turnsOf("implement")) != count {
				t.Errorf("limited turn: %+v", turn)
			}
		})
	}
}

func (f *factory) quietLease(slots, running int) {
	f.t.Helper()
	for range 3 {
		f.ahead.Add(int64(fleet.Lease / 2))
		start := f.now()
		deadline := time.Now().Add(3 * time.Second)
		for {
			clients := f.server.Fleet.Clients()
			if len(clients) != 2 || clients[1].Running != running || clients[1].Slots != slots {
				f.t.Fatalf("busy placements lost: %+v", clients)
			}
			if !clients[1].Seen.Before(start) {
				break
			}
			if time.Now().After(deadline) {
				f.t.Fatalf("no renewal while busy: %+v", clients)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestBusyGitClientsKeepTheirPlacementsUntilFilesAndReportsArrive(t *testing.T) {
	for _, slots := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d slots", slots), func(t *testing.T) {
			f := newFactory(t, func(c *config.Config) { c.Capacity.LocalSlots = new(int) })
			wait := make(chan struct{}, slots)
			release := make(chan struct{})
			defer close(release)
			hold := func() { wait <- struct{}{}; <-release }
			f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
				hold()
				if err := os.WriteFile(filepath.Join(req.View, "resume"), []byte("complete"), 0600); err != nil {
					return "", err
				}
				call(t, req, "done", map[string]string{"summary": "Completed the upload."})
				return "Done.", nil
			})
			f.agents.on("review-unit", func(t *testing.T, req turns.Request) (string, error) {
				hold()
				if data, err := os.ReadFile(filepath.Join(req.View, "resume")); err != nil || string(data) != "complete" {
					t.Errorf("reviewed file: %q, %v", data, err)
				}
				return approveDirect(t, req)
			})
			f.agents.on("manage", manager(map[string][2]string{"final-outcome": {"deliver", "Complete."}}))
			var full atomic.Bool
			client := &http.Client{Transport: clientTransport(func(r *http.Request) (*http.Response, error) {
				if full.Load() && strings.HasSuffix(r.URL.Path, "/claim") {
					t.Error("a full worker asked for more work")
				}
				return http.DefaultTransport.RoundTrip(r)
			})}
			f.startWorker(slots, "none", client)
			for n := range slots {
				f.handInDirect(fmt.Sprintf("busy-%d", n))
			}
			for range 2 {
				for range slots {
					select {
					case <-wait:
					case <-time.After(10 * time.Second):
						t.Fatalf("sessions never filled the client: %s", f.describe())
					}
				}
				full.Store(true)
				f.quietLease(slots, slots)
				full.Store(false)
				for range slots {
					release <- struct{}{}
				}
			}
			f.eventually("delivery after the reviews", func(b server.Board) bool {
				deliveries := 0
				for _, d := range b.Decisions {
					if d.Kind == "deliver" {
						deliveries++
					}
				}
				return deliveries == slots
			})
			for n := range slots {
				if got := git(t, "-C", f.upstream, "show", f.host.pull(n+1).Head+":resume"); got != "complete" {
					t.Errorf("delivered file: %s", got)
				}
			}
		})
	}
}

func TestGitPlacementRecoversFromARegistryLimitAndSessionLimitsCostNoRetry(t *testing.T) {
	for _, remote := range []bool{false, true} {
		for _, fallback := range []string{"", "backup"} {
			t.Run(fmt.Sprintf("remote=%t/fallback=%s", remote, fallback), func(t *testing.T) {
				bin := filepath.Dir(agenttest.Sbx(t, "PWD"))
				cli := agenttest.Session(t, "claude", agenttest.Turn{})
				t.Setenv("PATH", strings.Join([]string{bin, cli.Dir, os.Getenv("PATH")}, string(os.PathListSeparator)))
				marker := filepath.Join(bin, "rate-limit-create")
				if err := os.WriteFile(marker, nil, 0600); err != nil {
					t.Fatal(err)
				}
				sandbox := config.Sandbox{Provider: config.SandboxSbx}
				runner, err := sessions.New(t.TempDir(), sandbox, nil)
				if err != nil {
					t.Fatal(err)
				}
				f := limitedFactory(t, remote, fallback, sandbox)
				f.builders(plan(unitPlan("resume", 1, "resume.txt"), unitPlan("dedupe", 2, "dedupe.txt")))
				f.agents.on("review-unit", approveDirect)
				f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
					if req.Role.Profile == "default" {
						if err := os.WriteFile(marker, nil, 0600); err != nil {
							return "", err
						}
						defer os.Remove(marker)
						_, err := runner.Run(t.Context(), req)
						return "", err
					}
					if err := os.WriteFile(filepath.Join(req.View, "resume"), []byte("complete"), 0600); err != nil {
						return "", err
					}
					call(t, req, "done", map[string]string{"summary": "Resumed."})
					return "Done.", nil
				})
				if remote {
					f.startWorker(1, "sbx", nil)
				}
				f.handInDirect("waiting-for-git")
				f.handIn("draft-without-git")
				f.card("ratify")
				b := f.eventually("a queued builder", func(b server.Board) bool {
					return len(b.Turns) == 1 && b.Turns[0].Type == "implement"
				})
				if b.Turns[0].State != "queued" || b.Turns[0].Attempt != 0 || !b.Turns[0].NotBefore.IsZero() || len(f.agents.turnsOf("implement")) != 0 {
					t.Fatalf("a Git session started without a successful probe: %s", f.describe())
				}
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
				if fallback != "" {
					f.card("deliver")
					ran := f.agents.turnsOf("implement")
					if len(ran) != 2 || ran[1].Turn.Attempt != 1 || ran[1].Role.Profile != fallback {
						t.Fatalf("expected one attempt with fallback, got %d sessions", len(ran))
					}
					return
				}
				b = f.eventually("the registry wait", func(b server.Board) bool {
					return len(b.Turns) == 1 && !b.Turns[0].NotBefore.IsZero()
				})
				turn := b.Turns[0]
				if turn.Attempt != 0 || turn.State != "queued" || !strings.Contains(turn.Error, "pull rate limit") || time.Until(turn.NotBefore) < 14*time.Minute {
					t.Fatalf("expected a wait without retry: %+v", turn)
				}
			})
		}
	}
}

func TestGitFallbackCarriesOnlyBuilderFilesAcrossProfiles(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprintf("remote=%t", remote), func(t *testing.T) {
			f := limitedFactory(t, remote, "backup", config.Sandbox{Provider: config.SandboxNone})
			f.builders("")
			for _, kind := range []string{"implement", "review-unit"} {
				want := "builder"
				if kind == "review-unit" {
					want = "builder and backup"
				}
				var commits string
				f.agents.on(kind, func(t *testing.T, req turns.Request) (string, error) {
					revisions := git(t, "-C", req.View, "show-ref", "--head")
					file := filepath.Join(req.View, "resume")
					if req.Role.Profile == "default" {
						commits = revisions
						text := "builder"
						if kind == "review-unit" {
							text = "reviewer"
						}
						if err := os.WriteFile(file, []byte(text), 0600); err != nil {
							return "", err
						}
						git(t, "-C", req.View, "tag", "private")
						git(t, "-C", req.View, "add", "resume")
						return "", &turns.Limited{Profile: "default", Why: "quota"}
					}
					data, err := os.ReadFile(file)
					if err != nil || string(data) != want || commits != revisions || git(t, "-C", req.View, "diff", "--cached", "--name-only") != "" {
						t.Errorf("%s fallback: file %q (%v), refs %q, want %q", kind, data, err, revisions, commits)
					}
					if req.Turn.Attempt != 1 {
						t.Errorf("fallback spent a retry: attempt %d", req.Turn.Attempt)
					}
					if kind == "review-unit" {
						approveDirect(t, req)
					} else {
						if !remote {
							earlier := f.agents.turnsOf(kind)[0]
							call(t, earlier, "done", map[string]string{"summary": "Late report from the first profile."})
						}
						putFile(t, file, string(data)+" and backup")
						call(t, req, "done", map[string]string{"summary": "Resumed."})
					}
					return "Done.", &turns.Limited{Profile: req.Role.Profile, Why: "quota"}
				})
			}
			if remote {
				f.startWorker(1, "none", nil)
			}
			f.handInDirect("handover")
			f.card("deliver")
			f.checkLandedReport(f.board(), "builder and backup", "Resumed.")
		})
	}
}

func TestFailedViewReturnPreventsFallback(t *testing.T) {
	f := limitedFactory(t, true, "backup", config.Sandbox{Provider: config.SandboxNone})
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		if err := os.Symlink("../outside", filepath.Join(req.View, "bad")); err != nil {
			return "", err
		}
		return "", &turns.Limited{Profile: "default", Why: "quota"}
	})
	f.startWorker(1, "none", nil)
	f.handInDirect("failed-transfer")
	b := f.eventually("a failure visible to the manager", func(b server.Board) bool { return len(b.Decisions) > 0 })
	if b.Decisions[0].Kind != "work-stuck" || !strings.Contains(b.Decisions[0].Detail, "return the view") || len(f.agents.turnsOf("implement")) != 1 {
		t.Fatalf("expected one failed transfer: %s", f.describe())
	}
}

func TestAnUnclaimedGitTurnOnALimitedClientWaitsWithoutSpendingARetry(t *testing.T) {
	for _, fallback := range []string{"", "backup"} {
		t.Run("fallback="+fallback, func(t *testing.T) {
			f := limitedFactory(t, true, fallback, config.Sandbox{Provider: config.SandboxNone})
			client := fleet.ConnectRequest{Name: "workshop", Slots: 1, Sandbox: "sbx", Git: true}
			f.post("/clients/connect", client, http.StatusOK)
			f.handInDirect("reconnect")
			f.eventually("the service to start the builder", func(b server.Board) bool {
				return len(b.Turns) == 1 && b.Turns[0].State == "running"
			})
			client.Git, client.GitLimited = false, true
			f.post("/clients/connect", client, http.StatusOK)
			b := f.eventually("a wait for registry capacity", func(b server.Board) bool {
				return len(b.Decisions) > 0 || len(b.Turns) == 1 && !b.Turns[0].NotBefore.IsZero()
			})
			want := "default"
			if fallback != "" {
				want = fallback
			}
			if len(b.Turns) != 1 || b.Turns[0].State != "queued" || b.Turns[0].Attempt != 0 || b.Turns[0].Profile != want || !strings.Contains(b.Turns[0].Error, "pull rate limit") {
				t.Fatalf("expected a wait on %s: %s", want, f.describe())
			}
		})
	}
}

func TestADisconnectedClientsGitTurnIsRetried(t *testing.T) {
	f := newFactory(t, func(c *config.Config) { c.Capacity.LocalSlots = new(int) })
	f.post("/clients/connect", fleet.ConnectRequest{Name: "departed", Slots: 1, Sandbox: "none", Git: true}, http.StatusOK)
	f.handInDirect("lost")
	offer := f.post("/clients/departed/claim?wait=10s", nil, http.StatusOK)
	f.ahead.Add(int64(fleet.Lease))
	f.eventually("the expired placement to return to the queue", func(b server.Board) bool {
		return len(b.Turns) == 1 && b.Turns[0].State == "queued" && b.Turns[0].Attempt == 1
	})
	f.request(http.MethodPost, "/clients/departed/turns/"+offer["turn"].(string)+"/result", fleet.Outcome{Reply: "late"}, http.StatusConflict)
	f.builders("")
	f.agents.on("review-unit", approveDirect)
	f.startWorker(1, "none", nil)
	f.card("deliver")
	if ran := f.agents.turnsOf("implement"); len(ran) != 1 || ran[0].Turn.Attempt != 2 {
		t.Fatal("the replacement client did not run attempt two")
	}
}

type clientTransport func(*http.Request) (*http.Response, error)

func (send clientTransport) RoundTrip(r *http.Request) (*http.Response, error) { return send(r) }

func TestAClientRecheckingItsSandboxKeepsTheRunningBuilder(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
if [ "$1" = create ] && [ -f "$0.wait" ]; then
  touch "$0.probing"
  while [ -f "$0.wait" ]; do sleep 0.05; done
fi
`
	if err := os.WriteFile(filepath.Join(bin, "sbx"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	f := newFactory(t, func(c *config.Config) { c.Capacity.LocalSlots = new(int) })
	f.builders("")
	f.agents.on("review-unit", approveDirect)
	release := make(chan struct{})
	defer close(release)
	marker := filepath.Join(bin, "sbx.wait")
	f.agents.on("implement", func(t *testing.T, req turns.Request) (string, error) {
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			return "", err
		}
		<-release
		if err := os.WriteFile(filepath.Join(req.View, "resume"), []byte("complete"), 0600); err != nil {
			return "", err
		}
		call(t, req, "done", map[string]string{"summary": "Resumed."})
		return "Done.", nil
	})
	client := &http.Client{Transport: clientTransport(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/claim") {
			if _, err := os.Stat(marker); err == nil {
				return nil, fmt.Errorf("claim connection lost")
			}
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	f.startWorker(2, "sbx", client)
	f.handInDirect("slow-probe")
	f.eventually("the reconnect probe", func(server.Board) bool {
		_, err := os.Stat(filepath.Join(bin, "sbx.probing"))
		return err == nil
	})
	f.quietLease(2, 1)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	release <- struct{}{}
	f.card("deliver")
	if len(f.agents.turnsOf("implement")) != 1 {
		t.Fatal("the reconnect cost the builder its placement")
	}
}
