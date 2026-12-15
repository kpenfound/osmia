package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/kpenfound/osmia/internal/core"
	"github.com/kpenfound/osmia/internal/server"
	"github.com/kpenfound/osmia/internal/store"
)

func TestAFreshServiceServesAValidOpenAPIDocumentOfEveryRoute(t *testing.T) {
	url := freshService(t, server.Options{})
	served, header := get(t, url+server.Prefix+"/openapi.json", http.StatusOK)
	if got := header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	again, _ := get(t, url+server.Prefix+"/openapi.json", http.StatusOK)
	if !bytes.Equal(served, again) {
		t.Error("two requests to one service return different documents")
	}
	built, err := server.BuildOpenAPI(server.Routes)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(served, built) {
		t.Error("the served document differs from the one built from server.Routes")
	}

	var meta jsonschema.Schema
	if err := json.Unmarshal(readFile(t, "testdata/openapi-3.1-schema.json"), &meta); err != nil {
		t.Fatal(err)
	}
	resolved, err := meta.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := resolved.Validate(decode(t, served)); err != nil {
		t.Errorf("the served document is not a valid OpenAPI 3.1 document: %v", err)
	}

	var doc struct {
		OpenAPI string `json:"openapi"`
		Info    struct{ Version string }
		Paths   map[string]map[string]json.RawMessage
	}
	if err := json.Unmarshal(served, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.1.") || doc.Info.Version != "v1" {
		t.Errorf("the document states openapi %q and info.version %q, want 3.1.x and v1", doc.OpenAPI, doc.Info.Version)
	}
	routes := map[string]bool{}
	for _, route := range server.Routes {
		routes[route.Method+" "+server.Prefix+strings.ReplaceAll(route.Path, "...}", "}")] = true
	}
	operations := map[string]bool{}
	for path, item := range doc.Paths {
		for method := range item {
			operations[strings.ToUpper(method)+" "+path] = true
		}
	}
	for op := range operations {
		if !routes[op] {
			t.Errorf("the document describes %s, which the service does not route", op)
		}
	}
	for route := range routes {
		if !operations[route] {
			t.Errorf("the document does not describe %s", route)
		}
	}
	if !operations["GET /v1/openapi.json"] {
		t.Error("the document does not describe itself")
	}
}

func TestAFreshServicesBoardMatchesTheDocumentsBoardSchema(t *testing.T) {
	url := freshService(t, server.Options{})
	served, _ := get(t, url+server.Prefix+"/openapi.json", http.StatusOK)
	schema := responseSchema(t, served, "/v1/board", "get", "200")
	body, _ := get(t, url+server.Prefix+"/board", http.StatusOK)
	board := decode(t, body).(map[string]any)
	if err := schema.Validate(board); err != nil {
		t.Errorf("a fresh service's board %s does not match the document's board schema: %v", body, err)
	}
	for _, list := range []string{"subjects", "decisions", "turns", "operations"} {
		board[list] = nil
	}
	if err := schema.Validate(board); err != nil {
		t.Errorf("the document's board schema refuses null subjects, decisions, turns and operations: %v", err)
	}
}

func TestAFailingDocumentSourceAnswersInternalWithNoPartialDocument(t *testing.T) {
	for _, cause := range []error{
		errors.New("GET /v1/broken: the operation has no success response"),
		fmt.Errorf("GET /v1/broken: the build ran out of time: %w", context.DeadlineExceeded),
		fmt.Errorf("GET /v1/broken: the type is not found: %w", store.ErrNotFound),
		fmt.Errorf("GET /v1/broken: two routes conflict: %w", store.ErrConflict),
		&core.Refused{Reason: "GET /v1/broken: the contract is refused"},
	} {
		t.Run(cause.Error(), func(t *testing.T) {
			url := freshService(t, server.Options{OpenAPI: func() ([]byte, error) {
				return []byte(`{"openapi":"3.1.0","paths":{`), cause
			}})
			body, header := get(t, url+server.Prefix+"/openapi.json", http.StatusInternalServerError)
			if got := header.Get("Content-Type"); got != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", got)
			}
			var reply server.ErrorReply
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&reply); err != nil || decoder.More() {
				t.Fatalf("the reply %s is not one error envelope: %v", body, err)
			}
			if reply.Error.Code != "internal" || !strings.Contains(reply.Error.Message, cause.Error()) {
				t.Errorf("the reply is %+v, want code internal carrying the build error", reply.Error)
			}
			if strings.Contains(string(body), "openapi") {
				t.Errorf("the reply holds part of the document: %s", body)
			}
		})
	}
}

func freshService(t *testing.T, o server.Options) string {
	t.Helper()
	o.Root = t.TempDir()
	o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := server.New(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		web.Close()
		srv.Close()
	})
	return web.URL
}

func get(t *testing.T, url string, want int) ([]byte, http.Header) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("GET %s = %d, want %d: %s", url, resp.StatusCode, want, body)
	}
	return body, resp.Header
}

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func decode(t *testing.T, data []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func responseSchema(t *testing.T, document []byte, path, method, status string) *jsonschema.Resolved {
	t.Helper()
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Content map[string]struct{ Schema json.RawMessage }
			}
		}
		Components struct{ Schemas map[string]json.RawMessage }
	}
	if err := json.Unmarshal(document, &doc); err != nil {
		t.Fatal(err)
	}
	schema := doc.Paths[path][method].Responses[status].Content["application/json"].Schema
	if schema == nil {
		t.Fatalf("the document has no application/json schema for %s %s %s", method, path, status)
	}
	return resolveSchema(t, doc.Components.Schemas, schema)
}

func resolveSchema(t *testing.T, components map[string]json.RawMessage, schema json.RawMessage) *jsonschema.Resolved {
	t.Helper()
	defs, err := json.Marshal(components)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(`{"$defs":`+string(defs)+`,"allOf":[`+string(schema)+`]}`, "#/components/schemas/", "#/$defs/")
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		t.Fatal(err)
	}
	resolved, err := s.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func TestTheFlakeContractRequiresOnlyTheDeletionCutoffAndAlwaysReturnsAnArray(t *testing.T) {
	url := freshService(t, server.Options{})
	served, _ := get(t, url+server.Prefix+"/openapi.json", http.StatusOK)
	const path = "/v1/projects/{id}/flakes"
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name, In string
				Required bool
			}
		}
	}
	if err := json.Unmarshal(served, &doc); err != nil {
		t.Fatal(err)
	}
	var required []string
	for method, op := range doc.Paths[path] {
		for _, param := range op.Parameters {
			if param.In == "query" && param.Required {
				required = append(required, method+" "+param.Name)
			}
		}
	}
	if len(required) != 1 || required[0] != "delete before" {
		t.Errorf("required flake query parameters: %v", required)
	}
	page := responseSchema(t, served, path, "get", "200")
	if err := page.Validate(map[string]any{"flakes": []any{}}); err != nil {
		t.Errorf("empty page rejected: %v", err)
	}
	if page.Validate(map[string]any{"flakes": nil}) == nil {
		t.Error("flake page permits null instead of an array")
	}
}
