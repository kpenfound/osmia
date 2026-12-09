package server_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/kpenfound/osmia/internal/server"
)

func TestEveryRouteBuildsIntoOneOperationOfTheDocument(t *testing.T) {
	out, err := server.BuildOpenAPI(server.Routes)
	if err != nil {
		t.Fatalf("the routes' contracts do not build into a document: %v", err)
	}
	again, err := server.BuildOpenAPI(server.Routes)
	if err != nil || !bytes.Equal(out, again) {
		t.Fatalf("a second build differs: %v", err)
	}
	var doc struct {
		Info  struct{ Version string }
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
			Summary     string
		}
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Info.Version != "v1" {
		t.Errorf("info.version = %q, want v1", doc.Info.Version)
	}
	count := 0
	for _, item := range doc.Paths {
		count += len(item)
	}
	if count != len(server.Routes) {
		t.Errorf("the document has %d operations for %d routes", count, len(server.Routes))
	}
	for _, route := range server.Routes {
		path := server.Prefix + strings.ReplaceAll(route.Path, "...}", "}")
		op, ok := doc.Paths[path][strings.ToLower(route.Method)]
		if !ok {
			t.Errorf("%s %s has no operation at %s", route.Method, route.Path, path)
			continue
		}
		if op.OperationID != route.ID || op.Summary != route.Summary {
			t.Errorf("%s %s is described as %q %q, want %q %q", route.Method, route.Path, op.OperationID, op.Summary, route.ID, route.Summary)
		}
	}
}

func TestBuildingNamesTheRouteWhoseContractIsIncomplete(t *testing.T) {
	index := slices.IndexFunc(server.Routes, func(r server.Route) bool { return r.Path == "/decisions/{id}/answer" })
	cases := []struct {
		name  string
		spoil func(routes []server.Route) []server.Route
		want  string
	}{
		{"no success response", func(routes []server.Route) []server.Route {
			routes[index].Responses = nil
			return routes
		}, "POST /v1/decisions/{id}/answer: the operation has no success response"},
		{"a repeated method and path", func(routes []server.Route) []server.Route {
			repeat := routes[index]
			repeat.ID = "answerAgain"
			return append(routes, repeat)
		}, "POST /v1/decisions/{id}/answer: repeats the method and path"},
		{"a repeated identifier", func(routes []server.Route) []server.Route {
			repeat := routes[index]
			repeat.Path = "/decisions/{id}/answer-again"
			return append(routes, repeat)
		}, `POST /v1/decisions/{id}/answer-again: repeats the identifier "answerDecision"`},
		{"an undescribed path parameter", func(routes []server.Route) []server.Route {
			routes[index].PathParams = nil
			return routes
		}, `POST /v1/decisions/{id}/answer: path parameter "id" is not described`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out, err := server.BuildOpenAPI(c.spoil(slices.Clone(server.Routes)))
			if err == nil || !strings.Contains(err.Error(), c.want) || out != nil {
				t.Errorf("building gave %d bytes and error %v, want no document and an error containing %q", len(out), err, c.want)
			}
		})
	}
}

func TestTheErrorEnvelopeMatchesTheDocumentsSharedErrorResponse(t *testing.T) {
	out, err := server.BuildOpenAPI(server.Routes)
	if err != nil {
		t.Fatal(err)
	}
	type ref struct {
		Ref string `json:"$ref"`
	}
	var doc struct {
		Paths      map[string]map[string]struct{ Responses map[string]ref }
		Components struct {
			Schemas   map[string]json.RawMessage
			Responses map[string]struct {
				Content map[string]struct{ Schema json.RawMessage }
			}
		}
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	defaults := map[string]bool{}
	for path, item := range doc.Paths {
		for method, op := range item {
			if op.Responses["default"].Ref == "" {
				t.Errorf("%s %s has no default response that references a shared component", method, path)
			}
			defaults[op.Responses["default"].Ref] = true
		}
	}
	if len(defaults) != 1 {
		t.Fatalf("the operations' default responses reference %v, want one shared response", defaults)
	}
	var name string
	for r := range defaults {
		name, _ = strings.CutPrefix(r, "#/components/responses/")
	}
	shared := doc.Components.Responses[name].Content["application/json"].Schema
	if shared == nil {
		t.Fatalf("the shared default response %q has no application/json schema", name)
	}
	defs, err := json.Marshal(doc.Components.Schemas)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(`{"$defs":`+string(defs)+`,"allOf":[`+string(shared)+`]}`, "#/components/schemas/", "#/$defs/")
	var schema jsonschema.Schema
	if err := json.Unmarshal([]byte(text), &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	validate := func(reply server.ErrorReply) error {
		data, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return resolved.Validate(v)
	}
	for _, c := range server.ErrorCodes {
		if err := validate(server.ErrorReply{Error: server.APIError{Code: server.ErrorCode(c.Code), Message: "why"}}); err != nil {
			t.Errorf("an error reply with code %s does not match the shared error response: %v", c.Code, err)
		}
	}
	if validate(server.ErrorReply{Error: server.APIError{Code: "teapot", Message: "why"}}) == nil {
		t.Error("the shared error response accepts a code the service never sends")
	}
}
