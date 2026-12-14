package api

import (
	"github.com/coolcow/arsch/internal/dispatch"

	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coolcow/arsch/internal/actionscache"
	"github.com/coolcow/arsch/internal/capacity"
	"github.com/coolcow/arsch/internal/diskguard"
	"github.com/coolcow/arsch/internal/imagecache"
	"github.com/coolcow/arsch/internal/jobstats"
	"github.com/coolcow/arsch/internal/manager"
	"github.com/coolcow/arsch/internal/override"
	"github.com/coolcow/arsch/internal/plan"
	"github.com/coolcow/arsch/internal/update"
	"github.com/coolcow/arsch/internal/view"
)

// These tests keep openapi.json and the server in step: the document must describe every
// operation, every field of every answer and every status the other tests see, and nothing else.

type object = map[string]any

var spec = sync.OnceValue(func() object {
	var doc object
	if err := json.Unmarshal(OpenAPI, &doc); err != nil {
		panic("openapi.json is not JSON: " + err.Error())
	}
	return doc
})

// at walks into nested objects; nil when a step is missing.
func at(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(object)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

// resolve follows a $ref inside the document.
func resolve(t *testing.T, v any) object {
	t.Helper()
	m, _ := v.(object)
	if ref, ok := m["$ref"].(string); ok {
		target := at(spec(), strings.Split(strings.TrimPrefix(ref, "#/"), "/")...)
		if target == nil {
			t.Fatalf("%s does not exist", ref)
		}
		return target.(object)
	}
	return m
}

var httpMethods = []string{"get", "put", "post", "delete", "patch", "head", "options", "trace"}

// operation finds what the document says about method on a concrete path; nil when it does
// not describe it.
func operation(method, path string) object {
	if method == "HEAD" {
		method = "GET"
	}
	want := strings.Split(strings.SplitN(path, "?", 2)[0], "/")
	paths, _ := spec()["paths"].(object)
	for template, item := range paths {
		parts := strings.Split(template, "/")
		if len(parts) != len(want) {
			continue
		}
		match := true
		for i, p := range parts {
			if !(strings.HasPrefix(p, "{") && want[i] != "") && p != want[i] {
				match = false
			}
		}
		if match {
			op, _ := at(item, strings.ToLower(method)).(object)
			return op
		}
	}
	return nil
}

// checkDocumented fails the test when the server answers an operation with a status its
// description does not name.
func checkDocumented(t *testing.T, method, path string, status int) {
	t.Helper()
	op := operation(method, path)
	if op == nil {
		return // no such operation: the 404 and 405 every path can answer
	}
	responses, _ := op["responses"].(object)
	if _, ok := responses[strconv.Itoa(status)]; !ok {
		t.Errorf("%s %s answered %d, which openapi.json does not name for %s", method, path, status, op["operationId"])
	}
}

// checkErrorCode fails the test when the server uses an error code the document does not list.
func checkErrorCode(t *testing.T, code string) {
	t.Helper()
	text, _ := at(spec(), "components", "schemas", "ErrorDetail", "properties", "code", "description").(string)
	if !strings.Contains(text, "`"+code+"`") {
		t.Errorf("the server answers with the error code %q, which openapi.json does not list", code)
	}
}

func TestOpenAPIDescribesEveryOperation(t *testing.T) {
	doc := spec()
	if v, _ := doc["openapi"].(string); !strings.HasPrefix(v, "3.1.") {
		t.Fatalf("openapi %q, want 3.1", v)
	}
	srv := New(&view.Config{API: &view.API{RequestsPerMinute: 1}}, secret, &fakeHosts{}, nil, "", view.Meta{},
		slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))

	var described []Route
	ids := map[string]bool{}
	for path, item := range doc["paths"].(object) {
		shared, _ := at(item, "parameters").([]any)
		for _, method := range httpMethods {
			op, ok := at(item, method).(object)
			if !ok {
				continue
			}
			level, _ := op["x-token-level"].(string)
			described = append(described, Route{Method: strings.ToUpper(method), Path: path, Level: level})
			name := strings.ToUpper(method) + " " + path

			id, _ := op["operationId"].(string)
			if id == "" || ids[id] {
				t.Errorf("%s: operationId %q is missing or used twice", name, id)
			}
			ids[id] = true
			for _, key := range []string{"summary", "description", "tags"} {
				if op[key] == nil {
					t.Errorf("%s has no %s", name, key)
				}
			}

			responses, _ := op["responses"].(object)
			security, public := op["security"].([]any)
			switch {
			case level == "" && (!public || len(security) != 0):
				t.Errorf("%s needs no token: it must say so with an empty security list", name)
			case level != "" && public:
				t.Errorf("%s needs a token and overrides the security of the document", name)
			case level != "" && level != view.APIRead && level != view.APIWrite && level != view.APIAdmin:
				t.Errorf("%s: x-token-level %q", name, level)
			}
			if level != "" {
				for _, code := range []string{"401", "403", "429"} {
					if responses[code] == nil {
						t.Errorf("%s does not name the answer %s", name, code)
					}
				}
			}

			// The parameters in the path are exactly the ones described.
			var inPath, declared []string
			for _, p := range strings.Split(path, "/") {
				if strings.HasPrefix(p, "{") {
					inPath = append(inPath, strings.Trim(p, "{}"))
				}
			}
			own, _ := op["parameters"].([]any)
			for _, p := range append(slices.Clone(shared), own...) {
				if r := resolve(t, p); r["in"] == "path" {
					declared = append(declared, r["name"].(string))
					if r["required"] != true {
						t.Errorf("%s: path parameter %s must be required", name, r["name"])
					}
				}
			}
			sort.Strings(inPath)
			sort.Strings(declared)
			if !slices.Equal(inPath, declared) {
				t.Errorf("%s: path parameters %v, described %v", name, inPath, declared)
			}
		}
	}
	sort.Slice(described, func(i, j int) bool {
		if described[i].Path != described[j].Path {
			return described[i].Path < described[j].Path
		}
		return described[i].Method < described[j].Method
	})
	if got := srv.Routes(); !slices.Equal(got, described) {
		t.Fatalf("the server and openapi.json disagree about the operations\nserver:   %v\ndocument: %v", got, described)
	}
}

// schemaOf names the schema of every Go type that an answer or a request body is made of.
var schemaOf = map[reflect.Type]string{
	reflect.TypeFor[Error]():                 "Error",
	reflect.TypeFor[ErrorDetail]():           "ErrorDetail",
	reflect.TypeFor[Info]():                  "Info",
	reflect.TypeFor[Client]():                "Client",
	reflect.TypeFor[OverridesInfo]():         "OverridesInfo",
	reflect.TypeFor[UpdatesInfo]():           "UpdatesInfo",
	reflect.TypeFor[HostList]():              "HostList",
	reflect.TypeFor[view.Host]():             "Host",
	reflect.TypeFor[manager.State]():         "HostState",
	reflect.TypeFor[capacity.Capacity]():     "Capacity",
	reflect.TypeFor[capacity.Speed]():        "Speed",
	reflect.TypeFor[jobstats.Summary]():      "JobStats",
	reflect.TypeFor[jobstats.Spread]():       "Spread",
	reflect.TypeFor[jobstats.Suggestion]():   "Suggestion",
	reflect.TypeFor[actionscache.Stats]():    "ActionsCache",
	reflect.TypeFor[imagecache.Stats]():      "ImageCache",
	reflect.TypeFor[diskguard.Stats]():       "Disk",
	reflect.TypeFor[diskguard.Cleanup]():     "DiskCleanup",
	reflect.TypeFor[diskguard.Step]():        "DiskCleanupStep",
	reflect.TypeFor[plan.Budget]():           "Budget",
	reflect.TypeFor[manager.ClassStatus]():   "Class",
	reflect.TypeFor[manager.Offline]():       "Offline",
	reflect.TypeFor[plan.Hold]():             "Hold",
	reflect.TypeFor[manager.RunnerStatus]():  "Runner",
	reflect.TypeFor[manager.Job]():           "Job",
	reflect.TypeFor[manager.Usage]():         "Usage",
	reflect.TypeFor[manager.Event]():         "Event",
	reflect.TypeFor[update.Status]():         "UpdateStatus",
	reflect.TypeFor[update.Comparison]():     "UpdateComparison",
	reflect.TypeFor[override.Override]():     "Override",
	reflect.TypeFor[OverrideInput]():         "OverrideInput",
	reflect.TypeFor[OverrideList]():          "OverrideList",
	reflect.TypeFor[view.History]():          "History",
	reflect.TypeFor[view.Sample]():           "Sample",
	reflect.TypeFor[dispatch.Journal]():      "Journal",
	reflect.TypeFor[dispatch.Entry]():        "JournalEntry",
	reflect.TypeFor[UpdateRequest]():         "UpdateRequest",
	reflect.TypeFor[view.Services]():         "Services",
	reflect.TypeFor[view.ServiceVersion]():   "ServiceVersion",
	reflect.TypeFor[view.UpdaterState]():     "UpdaterState",
	reflect.TypeFor[update.Service]():        "StackService",
	reflect.TypeFor[update.Available]():      "UpdateAvailable",
	reflect.TypeFor[ServicesUpdateRequest](): "ServicesUpdateRequest",
	reflect.TypeFor[ConfigHosts]():           "ConfigHosts",
	reflect.TypeFor[ConfigDocument]():        "ConfigDocument",
	reflect.TypeFor[ConfigVersion]():         "ConfigVersion",
	reflect.TypeFor[ConfigHistory]():         "ConfigHistory",
	reflect.TypeFor[MachineToken]():          "MachineToken",
}

type field struct {
	name     string
	typ      reflect.Type
	optional bool
}

// jsonFields lists the fields of a struct as encoding/json writes them, embedded structs
// included.
func jsonFields(t reflect.Type) []field {
	var out []field
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		name, opts, _ := strings.Cut(tag, ",")
		switch {
		case f.Anonymous && tag == "" && f.Type.Kind() == reflect.Struct:
			out = append(out, jsonFields(f.Type)...)
			continue
		case !f.IsExported() || name == "-":
			continue
		case name == "":
			name = f.Name
		}
		out = append(out, field{name: name, typ: f.Type,
			optional: strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero")})
	}
	return out
}

// checkType compares one Go type with the schema of a property.
func checkType(t *testing.T, where string, typ reflect.Type, schema object) {
	t.Helper()
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	want := func(kind, format string) {
		t.Helper()
		if schema["type"] != kind || (format != "" && schema["format"] != format) || (format == "" && schema["format"] == "date-time") {
			t.Errorf("%s is %s in Go: the document says type %v format %v, want %s %s", where, typ, schema["type"], schema["format"], kind, format)
		}
	}
	switch {
	case typ == reflect.TypeFor[time.Time]():
		want("string", "date-time")
	case schemaOf[typ] != "":
		if schema["$ref"] != "#/components/schemas/"+schemaOf[typ] {
			t.Errorf("%s is %s in Go: the document must refer to %s, it says %v", where, typ, schemaOf[typ], schema)
		}
	case typ.Kind() == reflect.Struct:
		t.Errorf("%s is %s in Go, which has no schema (schemaOf)", where, typ)
	case typ.Kind() == reflect.Interface:
		// A configuration document: any JSON object.
		want("object", "")
	case typ.Kind() == reflect.String:
		want("string", "")
	case typ.Kind() == reflect.Bool:
		want("boolean", "")
	case typ.Kind() == reflect.Int64:
		want("integer", "int64")
	case typ.Kind() >= reflect.Int && typ.Kind() <= reflect.Uint64:
		want("integer", "")
	case typ.Kind() == reflect.Float64 || typ.Kind() == reflect.Float32:
		want("number", "")
	case typ.Kind() == reflect.Slice:
		want("array", "")
		items, _ := schema["items"].(object)
		checkType(t, where+"[]", typ.Elem(), items)
	case typ.Kind() == reflect.Map:
		want("object", "")
		values, _ := schema["additionalProperties"].(object)
		checkType(t, where+"{}", typ.Elem(), values)
	default:
		t.Errorf("%s: Go type %s is not covered by this test", where, typ)
	}
}

func TestOpenAPISchemasAreTheGoTypes(t *testing.T) {
	schemas := at(spec(), "components", "schemas").(object)
	seen := map[string]bool{}
	for typ, name := range schemaOf {
		seen[name] = true
		schema, ok := schemas[name].(object)
		if !ok {
			t.Errorf("no schema %s for %s", name, typ)
			continue
		}
		if schema["type"] != "object" || schema["description"] == nil {
			t.Errorf("schema %s must be a described object", name)
		}
		props, _ := schema["properties"].(object)
		var required, mustHave []string
		for _, r := range anySlice(schema["required"]) {
			required = append(required, r.(string))
		}
		known := map[string]bool{}
		for _, f := range jsonFields(typ) {
			known[f.name] = true
			p, ok := props[f.name].(object)
			if !ok {
				t.Errorf("%s.%s (%s) is missing in the document", name, f.name, typ)
				continue
			}
			if !f.optional {
				mustHave = append(mustHave, f.name)
			}
			if p["description"] == nil && p["$ref"] == nil {
				t.Errorf("%s.%s has no description", name, f.name)
			}
			checkType(t, name+"."+f.name, f.typ, p)
		}
		for p := range props {
			if !known[p] {
				t.Errorf("the document has %s.%s, which %s does not have", name, p, typ)
			}
		}
		// A field the server always writes is required; one it may leave out is not. The body of
		// a request is the other way round: what the client may leave out.
		if name != "OverrideInput" {
			sort.Strings(required)
			sort.Strings(mustHave)
			if !slices.Equal(required, mustHave) {
				t.Errorf("%s: required %v, but the server always writes %v", name, required, mustHave)
			}
		}
	}
	for name := range schemas {
		if !seen[name] {
			t.Errorf("schema %s belongs to no Go type (schemaOf)", name)
		}
	}
}

func anySlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// Every reference leads somewhere, and every component is used.
func TestOpenAPIReferences(t *testing.T) {
	used := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case object:
			if ref, ok := x["$ref"].(string); ok {
				used[ref] = true
				if at(spec(), strings.Split(strings.TrimPrefix(ref, "#/"), "/")...) == nil {
					t.Errorf("%s does not exist", ref)
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(spec())
	for _, kind := range []string{"schemas", "responses", "parameters"} {
		for name := range at(spec(), "components", kind).(object) {
			if ref := "#/components/" + kind + "/" + name; !used[ref] {
				t.Errorf("%s is never used", ref)
			}
		}
	}
}

// The example in the document is an override the server takes.
func TestOpenAPIExampleIsAccepted(t *testing.T) {
	examples := anySlice(at(spec(), "components", "schemas", "OverrideInput", "examples"))
	if len(examples) == 0 {
		t.Fatal("OverrideInput has no example")
	}
	e := setup(t, withOverrides)
	for _, ex := range examples {
		body, _ := json.Marshal(ex)
		if a := e.do("PUT", "/api/v1/overrides/release", writeToken, string(body)); a.code != 201 && a.code != 200 {
			t.Errorf("the example %s is refused: %d %s", body, a.code, a.body)
		}
	}
}
