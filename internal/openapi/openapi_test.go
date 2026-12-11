package openapi_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/kpenfound/osmia/internal/openapi"
)

type level string

func (l level) MarshalText() ([]byte, error) { return []byte(l), nil }

type Base struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
}

type Extra struct {
	Note string `json:"note"`
}

type Item struct {
	Base
	*Extra
	Name     string            `json:"name"`
	Label    string            `json:"label,omitempty"`
	Level    level             `json:"level"`
	Data     json.RawMessage   `json:"data"`
	Schema   any               `json:"schema"`
	Bytes    []byte            `json:"bytes"`
	Tags     []string          `json:"tags"`
	Kept     []string          `json:"kept,omitempty"`
	Counts   map[string]int    `json:"counts"`
	Slots    *int              `json:"slots,omitempty"`
	Parent   *Item             `json:"parent"`
	Wait     time.Time         `json:"wait,omitzero"`
	Inner    struct{ A int }   `json:"inner"`
	Levels   map[level]float64 `json:"levels,omitempty"`
	Count    int64             `json:"count,string"`
	Hidden   string            `json:"-"`
	Untagged bool
	_        int
}

type Reply struct {
	Items []Item `json:"items"`
}

type AddItem struct {
	Name     string          `json:"name"`
	Upstream string          `json:"upstream"`
	Input    json.RawMessage `json:"input"`
	Options  *Option         `json:"options,omitempty"`
	Extra
}

type Option struct {
	Fast bool `json:"fast"`
}

type Event struct {
	AsOf time.Time `json:"as_of"`
}

type failureCode string

type failureDetail struct {
	Code    failureCode `json:"code"`
	Message string      `json:"message"`
}

type failureReply struct {
	Error failureDetail `json:"error"`
}

var failure = openapi.Failure{
	Type: reflect.TypeFor[failureReply](),
	Code: reflect.TypeFor[failureCode](),
	Codes: []openapi.ErrorCode{
		{Code: "malformed_input", Status: 400}, {Code: "not_found", Status: 404}, {Code: "refused", Status: 409},
		{Code: "conflict", Status: 409}, {Code: "internal", Status: 500}, {Code: "unavailable", Status: 503},
	},
}

func ops() []openapi.Operation {
	return []openapi.Operation{
		{
			Method: "GET", Path: "/v1/items/{scope}", Summary: "List items", ID: "listItems",
			PathParams: []openapi.PathParam{{Name: "scope", Description: "The scope."}},
			Query: []openapi.QueryParam{
				{Name: "limit", Type: "integer", Description: "1 to 200; any other value gives 200.", Default: 200, Minimum: ptr(1.0), Maximum: ptr(200.0)},
				{Name: "kind", Description: "Filters to one kind."},
			},
			Responses: map[int]openapi.Response{200: {Description: "The items.", ContentType: "application/json", Type: reflect.TypeFor[Reply]()}},
		},
		{
			Method: "POST", Path: "/v1/items", Summary: "Add an item", ID: "addItem",
			Request:   &openapi.Request{ContentType: "application/json", Type: reflect.TypeFor[AddItem](), Required: []string{"name", "upstream"}, MaxBytes: 4 << 20},
			Responses: map[int]openapi.Response{201: {Description: "Added.", ContentType: "application/json", Type: reflect.TypeFor[*Item]()}, 204: {Description: "Nothing to add."}},
		},
		{
			Method: "GET", Path: "/v1/documents/{scope}/{path...}", Summary: "Read a document", ID: "readDocument",
			PathParams: []openapi.PathParam{{Name: "scope", Description: "The scope."}, {Name: "path", Description: "The document's path."}},
			Responses:  map[int]openapi.Response{200: {Description: "The body.", ContentType: "text/plain", Type: reflect.TypeFor[string]()}},
		},
		{
			Method: "PUT", Path: "/v1/views/{id}", Summary: "Return a view", ID: "returnView",
			PathParams: []openapi.PathParam{{Name: "id", Description: "The view."}},
			Request:    &openapi.Request{ContentType: "application/gzip", Type: reflect.TypeFor[[]byte](), Description: "The view as an archive."},
			Responses:  map[int]openapi.Response{204: {Description: "Returned."}},
		},
		{
			Method: "POST", Path: "/v1/transcribe", Summary: "Transcribe a clip", ID: "transcribe",
			Request:   &openapi.Request{ContentType: "audio/*", Type: reflect.TypeFor[[]byte](), Description: "One audio clip.", MaxBytes: 25 << 20},
			Responses: map[int]openapi.Response{200: {Description: "The text.", ContentType: "application/json", Type: reflect.TypeFor[map[string]string]()}},
		},
		{
			Method: "GET", Path: "/v1/events", Summary: "Follow changes", ID: "follow",
			Responses: map[int]openapi.Response{200: {Description: "The stream.", ContentType: "text/event-stream", Type: reflect.TypeFor[[]byte](), Events: []openapi.Event{{Name: "board", Description: "The board changed.", Data: reflect.TypeFor[Event]()}}}},
		},
	}
}

func ptr[T any](v T) *T { return &v }

const itemValue = `{"id":"a","created":"2026-01-01T00:00:00Z","name":"n","level":"high","data":null,"schema":null,"bytes":null,"tags":null,"counts":null,"parent":null,"inner":{"A":1},"count":"3","Untagged":false}`

func build(t *testing.T, operations []openapi.Operation) map[string]any {
	t.Helper()
	out, err := openapi.Build("v1", failure, operations)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("the document is not JSON: %v", err)
	}
	return doc
}

func at(t *testing.T, v any, path ...string) any {
	t.Helper()
	for i, key := range path {
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%s is not an object", strings.Join(path[:i], "."))
		}
		if v, ok = m[key]; !ok {
			t.Fatalf("%s is missing", strings.Join(path[:i+1], "."))
		}
	}
	return v
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func names(t *testing.T, v any) []string {
	t.Helper()
	var out []string
	switch v := v.(type) {
	case map[string]any:
		for k := range v {
			out = append(out, k)
		}
	case []any:
		for _, e := range v {
			out = append(out, e.(string))
		}
	case nil:
	default:
		t.Fatalf("%v is neither an object nor a list", v)
	}
	slices.Sort(out)
	return out
}

func resolve(t *testing.T, doc map[string]any, object any, kind string) (string, map[string]any) {
	t.Helper()
	m, _ := object.(map[string]any)
	ref, ok := m["$ref"].(string)
	if !ok {
		t.Fatalf("%s is not a reference", jsonOf(t, object))
	}
	name, ok := strings.CutPrefix(ref, "#/components/"+kind+"/")
	if !ok || name == "" {
		t.Fatalf("reference %q is not to components/%s", ref, kind)
	}
	target, ok := at(t, doc, "components", kind, name).(map[string]any)
	if !ok {
		t.Fatalf("components/%s/%s is not an object", kind, name)
	}
	return name, target
}

func component(t *testing.T, doc map[string]any, schema any) map[string]any {
	t.Helper()
	_, target := resolve(t, doc, schema, "schemas")
	return target
}

func inline(t *testing.T, doc map[string]any, schema any) map[string]any {
	t.Helper()
	if m, ok := schema.(map[string]any); ok && m["$ref"] == nil {
		return m
	}
	return component(t, doc, schema)
}

var errorCodes = []string{"conflict", "internal", "malformed_input", "not_found", "refused", "unavailable"}

func statesSize(description any, bytes int) bool {
	text, _ := description.(string)
	mib := regexp.MustCompile(`\b` + strconv.Itoa(bytes>>20) + ` ?MiB\b`)
	exact := regexp.MustCompile(`\b` + strconv.Itoa(bytes) + ` ?bytes\b`)
	return mib.MatchString(text) || exact.MatchString(text)
}

func isBinary(schema any) bool {
	m, _ := schema.(map[string]any)
	return m["format"] == "binary" || m["contentMediaType"] != nil
}

func parameter(t *testing.T, op any, in, name string) map[string]any {
	t.Helper()
	params, _ := at(t, op, "parameters").([]any)
	var found map[string]any
	for _, p := range params {
		p := p.(map[string]any)
		if p["in"] == in && p["name"] == name {
			if found != nil {
				t.Fatalf("%s parameter %q is described twice", in, name)
			}
			found = p
		}
	}
	if found == nil {
		t.Fatalf("%s parameter %q is missing from %s", in, name, jsonOf(t, params))
	}
	return found
}

func parameterNames(t *testing.T, op any) []string {
	t.Helper()
	params, _ := at(t, op, "parameters").([]any)
	var out []string
	for _, p := range params {
		p := p.(map[string]any)
		out = append(out, p["in"].(string)+" "+p["name"].(string))
	}
	slices.Sort(out)
	return out
}

func validator(t *testing.T, doc map[string]any, schema any) *jsonschema.Resolved {
	t.Helper()
	root := map[string]any{"$defs": at(t, doc, "components", "schemas"), "allOf": []any{schema}}
	text := strings.ReplaceAll(jsonOf(t, root), "#/components/schemas/", "#/$defs/")
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		t.Fatalf("schema %s: %v", text, err)
	}
	r, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("schema %s: %v", text, err)
	}
	return r
}

func accepts(t *testing.T, r *jsonschema.Resolved, value string) bool {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(value), &v); err != nil {
		t.Fatalf("%s: %v", value, err)
	}
	return r.Validate(v) == nil
}

type valueCase struct {
	name    string
	accepts []string
	rejects []string
}

func checkValues(t *testing.T, doc map[string]any, schemas map[string]any, cases []valueCase) {
	t.Helper()
	for _, c := range cases {
		r := validator(t, doc, schemas[c.name])
		for _, v := range c.accepts {
			if !accepts(t, r, v) {
				t.Errorf("%s %s rejects %s", c.name, jsonOf(t, schemas[c.name]), v)
			}
		}
		for _, v := range c.rejects {
			if accepts(t, r, v) {
				t.Errorf("%s %s accepts %s", c.name, jsonOf(t, schemas[c.name]), v)
			}
		}
	}
}

func TestBuildDescribesEachOperationOnceWithItsContract(t *testing.T) {
	doc := build(t, ops())
	if doc["openapi"] != "3.1.0" || at(t, doc, "info", "version") != "v1" {
		t.Fatalf("openapi %v, info %v", doc["openapi"], doc["info"])
	}
	var routes []string
	for path, item := range at(t, doc, "paths").(map[string]any) {
		for method := range item.(map[string]any) {
			routes = append(routes, method+" "+path)
		}
	}
	slices.Sort(routes)
	want := []string{"get /v1/documents/{scope}/{path}", "get /v1/events", "get /v1/items/{scope}", "post /v1/items", "post /v1/transcribe", "put /v1/views/{id}"}
	if !slices.Equal(routes, want) {
		t.Fatalf("routes = %v, want %v", routes, want)
	}
	list := at(t, doc, "paths", "/v1/items/{scope}", "get").(map[string]any)
	if list["operationId"] != "listItems" || list["summary"] != "List items" {
		t.Fatalf("operation = %v", list)
	}
	if got, want := parameterNames(t, list), []string{"path scope", "query kind", "query limit"}; !slices.Equal(got, want) {
		t.Fatalf("parameters = %v, want %v", got, want)
	}
	scope := parameter(t, list, "path", "scope")
	if scope["description"] != "The scope." || scope["required"] != true {
		t.Fatalf("scope = %s", jsonOf(t, scope))
	}
	limit := parameter(t, list, "query", "limit")
	kind := parameter(t, list, "query", "kind")
	if limit["description"] != "1 to 200; any other value gives 200." || kind["description"] != "Filters to one kind." || limit["required"] == true || kind["required"] == true {
		t.Fatalf("limit = %s, kind = %s", jsonOf(t, limit), jsonOf(t, kind))
	}
	if got := at(t, limit, "schema", "default"); got != 200.0 {
		t.Fatalf("limit default = %v", got)
	}
	checkValues(t, doc, map[string]any{"limit": limit["schema"], "kind": kind["schema"]}, []valueCase{
		{"limit", []string{`1`, `200`}, []string{`0`, `201`, `1.5`, `"1"`}},
		{"kind", []string{`"a"`}, []string{`1`}},
	})
	add := at(t, doc, "paths", "/v1/items", "post", "responses").(map[string]any)
	if got := names(t, at(t, add, "201", "content")); !slices.Equal(got, []string{"application/json"}) {
		t.Fatalf("201 content types = %v", got)
	}
	added := component(t, doc, at(t, add, "201", "content", "application/json", "schema"))
	if !slices.Contains(names(t, added["properties"]), "parent") || !slices.Contains(names(t, added["required"]), "name") {
		t.Fatalf("201 schema = %s", jsonOf(t, added))
	}
	checkValues(t, doc, map[string]any{"201": added}, []valueCase{
		{"201", []string{itemValue}, []string{`{}`, `"x"`}},
	})
	if at(t, add, "204", "description") != "Nothing to add." {
		t.Fatalf("204 = %s", jsonOf(t, add["204"]))
	}
	if _, ok := add["204"].(map[string]any)["content"]; ok {
		t.Fatalf("204 carries a body: %s", jsonOf(t, add["204"]))
	}
}

func TestSchemasFollowEncodingJSON(t *testing.T) {
	doc := build(t, ops())
	reply := component(t, doc, at(t, doc, "paths", "/v1/items/{scope}", "get", "responses", "200", "content", "application/json", "schema"))
	item := component(t, doc, at(t, reply, "properties", "items", "items"))
	properties := item["properties"].(map[string]any)
	wantNames := []string{"Untagged", "bytes", "count", "counts", "created", "data", "id", "inner", "kept", "label", "level", "levels", "name", "note", "parent", "schema", "slots", "tags", "wait"}
	if got := names(t, properties); !slices.Equal(got, wantNames) {
		t.Fatalf("properties = %v, want %v", got, wantNames)
	}
	wantRequired := []string{"Untagged", "bytes", "count", "counts", "created", "data", "id", "inner", "level", "name", "parent", "schema", "tags"}
	if got := names(t, item["required"]); !slices.Equal(got, wantRequired) {
		t.Fatalf("required = %v, want %v", got, wantRequired)
	}
	item1 := itemValue
	checkValues(t, doc, properties, []valueCase{
		{"created", []string{`"2026-01-01T00:00:00Z"`}, []string{`null`, `1`}},
		{"wait", []string{`"2026-01-01T00:00:00Z"`}, []string{`null`}},
		{"level", []string{`"high"`}, []string{`null`, `1`}},
		{"data", []string{`null`, `1`, `"x"`, `[1]`, `{"a":true}`}, nil},
		{"schema", []string{`null`, `1`, `"x"`, `[1]`, `{"a":true}`}, nil},
		{"bytes", []string{`null`, `"aGk="`}, []string{`[1]`, `1`}},
		{"tags", []string{`null`, `[]`, `["a"]`}, []string{`[1]`, `"a"`}},
		{"kept", []string{`[]`, `["a"]`}, []string{`null`}},
		{"counts", []string{`null`, `{}`, `{"a":1}`}, []string{`{"a":"b"}`, `[]`}},
		{"slots", []string{`3`}, []string{`null`, `"3"`}},
		{"parent", []string{`null`, item1}, []string{`"x"`, `{}`}},
		{"inner", []string{`{"A":1}`}, []string{`null`, `{}`}},
		{"levels", []string{`{"high":1.5}`}, []string{`null`, `{"high":"x"}`}},
		{"count", []string{`"3"`}, []string{`3`, `null`}},
		{"note", []string{`"x"`}, []string{`null`}},
	})
	for name, want := range map[string]string{"created": `"format":"date-time"`, "wait": `"format":"date-time"`, "bytes": `"contentEncoding":"base64"`} {
		if got := jsonOf(t, properties[name]); !strings.Contains(got, want) {
			t.Errorf("%s = %s, want it to carry %s", name, got, want)
		}
	}
	checkValues(t, doc, map[string]any{"Reply": reply}, []valueCase{
		{"Reply", []string{`{"items":null}`, `{"items":[]}`, `{"items":[` + item1 + `]}`}, []string{`{}`, `{"items":[null]}`, `{"items":[{}]}`}},
	})
}

func TestRequestSchemasAreComponentsThatRejectUnknownFieldsAndRequireOnlyTheNamedFields(t *testing.T) {
	doc := build(t, ops())
	body := at(t, doc, "paths", "/v1/items", "post", "requestBody").(map[string]any)
	if !statesSize(body["description"], 4<<20) || body["required"] != true {
		t.Fatalf("request body = %s", jsonOf(t, body))
	}
	schema := at(t, body, "content", "application/json", "schema")
	input := component(t, doc, schema)
	if got, want := names(t, input["properties"]), []string{"input", "name", "note", "options", "upstream"}; !slices.Equal(got, want) {
		t.Fatalf("properties = %v, want %v", got, want)
	}
	if got, want := names(t, input["required"]), []string{"name", "upstream"}; !slices.Equal(got, want) {
		t.Fatalf("required = %v, want %v", got, want)
	}
	checkValues(t, doc, map[string]any{"body": schema}, []valueCase{{
		"body",
		[]string{`{"name":"a","upstream":"b"}`, `{"name":"a","upstream":"b","input":[1],"note":"n","options":{"fast":true}}`},
		[]string{`{"name":"a"}`, `{"upstream":"b"}`, `{"name":"a","upstream":"b","bogus":1}`, `{"name":"a","upstream":"b","options":{"fast":true,"bogus":1}}`},
	}})

	shared := func(id string, required ...string) openapi.Operation {
		return openapi.Operation{
			Method: "POST", Path: "/v1/" + id, ID: id,
			Request:   &openapi.Request{ContentType: "application/json", Type: reflect.TypeFor[*AddItem](), Required: required},
			Responses: map[int]openapi.Response{204: {}},
		}
	}
	doc = build(t, []openapi.Operation{shared("strict", "name", "upstream"), shared("loose", "name"), shared("open")})
	for _, c := range []struct {
		id      string
		accepts []string
		rejects []string
	}{
		{"strict", []string{`{"name":"a","upstream":"b"}`}, []string{`{"name":"a"}`, `{"name":"a","upstream":"b","bogus":1}`}},
		{"loose", []string{`{"name":"a"}`}, []string{`{}`, `{"name":"a","bogus":1}`}},
		{"open", []string{`{}`}, []string{`{"bogus":1}`}},
	} {
		schema := at(t, doc, "paths", "/v1/"+c.id, "post", "requestBody", "content", "application/json", "schema")
		component(t, doc, schema)
		checkValues(t, doc, map[string]any{c.id: schema}, []valueCase{{c.id, c.accepts, c.rejects}})
	}

	operations := ops()
	operations[1].Request.Required = []string{"nmae"}
	if _, err := openapi.Build("v1", failure, operations); err == nil || !strings.Contains(err.Error(), `POST /v1/items`) || !strings.Contains(err.Error(), `"nmae"`) {
		t.Fatalf("build with an unknown required field = %v", err)
	}
}

func TestAWildcardIsANamedParameterThatMayContainSlashes(t *testing.T) {
	doc := build(t, ops())
	op := at(t, doc, "paths", "/v1/documents/{scope}/{path}", "get")
	if got, want := parameterNames(t, op), []string{"path path", "path scope"}; !slices.Equal(got, want) {
		t.Fatalf("parameters = %v, want %v", got, want)
	}
	path := parameter(t, op, "path", "path")
	description, _ := path["description"].(string)
	if !strings.Contains(description, "The document's path.") || !strings.Contains(strings.ToLower(description), "slash") || path["required"] != true {
		t.Fatalf("path parameter = %s", jsonOf(t, path))
	}
	checkValues(t, doc, map[string]any{"path": path["schema"]}, []valueCase{
		{"path", []string{`"a"`, `"a/b/c.md"`}, []string{`1`, `null`}},
	})
}

func TestEveryOperationDefaultsToTheSharedErrorEnvelope(t *testing.T) {
	doc := build(t, ops())
	references := map[string]any{}
	var sharedName string
	var envelope map[string]any
	for path, item := range at(t, doc, "paths").(map[string]any) {
		for method, op := range item.(map[string]any) {
			response := at(t, op, "responses", "default")
			if m, _ := response.(map[string]any); m["$ref"] != nil {
				_, response = resolve(t, doc, response, "responses")
			}
			reference := at(t, response, "content", "application/json", "schema")
			name, target := resolve(t, doc, reference, "schemas")
			if sharedName != "" && name != sharedName {
				t.Fatalf("%s %s default references components/schemas/%s, other operations reference %s", method, path, name, sharedName)
			}
			sharedName, envelope = name, target
			references[method+" "+path] = reference
		}
	}
	detail := inline(t, doc, at(t, envelope, "properties", "error"))
	codes := at(t, inline(t, doc, at(t, detail, "properties", "code")), "enum")
	if got := names(t, codes); !slices.Equal(got, errorCodes) {
		t.Fatalf("codes = %v, want %v", got, errorCodes)
	}
	if description, _ := envelope["description"].(string); !strings.Contains(description, "malformed_input 400, not_found 404, refused 409, conflict 409, internal 500, unavailable 503") {
		t.Errorf("description %q does not pair the codes with their statuses", description)
	}
	if got, want := names(t, at(t, detail, "required")), []string{"code", "message"}; !slices.Equal(got, want) {
		t.Fatalf("required = %v, want %v", got, want)
	}
	var envelopes []string
	for _, code := range errorCodes {
		envelopes = append(envelopes, `{"error":{"code":"`+code+`","message":"m"}}`)
	}
	var cases []valueCase
	for operation := range references {
		cases = append(cases, valueCase{
			operation,
			append(envelopes, `{"error":{"code":"unavailable","message":""}}`),
			[]string{`{}`, `null`, `{"error":{"code":"teapot","message":"m"}}`, `{"error":{"code":"internal"}}`, `{"error":{"message":"m"}}`},
		})
	}
	checkValues(t, doc, references, cases)
}

func TestAnIncompleteFailureFailsTheBuildSayingWhy(t *testing.T) {
	type noCode struct {
		Message string `json:"message"`
	}
	withCodes := func(codes ...openapi.ErrorCode) openapi.Failure {
		f := failure
		f.Codes = codes
		return f
	}
	cases := []struct {
		name    string
		failure openapi.Failure
		want    string
	}{
		{"no type", openapi.Failure{Code: failure.Code, Codes: failure.Codes}, "no Go type"},
		{"a code that is not a string", openapi.Failure{Type: failure.Type, Code: reflect.TypeFor[int](), Codes: failure.Codes}, "int"},
		{"no field of the code type", openapi.Failure{Type: reflect.TypeFor[noCode](), Code: failure.Code, Codes: failure.Codes}, "openapi_test.noCode"},
		{"not a named struct", openapi.Failure{Type: reflect.TypeFor[map[string]failureCode](), Code: failure.Code, Codes: failure.Codes}, "map[string]openapi_test.failureCode"},
		{"no codes", withCodes(), "no codes"},
		{"a code listed twice", withCodes(openapi.ErrorCode{Code: "internal", Status: 500}, openapi.ErrorCode{Code: "internal", Status: 503}), `"internal"`},
		{"a success status", withCodes(openapi.ErrorCode{Code: "internal", Status: 200}), "200"},
	}
	for _, c := range cases {
		out, err := openapi.Build("v1", c.failure, ops())
		if out != nil || err == nil || !strings.Contains(err.Error(), "failure") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: build = %d bytes, %v, want no document and an error naming %q", c.name, len(out), err, c.want)
		}
	}
}

func TestBodiesThatAreNotJSONKeepTheirContentTypes(t *testing.T) {
	doc := build(t, ops())
	cases := []struct {
		path      []string
		mediaType string
		binary    bool
	}{
		{[]string{"/v1/documents/{scope}/{path}", "get", "responses", "200", "content"}, "text/plain", false},
		{[]string{"/v1/views/{id}", "put", "requestBody", "content"}, "application/gzip", true},
		{[]string{"/v1/transcribe", "post", "requestBody", "content"}, "audio/*", true},
	}
	for _, c := range cases {
		content := at(t, at(t, doc, "paths"), c.path...)
		if got := names(t, content); !slices.Equal(got, []string{c.mediaType}) {
			t.Errorf("%s content types = %v, want %s", strings.Join(c.path, " "), got, c.mediaType)
			continue
		}
		schema := at(t, content, c.mediaType, "schema")
		if isBinary(schema) != c.binary {
			t.Errorf("%s %s schema = %s, want binary %v", strings.Join(c.path, " "), c.mediaType, jsonOf(t, schema), c.binary)
		}
		checkValues(t, doc, map[string]any{c.mediaType: schema}, []valueCase{{c.mediaType, []string{`"x"`}, []string{`1`, `null`}}})
	}
	audio := at(t, doc, "paths", "/v1/transcribe", "post", "requestBody").(map[string]any)
	if description, _ := audio["description"].(string); !strings.Contains(description, "One audio clip.") || !statesSize(description, 25<<20) || audio["required"] != true {
		t.Errorf("transcription request = %s", jsonOf(t, audio))
	}
	content := at(t, doc, "paths", "/v1/events", "get", "responses", "200", "content").(map[string]any)
	if got := names(t, content); !slices.Equal(got, []string{"text/event-stream"}) {
		t.Fatalf("event stream content types = %v", got)
	}
	stream := content["text/event-stream"]
	checkValues(t, doc, map[string]any{"stream": at(t, stream, "schema")}, []valueCase{
		{"stream", []string{`"x"`}, []string{`1`, `null`}},
	})
	events := at(t, stream, "x-events")
	if got := names(t, events); !slices.Equal(got, []string{"board"}) {
		t.Fatalf("events = %v", got)
	}
	if got := at(t, events, "board", "description"); got != "The board changed." {
		t.Fatalf("board description = %v", got)
	}
	data := component(t, doc, at(t, events, "board", "data"))
	if got := at(t, data, "properties", "as_of", "format"); got != "date-time" {
		t.Fatalf("as_of = %s", jsonOf(t, at(t, data, "properties", "as_of")))
	}
	checkValues(t, doc, map[string]any{"data": data}, []valueCase{
		{"data", []string{`{"as_of":"2026-01-01T00:00:00Z"}`}, []string{`{}`, `{"as_of":null}`, `null`}},
	})
}

type marshalsItself struct{}

func (marshalsItself) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type withChannel struct {
	Changes chan int `json:"changes"`
}

type pointerTextKey struct{ A int }

func (*pointerTextKey) MarshalText() ([]byte, error) { return []byte("k"), nil }

type quotedCode int

func (quotedCode) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

type withQuotedCode struct {
	Code quotedCode `json:"code,string"`
}

func TestATypeJSONCannotDescribeFailsTheBuildNamingIt(t *testing.T) {
	cases := []struct {
		typ  reflect.Type
		name string
	}{
		{reflect.TypeFor[withChannel](), "chan int"},
		{reflect.TypeFor[func()](), "func()"},
		{reflect.TypeFor[complex128](), "complex128"},
		{reflect.TypeFor[unsafe.Pointer](), "unsafe.Pointer"},
		{reflect.TypeFor[map[Option]string](), "map[openapi_test.Option]string"},
		{reflect.TypeFor[[]marshalsItself](), "openapi_test.marshalsItself"},
		{reflect.TypeFor[map[pointerTextKey]string](), "map[openapi_test.pointerTextKey]string"},
		{reflect.TypeFor[withQuotedCode](), "openapi_test.quotedCode"},
	}
	for _, c := range cases {
		operations := []openapi.Operation{{Method: "GET", Path: "/v1/x", ID: "x", Responses: map[int]openapi.Response{200: {ContentType: "application/json", Type: c.typ}}}}
		out, err := openapi.Build("v1", failure, operations)
		if err == nil || !strings.Contains(err.Error(), c.name) || out != nil {
			t.Errorf("build with %s = %q, %v", c.typ, out, err)
		}
	}
}

func TestAnIncompleteOrRepeatedOperationIsRefusedByName(t *testing.T) {
	ok := map[int]openapi.Response{200: {}}
	scope := []openapi.PathParam{{Name: "scope", Description: "The scope."}}
	cases := []struct {
		name   string
		ops    []openapi.Operation
		route  string
		tokens []string
	}{
		{"no responses", []openapi.Operation{{Method: "GET", Path: "/v1/a", ID: "a"}}, "GET /v1/a", nil},
		{"repeated route", []openapi.Operation{{Method: "GET", Path: "/v1/a", ID: "a", Responses: ok}, {Method: "GET", Path: "/v1/a", ID: "b", Responses: ok}}, "GET /v1/a", nil},
		{"repeated wildcard route", []openapi.Operation{
			{Method: "GET", Path: "/v1/a/{scope}", ID: "a", PathParams: scope, Responses: ok},
			{Method: "GET", Path: "/v1/a/{scope...}", ID: "b", PathParams: scope, Responses: ok},
		}, "GET /v1/a/{scope...}", nil},
		{"repeated identifier", []openapi.Operation{{Method: "GET", Path: "/v1/a", ID: "readA", Responses: ok}, {Method: "PUT", Path: "/v1/a", ID: "readA", Responses: ok}}, "PUT /v1/a", nil},
		{"undescribed parameter", []openapi.Operation{{Method: "GET", Path: "/v1/a/{scope}", ID: "a", Responses: ok}}, "GET /v1/a/{scope}", []string{"scope"}},
		{"parameter not in path", []openapi.Operation{{Method: "GET", Path: "/v1/a", ID: "a", PathParams: scope, Responses: ok}}, "GET /v1/a", []string{"scope"}},
		{"only an error status", []openapi.Operation{{Method: "GET", Path: "/v1/a", ID: "a", Responses: map[int]openapi.Response{400: {}}}}, "GET /v1/a", []string{"400"}},
		{"an error status beside a success", []openapi.Operation{{Method: "GET", Path: "/v1/a", ID: "a", Responses: map[int]openapi.Response{200: {}, 302: {}}}}, "GET /v1/a", []string{"302"}},
		{"no identifier", []openapi.Operation{{Method: "GET", Path: "/v1/a", Responses: ok}}, "GET /v1/a", nil},
	}
	for _, c := range cases {
		out, err := openapi.Build("v1", failure, c.ops)
		if out != nil || err == nil {
			t.Errorf("%s: build = %q, %v, want an error and no document", c.name, out, err)
			continue
		}
		for _, want := range append([]string{c.route}, c.tokens...) {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: error %q does not name %q", c.name, err, want)
			}
		}
	}
}

func TestTheSameInputGivesTheSameBytes(t *testing.T) {
	first, err := openapi.Build("v1", failure, ops())
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		again, err := openapi.Build("v1", failure, ops())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, again) {
			t.Fatal("two builds of the same input differ")
		}
	}
}

type Narrowed struct {
	Name   string         `json:"name,omitempty" openapi:"nonempty"`
	Tags   []string       `json:"tags,omitempty" openapi:"nonempty"`
	Loose  []string       `json:"loose" openapi:"nonempty"`
	Counts map[string]int `json:"counts,omitempty" openapi:"nonempty"`
	Level  level          `json:"level,omitempty" openapi:"nonempty"`
	Fixed  [2]string      `json:"fixed,omitzero" openapi:"nonempty"`
	Free   string         `json:"free,omitempty"`
}

func TestANonemptyFieldHoldsAtLeastOneCharacterItemOrMember(t *testing.T) {
	doc := build(t, []openapi.Operation{{
		Method: "POST", Path: "/v1/narrowed", ID: "narrowed",
		Request:   &openapi.Request{ContentType: "application/json", Type: reflect.TypeFor[Narrowed]()},
		Responses: map[int]openapi.Response{204: {}},
	}})
	schema := at(t, doc, "paths", "/v1/narrowed", "post", "requestBody", "content", "application/json", "schema")
	properties := component(t, doc, schema)["properties"].(map[string]any)
	checkValues(t, doc, properties, []valueCase{
		{"name", []string{`"a"`}, []string{`""`, `null`}},
		{"tags", []string{`["a"]`}, []string{`[]`, `null`}},
		{"loose", []string{`null`, `["a"]`}, []string{`[]`}},
		{"counts", []string{`{"a":1}`}, []string{`{}`, `null`}},
		{"level", []string{`"high"`}, []string{`""`}},
		{"fixed", []string{`["a","b"]`}, []string{`[]`}},
		{"free", []string{`""`, `"a"`}, nil},
	})
	checkValues(t, doc, map[string]any{"body": schema}, []valueCase{
		{"body", []string{`{}`, `{"name":"a"}`}, []string{`{"name":""}`, `{"tags":[]}`}},
	})

	type badOption struct {
		Name string `json:"name" openapi:"nonblank"`
	}
	type notSized struct {
		Count int `json:"count" openapi:"nonempty"`
	}
	for _, c := range []struct {
		typ  reflect.Type
		want string
	}{
		{reflect.TypeFor[badOption](), `"nonblank"`},
		{reflect.TypeFor[notSized](), `"count"`},
	} {
		operations := []openapi.Operation{{
			Method: "POST", Path: "/v1/x", ID: "x",
			Request:   &openapi.Request{ContentType: "application/json", Type: c.typ},
			Responses: map[int]openapi.Response{204: {}},
		}}
		if out, err := openapi.Build("v1", failure, operations); err == nil || !strings.Contains(err.Error(), c.want) || out != nil {
			t.Errorf("build with %s = %q, %v; want an error naming %s", c.typ, out, err, c.want)
		}
	}
}
