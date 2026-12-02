package executionjourney

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/servicetest/fixturekit"

	"github.com/kpenfound/agentcore/jev/jevtest"
	"github.com/kpenfound/agentcore/jev/systemone"
	checkrun "github.com/kpenfound/osmia/internal/checks"
	"github.com/kpenfound/osmia/internal/service"
	"github.com/kpenfound/osmia/internal/servicetest/daggerfixture"
	"github.com/kpenfound/osmia/internal/servicetest/journey"
	"github.com/kpenfound/osmia/internal/trace"
)

func TestDaggerFixtureProcess(t *testing.T) { daggerfixture.Process() }

func TestSessionSelectedLinksReachDagger(t *testing.T) {
	t.Setenv("OSMIA_TEST_SELECTED_LINKS_JEV_KEY", "key")
	for _, picks := range []int{0, 2} {
		t.Run(string(rune('0'+picks)), func(t *testing.T) {
			links := []string{fixturekit.SmartPackageA, daggerfixture.TestB}
			cli := daggerfixture.Install(t, daggerfixture.Config{Links: append(slices.Clone(links), daggerfixture.Version)})
			score := .9
			if picks > 0 {
				score = .4
			}
			p := &jevtest.Provider{Results: []jevtest.Result{{Response: systemone.Response{Model: "stub", Answers: map[string]systemone.Answer{"check-0": jevtest.Noul(score), "check-1": jevtest.Noul(score - .1), "check-2": jevtest.Noul(.01)}}}}}
			s, c, _, project, stream, _, _ := newSessionControlsFixture(t, func(opts *journey.Options) {
				opts.JevProvider = p.Factory()
				opts.ReviewChecks = checkrun.DaggerChecks{}
				journey.AppendConfig(t, opts, fmt.Sprintf("\n[jev]\napi_key_env = \"OSMIA_TEST_SELECTED_LINKS_JEV_KEY\"\ntimeout = \"1s\"\ncheck_threshold = 0.5\ncheck_fallback_picks = %d\n", picks))
			})
			run, err := c.SessionCheck(t.Context(), stream)
			fixturekit.Must(t, err)
			if run.Status != checkrun.ChecksPassed || run.Kind != "smart" || !slices.Equal(run.Selection.Links, links) || !slices.Equal(run.Checks, links) || run.Selection.FallbackPicks != picks || len(p.Requests()) != 1 {
				t.Fatalf("run %+v selection %+v", run, run.Selection)
			}
			cli.AssertRun(t, links)
			repo, err := s.Repository(project)
			fixturekit.Must(t, err)
			runs, err := service.SessionCheckRuns(repo, stream)
			fixturekit.Must(t, err)
			docs, err := trace.Read[trace.Document](repo, stream)
			fixturekit.Must(t, err)
			captured := ""
			for _, d := range docs {
				if d.Path == run.OutputPath {
					captured = d.Content
				}
			}
			if len(runs) != 1 || strings.Count(captured, "$ dagger check") != 2 || strings.Count(run.Output, "CHECKS") != 2 || !slices.Equal(run.Command, checkrun.Command(links)) {
				t.Fatalf("runs %d output %s commands %q", len(runs), captured, run.Command)
			}
		})
	}
}
