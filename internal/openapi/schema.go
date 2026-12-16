package openapi

import (
	"cmp"
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

type mode int

const (
	response mode = iota
	request
)

type schemaKey struct {
	t        reflect.Type
	m        mode
	required string
}

type placeholder struct{ key schemaKey }

type generator struct {
	defs     map[schemaKey]map[string]any
	code     reflect.Type
	codes    []any
	codeUsed bool
}

var (
	timeType          = reflect.TypeFor[time.Time]()
	rawMessageType    = reflect.TypeFor[json.RawMessage]()
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
	componentUnsafe   = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
	packagePath       = regexp.MustCompile(`[A-Za-z0-9_.~-]+/`)
)

func newGenerator() *generator {
	return &generator{defs: map[schemaKey]map[string]any{}}
}

func (g *generator) requestSchema(t reflect.Type, required []string) (map[string]any, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t == timeType || selfMarshals(t) {
		if len(required) > 0 {
			return nil, fmt.Errorf("required fields are named but type %s is not a JSON object", t)
		}
		return g.schema(t, request)
	}
	if t.Name() == "" {
		return g.structSchema(t, request, required)
	}
	return g.component(t, request, required)
}

func (g *generator) schema(t reflect.Type, m mode) (map[string]any, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case t == g.code:
		g.codeUsed = true
		return map[string]any{"type": "string", "enum": g.codes}, nil
	case t == timeType:
		return map[string]any{"type": "string", "format": "date-time"}, nil
	case t == rawMessageType, t.Kind() == reflect.Interface:
		return map[string]any{}, nil
	case implements(t, jsonMarshalerType):
		if implements(t, textMarshalerType) {
			return map[string]any{"type": "string"}, nil
		}
		return nil, fmt.Errorf("type %s cannot be described: it marshals itself as JSON", t)
	case implements(t, textMarshalerType):
		return map[string]any{"type": "string"}, nil
	}
	switch t.Kind() {
	case reflect.Bool:
		return map[string]any{"type": "boolean"}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return map[string]any{"type": "integer"}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return map[string]any{"type": "integer", "minimum": 0}, nil
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}, nil
	case reflect.String:
		return map[string]any{"type": "string"}, nil
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 && !implements(t.Elem(), jsonMarshalerType) && !implements(t.Elem(), textMarshalerType) {
			return map[string]any{"type": "string", "contentEncoding": "base64"}, nil
		}
		items, err := g.valueSchema(t.Elem(), m, nullable(t.Elem()))
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "array", "items": items}, nil
	case reflect.Array:
		items, err := g.valueSchema(t.Elem(), m, nullable(t.Elem()))
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "array", "items": items, "minItems": t.Len(), "maxItems": t.Len()}, nil
	case reflect.Map:
		if !mapKey(t.Key()) {
			return nil, fmt.Errorf("type %s cannot be described: its key type %s does not marshal as a JSON object key", t, t.Key())
		}
		values, err := g.valueSchema(t.Elem(), m, nullable(t.Elem()))
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "object", "additionalProperties": values}, nil
	case reflect.Struct:
		if t.Name() == "" {
			return g.structSchema(t, m, nil)
		}
		return g.component(t, m, nil)
	}
	return nil, fmt.Errorf("type %s cannot be described: JSON has no form for kind %s", t, t.Kind())
}

func (g *generator) component(t reflect.Type, m mode, required []string) (map[string]any, error) {
	key := schemaKey{t, m, strings.Join(required, ",")}
	if _, ok := g.defs[key]; !ok {
		g.defs[key] = nil
		s, err := g.structSchema(t, m, required)
		if err != nil {
			delete(g.defs, key)
			return nil, err
		}
		g.defs[key] = s
	}
	return map[string]any{"$ref": placeholder{key}}, nil
}

func (g *generator) valueSchema(t reflect.Type, m mode, orNull bool) (map[string]any, error) {
	s, err := g.schema(t, m)
	if err != nil || !orNull {
		return s, err
	}
	return withNull(s), nil
}

func (g *generator) structSchema(t reflect.Type, m mode, required []string) (map[string]any, error) {
	properties := map[string]any{}
	var always []any
	for _, f := range structFields(t) {
		if m == request && f.openapi == "readonly" {
			continue
		}
		omitted := f.omitZero || (f.omitEmpty && canBeEmpty(f.typ))
		orNull := nullable(f.typ) && !f.omitEmpty && !f.omitZero && f.openapi != "nonnull"
		s, err := g.valueSchema(f.typ, m, orNull)
		if err != nil {
			return nil, err
		}
		if f.quoted && !selfMarshals(f.typ) {
			s = map[string]any{"type": "string"}
			if orNull {
				s = withNull(s)
			}
		}
		if s, err = fieldOptions(t, f, s); err != nil {
			return nil, err
		}
		properties[f.name] = s
		if m == response && !omitted && !f.viaPointer {
			always = append(always, f.name)
		}
	}
	out := map[string]any{"type": "object", "properties": properties}
	if m == request {
		out["additionalProperties"] = false
		always = nil
		for _, name := range required {
			if _, ok := properties[name]; !ok {
				return nil, fmt.Errorf("required field %q is not a field of type %s", name, t)
			}
			if slices.Contains(always, any(name)) {
				return nil, fmt.Errorf("required field %q is named twice", name)
			}
			always = append(always, name)
		}
	}
	if len(always) > 0 {
		out["required"] = always
	}
	return out, nil
}

func fieldOptions(t reflect.Type, f field, s map[string]any) (map[string]any, error) {
	switch f.openapi {
	case "", "nonnull", "readonly":
		return s, nil
	case "nonempty":
	default:
		return nil, fmt.Errorf("field %q of type %s has openapi tag %q: expected nonempty, nonnull or readonly", f.name, t, f.openapi)
	}
	base := s["type"]
	if types, ok := base.([]any); ok && len(types) > 0 {
		base = types[0]
	}
	bound := map[any]string{"string": "minLength", "array": "minItems", "object": "minProperties"}[base]
	if bound == "" {
		return nil, fmt.Errorf("field %q of type %s is tagged nonempty but is not described as a string, array or object", f.name, t)
	}
	out := map[string]any{bound: 1}
	for k, v := range s {
		out[k] = v
	}
	return out, nil
}

func withNull(s map[string]any) map[string]any {
	if len(s) == 0 {
		return s
	}
	if _, ok := s["$ref"]; ok {
		return map[string]any{"oneOf": []any{s, map[string]any{"type": "null"}}}
	}
	out := map[string]any{}
	for k, v := range s {
		out[k] = v
	}
	out["type"] = []any{s["type"], "null"}
	return out
}

func nullable(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface:
		return true
	case reflect.Slice, reflect.Map:
		return t == rawMessageType || !implements(t, textMarshalerType) || implements(t, jsonMarshalerType)
	}
	return false
}

func canBeEmpty(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Struct:
		return false
	case reflect.Array:
		return t.Len() == 0
	}
	return true
}

func mapKey(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return true
	}
	return t.Implements(textMarshalerType)
}

func selfMarshals(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return implements(t, jsonMarshalerType) || implements(t, textMarshalerType)
}

func implements(t, iface reflect.Type) bool {
	return t.Implements(iface) || (t.Kind() != reflect.Pointer && reflect.PointerTo(t).Implements(iface))
}

func (g *generator) names() map[schemaKey]string {
	keys := make([]schemaKey, 0, len(g.defs))
	for k := range g.defs {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b schemaKey) int {
		return cmp.Or(cmp.Compare(a.t.Name(), b.t.Name()), cmp.Compare(a.t.PkgPath(), b.t.PkgPath()), cmp.Compare(a.m, b.m), cmp.Compare(a.required, b.required))
	})
	base := map[schemaKey]string{}
	count := map[string]int{}
	for _, k := range keys {
		base[k] = plainName(k)
		count[base[k]]++
	}
	names := map[schemaKey]string{}
	taken := map[string]bool{}
	for _, k := range keys {
		name := base[k]
		if count[name] > 1 {
			name = qualifiedName(k)
		}
		for n, stem := 2, name; taken[name]; n++ {
			name = fmt.Sprintf("%s%d", stem, n)
		}
		taken[name] = true
		names[k] = name
	}
	return names
}

func plainName(k schemaKey) string {
	name := componentUnsafe.ReplaceAllString(packagePath.ReplaceAllString(k.t.Name(), ""), "_")
	if k.m == request {
		name += "Input"
	}
	return name
}

func qualifiedName(k schemaKey) string {
	pkg := k.t.PkgPath()
	pkg = componentUnsafe.ReplaceAllString(pkg[strings.LastIndex(pkg, "/")+1:], "_")
	if pkg == "" {
		return plainName(k)
	}
	runes := []rune(pkg)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes) + plainName(k)
}

func resolve(v any, names map[schemaKey]string) any {
	switch v := v.(type) {
	case map[string]any:
		if p, ok := v["$ref"].(placeholder); ok {
			return map[string]any{"$ref": "#/components/schemas/" + names[p.key]}
		}
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = resolve(e, names)
		}
		return out
	case map[string]map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = resolve(e, names)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = resolve(e, names)
		}
		return out
	}
	return v
}
