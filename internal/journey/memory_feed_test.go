package journey

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	hearsay "github.com/kpenfound/hearsay/client"
	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/turns"
)

func TestStalledProjectMemoryLeavesTimeToFinish(test *testing.T) {
	memory := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		io.Copy(io.Discard, request.Body)
		<-request.Context().Done()
	}))
	test.Cleanup(memory.Close)
	const credential = "JOURNEY_MEMORY_TOKEN"
	test.Setenv(credential, "fixture")
	factory := newFactory(test, func(cfg *config.Config) {
		cfg.Hearsay = config.Hearsay{URL: memory.URL, TokenEnv: credential, Source: "osmia-work"}
		cfg.Profiles["default"] = config.Profile{Agent: "claude", Timeout: config.Duration(2 * time.Second)}
		cfg.Budget.Retries = 0
	})
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		got := call(test, request, "search", map[string]string{"query": "uploads"})
		if got != "Refused: project memory did not answer; work from the documents you were given" {
			test.Errorf("stalled memory: %q", got)
		}
		call(test, request, "finish", map[string]string{"outcome": "insufficient-evidence", "reason": "Missing upload policy"})
		return "", nil
	})
	events := factory.activated(factory.initiative("Reliability"), "insufficient-evidence")
	if len(events) != 3 || events[1].Body.Event != "unavailable" || events[1].Body.Input != "memory" ||
		!strings.Contains(events[1].Summary, "search") || !strings.Contains(events[1].Summary, "did not answer") {
		test.Fatalf("expected unavailable memory search in activity: %+v", events)
	}
}

func TestAdvocateMemoryReadsShowInActivityWithoutTheirContents(test *testing.T) {
	const token = "private-journey-token"
	const answer = `{"records":["private upload policy"]}`
	const refusal = "private scope denied"
	memory := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/v1/search" {
			fmt.Fprint(writer, answer)
			return
		}
		writer.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(writer, `{"error":%q}`, refusal)
	}))
	test.Cleanup(memory.Close)
	const credential = "JOURNEY_MEMORY_TOKEN"
	test.Setenv(credential, token)
	factory := newFactory(test, func(cfg *config.Config) {
		cfg.Hearsay = config.Hearsay{URL: memory.URL, TokenEnv: credential, Source: "osmia-work"}
	})
	factory.agents.on("initiative", func(test *testing.T, request turns.Request) (string, error) {
		query := map[string]string{"query": "uploads"}
		if got := call(test, request, "search", query); got != answer {
			test.Errorf("memory search: %q", got)
		}
		if got := call(test, request, hearsay.CallGetBundle, map[string]string{}); got != "Refused: project memory answered: "+refusal+"; work from the documents you were given" {
			test.Errorf("memory refusal: %q", got)
		}
		memory.Close()
		if got := call(test, request, "search", query); got != "Refused: project memory did not answer; work from the documents you were given" {
			test.Errorf("unreachable memory: %q", got)
		}
		test.Setenv(credential, "")
		if got := call(test, request, "search", query); got != "Refused: project memory is not available: its credential is not set" {
			test.Errorf("missing credential: %q", got)
		}
		call(test, request, "finish", map[string]string{"outcome": "insufficient-evidence", "reason": "No recent observations"})
		return "", nil
	})
	id := factory.initiative("Reliability")
	events := factory.activated(id, "insufficient-evidence")
	feed := string(factory.request(http.MethodGet, "/initiatives/"+id+"/activity", nil, http.StatusOK))
	for _, private := range []string{token, credential, "private upload policy", refusal} {
		if strings.Contains(feed, private) {
			test.Fatal("activity exposed private memory data")
		}
	}
	want := []struct{ kind, name, detail string }{
		{"input", "search", fmt.Sprintf("%d bytes", len(answer))},
		{"unavailable", hearsay.CallGetBundle, "refused"},
		{"unavailable", "search", "did not answer"},
		{"unavailable", "search", "credential is not set"},
	}
	if len(events) != len(want)+2 {
		test.Fatalf("expected one event per memory call between start and end: %+v", events)
	}
	for index, read := range want {
		entry := events[index+1]
		if entry.Body.Activation != events[0].Body.Activation || entry.Body.Input != "memory" || entry.Body.Event != read.kind ||
			!strings.Contains(entry.Summary, read.name) || !strings.Contains(entry.Summary, read.detail) {
			test.Errorf("expected memory event %+v, got %+v", read, entry)
		}
	}
}
