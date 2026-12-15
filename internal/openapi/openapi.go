// Package openapi builds an OpenAPI 3.1 document from described operations
// and the Go types their bodies encode and decode.
//
// A struct field tagged openapi:"nonempty" is described as holding at least
// one character, item or member: its schema carries minLength, minItems or
// minProperties 1. The tag applies to a field described as a string, array
// or object. A field tagged openapi:"nonnull" always has a non-null
// value. Any other openapi tag fails the build.
package openapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Title is the document's info title.
const Title = "Osmia API"

// Operation describes what one route accepts and returns.
type Operation struct {
	Method  string
	Path    string
	Summary string
	// ID is the operation's identifier, unique within the document.
	ID string
	// PathParams describes every parameter the path names. A {name...}
	// wildcard is described by its name without the dots.
	PathParams []PathParam
	Query      []QueryParam
	// Request is the body the operation reads, or nil when it reads none.
	Request *Request
	// Responses maps each success status, 200 to 299, to what the operation
	// answers with it. It holds at least one.
	Responses map[int]Response
	// Errors describes specific failures that use the shared error reply.
	Errors map[int]string
}

// PathParam is one parameter named in an operation's path.
type PathParam struct {
	Name        string
	Description string
}

// QueryParam is one query parameter an operation reads.
type QueryParam struct {
	Name     string
	Required bool
	Format   string
	// Type is the parameter's JSON Schema type: string, integer, number or
	// boolean. Empty is string.
	Type        string
	Description string
	// Default is the value the operation uses when the parameter is absent,
	// or nil when there is none to state.
	Default any
	// Minimum and Maximum bound the parameter's value when set.
	Minimum *float64
	Maximum *float64
}

// Request is the body an operation reads.
type Request struct {
	ContentType string
	// Type is the Go type a JSON body decodes into. A named struct type is
	// described as a component. A body that is not JSON is described as text
	// or binary whatever Type holds.
	Type reflect.Type
	// Required names the wire fields a request must carry. Every other field
	// is optional.
	Required    []string
	Description string
	// MaxBytes is the largest body the operation reads, or 0 when it states
	// no limit.
	MaxBytes int64
}

// Response is what an operation answers with one success status.
type Response struct {
	Description string
	// ContentType is the body's media type, or empty when the response has
	// no body.
	ContentType string
	// Type is the Go type a JSON body encodes. A body that is not JSON is
	// described as text or binary whatever Type holds.
	Type reflect.Type
	// Events lists the named events a text/event-stream body sends.
	Events []Event
}

// Event is one named server-sent event and the Go type of its data.
type Event struct {
	Name        string
	Description string
	Data        reflect.Type
}

// Failure describes the reply every operation sends when a request fails.
// It is one shared response that every operation's default response
// references.
type Failure struct {
	// Type is the Go type of the reply's body. It is a named struct.
	Type reflect.Type
	// Code is the Go string type of the field in Type that says why the
	// request failed. Every field of this type is described as one of Codes.
	Code reflect.Type
	// Codes pairs each value Code takes with the HTTP status it is sent with.
	Codes []ErrorCode
}

// ErrorCode is one value of a failure's code and the HTTP status the service
// sends it with.
type ErrorCode struct {
	Code   string
	Status int
}

const errorComponent = "Error"

var (
	pathParam = regexp.MustCompile(`\{([^{}]*)\}`)
	methods   = []string{http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete, http.MethodOptions, http.MethodHead, http.MethodPatch, http.MethodTrace}
	jsonTypes = []string{"string", "integer", "number", "boolean"}
)

// Build returns the OpenAPI 3.1 document that describes ops, with version as
// its info version and failure as every operation's default response. It
// fails without a document when an operation's contract or the failure is
// incomplete or a body type cannot be described. The same input always gives
// the same bytes.
func Build(version string, failure Failure, ops []Operation) ([]byte, error) {
	if version == "" {
		return nil, errors.New("openapi: the info version is empty")
	}
	g := newGenerator()
	errorBody, err := g.failure(failure)
	if err != nil {
		return nil, fmt.Errorf("openapi: failure: %w", err)
	}
	paths := map[string]map[string]any{}
	routes := map[string]bool{}
	ids := map[string]string{}
	for _, op := range ops {
		method := strings.ToUpper(op.Method)
		name := method + " " + op.Path
		path, item, err := g.operation(op)
		if err != nil {
			return nil, fmt.Errorf("openapi: %s: %w", name, err)
		}
		route := method + " " + path
		if routes[route] {
			return nil, fmt.Errorf("openapi: %s: repeats the method and path of another operation", name)
		}
		routes[route] = true
		if other, ok := ids[op.ID]; ok {
			return nil, fmt.Errorf("openapi: %s: repeats the identifier %q of %s", name, op.ID, other)
		}
		ids[op.ID] = name
		if paths[path] == nil {
			paths[path] = map[string]any{}
		}
		paths[path][strings.ToLower(method)] = item
	}
	names := g.names()
	schemas := map[string]any{}
	for key, s := range g.defs {
		schemas[names[key]] = resolve(s, names)
	}
	doc := map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]any{"title": Title, "version": version},
		"paths":   resolve(paths, names),
		"components": map[string]any{
			"schemas": schemas,
			"responses": map[string]any{
				errorComponent: map[string]any{
					"description": "The request failed. The body says why.",
					"content":     resolve(jsonContent(errorBody), names),
				},
			},
		},
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	return out.Bytes(), nil
}

func (g *generator) operation(op Operation) (string, map[string]any, error) {
	if !slices.Contains(methods, strings.ToUpper(op.Method)) {
		return "", nil, fmt.Errorf("method %q is not an HTTP method OpenAPI describes", op.Method)
	}
	if !strings.HasPrefix(op.Path, "/") {
		return "", nil, errors.New("the path does not start with /")
	}
	if op.ID == "" {
		return "", nil, errors.New("the operation has no identifier")
	}
	if len(op.Responses) == 0 {
		return "", nil, errors.New("the operation has no success response")
	}
	path, params, err := pathParameters(op.Path, op.PathParams)
	if err != nil {
		return "", nil, err
	}
	query, err := queryParameters(op.Query)
	if err != nil {
		return "", nil, err
	}
	item := map[string]any{"operationId": op.ID}
	if op.Summary != "" {
		item["summary"] = op.Summary
	}
	if all := append(params, query...); len(all) > 0 {
		item["parameters"] = all
	}
	if op.Request != nil {
		body, err := g.requestBody(*op.Request)
		if err != nil {
			return "", nil, fmt.Errorf("request: %w", err)
		}
		item["requestBody"] = body
	}
	responses := map[string]any{"default": map[string]any{"$ref": "#/components/responses/" + errorComponent}}
	for _, status := range sortedKeys(op.Responses) {
		r, err := g.response(status, op.Responses[status])
		if err != nil {
			return "", nil, fmt.Errorf("response %d: %w", status, err)
		}
		responses[strconv.Itoa(status)] = r
	}
	for _, status := range sortedKeys(op.Errors) {
		if status < 400 || status > 599 || op.Errors[status] == "" {
			return "", nil, fmt.Errorf("invalid error response %d", status)
		}
		responses[strconv.Itoa(status)] = map[string]any{"$ref": "#/components/responses/" + errorComponent, "description": op.Errors[status]}
	}
	item["responses"] = responses
	return path, item, nil
}

func pathParameters(path string, described []PathParam) (string, []any, error) {
	descriptions := map[string]string{}
	for _, p := range described {
		if _, ok := descriptions[p.Name]; ok {
			return "", nil, fmt.Errorf("path parameter %q is described twice", p.Name)
		}
		if p.Description == "" {
			return "", nil, fmt.Errorf("path parameter %q has no description", p.Name)
		}
		descriptions[p.Name] = p.Description
	}
	var params []any
	seen := map[string]bool{}
	var problem error
	out := pathParam.ReplaceAllStringFunc(path, func(segment string) string {
		inner := segment[1 : len(segment)-1]
		if inner == "$" {
			return ""
		}
		name, wildcard := strings.CutSuffix(inner, "...")
		description, ok := descriptions[name]
		switch {
		case problem != nil:
		case name == "":
			problem = fmt.Errorf("the path names an empty parameter")
		case seen[name]:
			problem = fmt.Errorf("the path names parameter %q twice", name)
		case !ok:
			problem = fmt.Errorf("path parameter %q is not described", name)
		}
		seen[name] = true
		if wildcard {
			description = strings.TrimSpace(description + " It may contain slashes.")
		}
		params = append(params, map[string]any{
			"name":        name,
			"in":          "path",
			"required":    true,
			"description": description,
			"schema":      map[string]any{"type": "string"},
		})
		return "{" + name + "}"
	})
	if problem != nil {
		return "", nil, problem
	}
	for _, p := range described {
		if !seen[p.Name] {
			return "", nil, fmt.Errorf("path parameter %q is described but the path does not name it", p.Name)
		}
	}
	return out, params, nil
}

func queryParameters(query []QueryParam) ([]any, error) {
	var params []any
	seen := map[string]bool{}
	for _, q := range query {
		if q.Name == "" {
			return nil, errors.New("a query parameter has no name")
		}
		if seen[q.Name] {
			return nil, fmt.Errorf("query parameter %q is described twice", q.Name)
		}
		seen[q.Name] = true
		if q.Description == "" {
			return nil, fmt.Errorf("query parameter %q has no description", q.Name)
		}
		typ := q.Type
		if typ == "" {
			typ = "string"
		}
		if !slices.Contains(jsonTypes, typ) {
			return nil, fmt.Errorf("query parameter %q has type %q, not one of %s", q.Name, q.Type, strings.Join(jsonTypes, ", "))
		}
		schema := map[string]any{"type": typ}
		if q.Format != "" {
			schema["format"] = q.Format
		}
		if q.Default != nil {
			schema["default"] = q.Default
		}
		if q.Minimum != nil {
			schema["minimum"] = *q.Minimum
		}
		if q.Maximum != nil {
			schema["maximum"] = *q.Maximum
		}
		param := map[string]any{
			"name":        q.Name,
			"in":          "query",
			"description": q.Description,
			"schema":      schema,
		}
		if q.Required {
			param["required"] = true
		}
		params = append(params, param)
	}
	return params, nil
}

func (g *generator) requestBody(r Request) (map[string]any, error) {
	if r.ContentType == "" {
		return nil, errors.New("the request has no content type")
	}
	var schema map[string]any
	var err error
	switch {
	case r.Type != nil && isJSON(mediaType(r.ContentType)):
		schema, err = g.requestSchema(r.Type, r.Required)
	case len(r.Required) > 0:
		err = errors.New("required fields are named without a Go type the body decodes into as JSON")
	default:
		schema = opaqueSchema(r.ContentType)
	}
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"required": true,
		"content":  map[string]any{r.ContentType: map[string]any{"schema": schema}},
	}
	description := r.Description
	if r.MaxBytes > 0 {
		description = strings.TrimSpace(description + " The body is at most " + size(r.MaxBytes) + ".")
	}
	if description != "" {
		body["description"] = description
	}
	return body, nil
}

func (g *generator) response(status int, r Response) (map[string]any, error) {
	if status < 200 || status > 299 {
		return nil, fmt.Errorf("status %d is not a success status", status)
	}
	description := r.Description
	if description == "" {
		description = http.StatusText(status)
	}
	out := map[string]any{"description": description}
	if r.ContentType == "" {
		if r.Type != nil || len(r.Events) > 0 {
			return nil, errors.New("the response has a body type or events but no content type")
		}
		return out, nil
	}
	media := map[string]any{}
	if isEventStream(r.ContentType) {
		events := map[string]any{}
		var names []string
		for _, e := range r.Events {
			if e.Name == "" {
				return nil, errors.New("an event has no name")
			}
			if _, ok := events[e.Name]; ok {
				return nil, fmt.Errorf("event %q is described twice", e.Name)
			}
			event := map[string]any{}
			if e.Description != "" {
				event["description"] = e.Description
			}
			if e.Data != nil {
				data, err := g.schema(e.Data, response)
				if err != nil {
					return nil, fmt.Errorf("event %q: %w", e.Name, err)
				}
				event["data"] = data
			}
			events[e.Name] = event
			names = append(names, e.Name)
		}
		schema := map[string]any{"type": "string"}
		if len(names) > 0 {
			schema["description"] = "Server-sent events: " + strings.Join(names, ", ") + "."
			media["x-events"] = events
		}
		media["schema"] = schema
	} else {
		if len(r.Events) > 0 {
			return nil, errors.New("events are described for a body that is not an event stream")
		}
		if r.Type != nil && isJSON(mediaType(r.ContentType)) {
			schema, err := g.schema(r.Type, response)
			if err != nil {
				return nil, err
			}
			media["schema"] = schema
		} else {
			media["schema"] = opaqueSchema(r.ContentType)
		}
	}
	out["content"] = map[string]any{r.ContentType: media}
	return out, nil
}

func (g *generator) failure(f Failure) (map[string]any, error) {
	if f.Type == nil {
		return nil, errors.New("the reply has no Go type")
	}
	if f.Code == nil || f.Code.Kind() != reflect.String {
		return nil, fmt.Errorf("the code type %v is not a Go string type", f.Code)
	}
	if len(f.Codes) == 0 {
		return nil, errors.New("no codes are listed")
	}
	var pairs []string
	seen := map[string]bool{}
	for _, c := range f.Codes {
		if c.Code == "" || seen[c.Code] {
			return nil, fmt.Errorf("code %q is empty or listed twice", c.Code)
		}
		if c.Status < 400 || c.Status > 599 {
			return nil, fmt.Errorf("code %q is sent with %d, not an error status", c.Code, c.Status)
		}
		seen[c.Code] = true
		g.codes = append(g.codes, c.Code)
		pairs = append(pairs, fmt.Sprintf("%s %d", c.Code, c.Status))
	}
	g.code = f.Code
	schema, err := g.schema(f.Type, response)
	if err != nil {
		return nil, err
	}
	p, ok := schema["$ref"].(placeholder)
	if !ok {
		return nil, fmt.Errorf("type %s is not a named struct", f.Type)
	}
	if !g.codeUsed {
		return nil, fmt.Errorf("type %s has no field of the code type %s", f.Type, f.Code)
	}
	g.defs[p.key]["description"] = "The envelope of every error reply. Each code is sent with one status: " + strings.Join(pairs, ", ") + "."
	return schema, nil
}

func jsonContent(schema any) map[string]any {
	return map[string]any{"application/json": map[string]any{"schema": schema}}
}

func opaqueSchema(contentType string) map[string]any {
	media := mediaType(contentType)
	switch {
	case isJSON(media):
		return map[string]any{}
	case strings.HasPrefix(media, "text/"):
		return map[string]any{"type": "string"}
	default:
		return map[string]any{"type": "string", "format": "binary"}
	}
}

func mediaType(contentType string) string {
	return strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
}

func isJSON(media string) bool {
	return media == "application/json" || strings.HasSuffix(media, "+json")
}

func isEventStream(contentType string) bool {
	return mediaType(contentType) == "text/event-stream"
}

func size(n int64) string {
	switch {
	case n%(1<<20) == 0:
		return strconv.FormatInt(n>>20, 10) + " MiB"
	case n%(1<<10) == 0:
		return strconv.FormatInt(n>>10, 10) + " KiB"
	case n == 1:
		return "1 byte"
	default:
		return strconv.FormatInt(n, 10) + " bytes"
	}
}

func sortedKeys[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
