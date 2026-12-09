package journey

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kpenfound/osmia/internal/config"
	"github.com/kpenfound/osmia/internal/pulls"
	"github.com/kpenfound/osmia/internal/server"
)

func TestMalformedRequestBodiesAreRefusedWithTheDecodersMessageForAnUnnamedStructOfTheirFields(t *testing.T) {
	f := &factory{t: t, root: filepath.Join(t.TempDir(), "root"), agents: &agents{t: t, scripts: map[string]script{}}, host: &host{pulls: map[int]*pulls.PullRequest{}}, checks: &checks{}, evaluator: &scoreFile{}}
	f.start(config.Default())

	var message struct {
		Text string `json:"text"`
	}
	var revise struct {
		Reason  string `json:"reason"`
		Charter bool   `json:"charter,omitempty"`
	}
	var design struct {
		Project string `json:"project"`
	}
	var start struct {
		Revision int `json:"revision"`
	}
	var connect struct {
		Name  string `json:"name"`
		Slots int    `json:"slots"`
	}
	var tool struct {
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	routes := []struct {
		path   string
		into   any
		bodies []string
	}{
		{"/workgroups/g_1/message", &message, []string{`{"text":42}`}},
		{"/design/s_1/message", &message, []string{`{"text":42}`}},
		{"/workstreams/w_1/revise", &revise, []string{`{"reason":42}`, `{"reason":"r","charter":"yes"}`}},
		{"/design", &design, []string{`{"project":42}`}},
		{"/design/s_1/start", &start, []string{`{"revision":"1"}`, `{"revision":1.5}`}},
		{"/clients/connect", &connect, []string{`{"name":42}`, `{"name":"box","slots":"2"}`}},
		{"/clients/c_1/turns/t_1/tool", &tool, []string{`{"name":42}`}},
	}
	for _, route := range routes {
		for _, body := range append(route.bodies, `42`, `[]`, `"text"`) {
			decoder := json.NewDecoder(strings.NewReader(body))
			decoder.DisallowUnknownFields()
			problem := decoder.Decode(route.into)
			if problem == nil {
				t.Fatalf("%s decodes into %T", body, route.into)
			}
			var want bytes.Buffer
			json.NewEncoder(&want).Encode(map[string]map[string]string{"error": {"code": "malformed_input", "message": "the request body is not the expected JSON: " + problem.Error()}})

			resp, err := http.Post(f.url+server.Prefix+route.path, "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Content-Type") != "application/json" || !bytes.Equal(got, want.Bytes()) {
				t.Errorf("POST %s with %s = %d %q:\n%s\nwant 400 application/json:\n%s", route.path, body, resp.StatusCode, resp.Header.Get("Content-Type"), got, want.Bytes())
			}
		}
	}
}
