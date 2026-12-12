package journey

import (
	"net/http"
	"slices"
	"testing"

	"github.com/kpenfound/osmia/internal/flow"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestProjectReferencesPreferIDsToNames(test *testing.T) {
	for _, scenario := range []struct {
		name, ref string
		idFirst   bool
	}{
		{"name registered first", "p_shop", false},
		{"ID registered first", "p_shop", true},
		{"name only", "shop", false},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			factory := newFactory(test, nil)
			repo := flow.ProjectData{Upstream: "acme/widgets", Clone: factory.clone, BaseBranch: "main"}
			projects := []server.ProjectRequest{
				{ID: "p_other", Name: "p_shop", ProjectData: repo},
				{ID: "p_shop", Name: "shop", ProjectData: repo},
			}
			projects[0].TelemetryServices = []string{"other"}
			if scenario.idFirst {
				slices.Reverse(projects)
			}
			for _, project := range projects {
				factory.post("/projects", project, http.StatusCreated)
			}

			settings := server.ProjectSettings{Checks: provider, CI: provider, TelemetryServices: []string{"checkout"}}
			factory.request(http.MethodPatch, "/projects/"+scenario.ref, settings, http.StatusOK)
			board := factory.board()
			shop, _ := subject(board, "project", "shop")
			other, _ := subject(board, "project", "p_shop")
			if data := projectData(test, shop); !slices.Equal(data.TelemetryServices, settings.TelemetryServices) || data.Checks != provider || data.CI != provider {
				test.Errorf("shop settings: %+v", data)
			}
			if data := projectData(test, other); !slices.Equal(data.TelemetryServices, []string{"other"}) || data.Checks != flow.AgentChecks || data.CI != flow.NoCI {
				test.Errorf("other project's settings changed: %+v", data)
			}

			factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
				call(test, request, "list_work", nil)
				call(test, request, "read_suggestions", nil)
				call(test, request, "propose", map[string]any{
					"title": "Retry checkout", "problem": "Timeouts cancel orders", "work": "Retry timed out requests",
					"why_now": "Growing traffic", "goal": "Reliable checkout", "documents": []string{"README"},
				})
				return "", nil
			})
			initiative := factory.post("/initiatives", map[string]string{"project": scenario.ref, "name": "Reliability", "concern": "Checkout", "interval": "1h"}, http.StatusCreated)
			if initiative["project"] != "p_shop" {
				test.Errorf("initiative project: %v, want p_shop", initiative["project"])
			}
			queue := factory.eventually("the advocate's proposal", func(board server.Board) bool { return len(board.Queue) == 1 }).Queue
			if !slices.Equal(queue[0].Projects, []string{"p_shop"}) {
				test.Errorf("want a proposal for p_shop alone, got %+v", queue)
			}
		})
	}
}
