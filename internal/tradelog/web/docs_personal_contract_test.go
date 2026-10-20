package web

// docs_personal_contract_test.go pins the authenticated Plugin contract's
// generated Swagger spec against the route registry and the
// served types: cookie-or-bearer alternatives and their scopes, the Browser's
// CSRF header and the Idempotency-Key, the strict recommendation and Decision
// bodies, the Quote's required queries, exact response schemas, every
// documented 4xx/5xx, and the absence of the retired GET recommendation
// operation and its timestamp aliases. docs_contract_test.go's own tests
// cover the surrounding spec; this file is about the three routes the RuneLite
// Plugin ports to.

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/journal"
)

// personalOperation is one authenticated Plugin route and what its spec must say.
type personalOperation struct {
	method, path string
	scope        string
	// csrf is whether a Browser's mutating call carries X-CSRF-Token.
	csrf bool
	// idempotencyKey is whether the Idempotency-Key header is required.
	idempotencyKey bool
	// statuses is every documented response code, exactly.
	statuses []string
	// success is the definition the 200 body is.
	success string
	// forbidden is the definition the 403 body is, when not the plain error.
	forbidden string
	// scopeNote is the one sentence of the description that names what a
	// missing scope does.
	scopeNote string
}

var personalOperations = []personalOperation{
	{
		method: "post", path: "/api/characters/{character_id}/recommendations", scope: journal.PluginScopeRecommendationsRead,
		csrf: true, idempotencyKey: true, success: "web.recommendationResponse", forbidden: "web.adviceForbiddenBody",
		statuses:  []string{"200", "400", "401", "403", "404", "409", "413", "422", "429", "500", "503"},
		scopeNote: "insufficient_scope",
	},
	{
		method: "get", path: "/api/characters/{character_id}/quote/{item_id}", scope: journal.PluginScopeRecommendationsRead,
		success: "web.quoteResponse", forbidden: "web.adviceForbiddenBody",
		statuses:  []string{"200", "400", "401", "403", "404", "409", "422", "429", "500", "503"},
		scopeNote: "insufficient_scope",
	},
	{
		method: "post", path: "/api/characters/{character_id}/decisions", scope: journal.PluginScopeDecisionsWrite,
		csrf: true, success: "web.decisionResponse",
		statuses:  []string{"200", "400", "401", "403", "404", "409", "413", "422", "429", "500"},
		scopeNote: "insufficient_scope",
	},
}

func specOperation(t *testing.T, spec map[string]any, method, path string) map[string]any {
	t.Helper()
	item, ok := spec["paths"].(map[string]any)[path].(map[string]any)
	if !ok {
		t.Fatalf("swagger paths are missing %s", path)
	}
	op, ok := item[method].(map[string]any)
	if !ok {
		t.Fatalf("swagger paths are missing %s %s", strings.ToUpper(method), path)
	}
	return op
}

func specParameters(op map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, raw := range op["parameters"].([]any) {
		param := raw.(map[string]any)
		out[param["in"].(string)+":"+param["name"].(string)] = param
	}
	return out
}

func TestPersonalOperationsDocumentCredentialAlternativesAndScopes(t *testing.T) {
	spec := loadSwaggerSpec(t)
	s := newTestServer(t, nil, nil)
	for _, want := range personalOperations {
		pattern := strings.ToUpper(want.method) + " " + want.path
		op := specOperation(t, spec, want.method, want.path)

		// The registry is the authority on who may call: a Browser OR a
		// Plugin holding exactly this scope.
		if got := s.policies[pattern]; got != PolicyBrowserOrPluginScope {
			t.Errorf("%s policy = %v, want PolicyBrowserOrPluginScope", pattern, got)
		}
		if got := s.pluginScopes[pattern]; got != want.scope {
			t.Errorf("%s registry scope = %q, want %q", pattern, got, want.scope)
		}

		// Two independent requirement objects are alternatives; one object
		// with two schemes would mean both were required.
		requirements, _ := op["security"].([]any)
		var schemes []string
		for _, raw := range requirements {
			req := raw.(map[string]any)
			if len(req) != 1 {
				t.Errorf("%s security requirement %v must name exactly one scheme, so the schemes are alternatives", pattern, req)
			}
			for name := range req {
				schemes = append(schemes, name)
			}
		}
		slices.Sort(schemes)
		if !slices.Equal(schemes, []string{"BrowserSession", "PluginBearer"}) {
			t.Errorf("%s security = %v, want the BrowserSession and PluginBearer alternatives", pattern, schemes)
		}

		description, _ := op["description"].(string)
		for _, phrase := range []string{want.scope, want.scopeNote, "both a cookie and a bearer token is 400"} {
			if !strings.Contains(description, phrase) {
				t.Errorf("%s description does not say %q", pattern, phrase)
			}
		}
		if want.csrf && !strings.Contains(description, "X-CSRF-Token") {
			t.Errorf("%s description does not name the Browser's CSRF requirement", pattern)
		}
		if !want.csrf && strings.Contains(description, "X-CSRF-Token") {
			t.Errorf("%s is a read but its description requires CSRF", pattern)
		}

		params := specParameters(op)
		csrf, hasCSRF := params["header:X-CSRF-Token"]
		switch {
		case want.csrf && !hasCSRF:
			t.Errorf("%s documents no X-CSRF-Token header for a Browser", pattern)
		case want.csrf && csrf["required"] == true:
			// A Plugin bearer sends none, so the one header cannot be required of every caller.
			t.Errorf("%s documents X-CSRF-Token as required, but a Plugin sends none", pattern)
		case !want.csrf && hasCSRF:
			t.Errorf("%s documents an X-CSRF-Token header; a read carries none", pattern)
		}
		key, hasKey := params["header:Idempotency-Key"]
		switch {
		case want.idempotencyKey && (!hasKey || key["required"] != true || key["type"] != "string"):
			t.Errorf("%s must document a required string Idempotency-Key header, got %v", pattern, key)
		case !want.idempotencyKey && hasKey:
			t.Errorf("%s documents an Idempotency-Key header; only POST /api/characters/{character_id}/recommendations is keyed by header", pattern)
		}
	}
}

func TestPersonalOperationsDocumentExactlyTheirStatusesAndSchemas(t *testing.T) {
	spec := loadSwaggerSpec(t)
	for _, want := range personalOperations {
		pattern := strings.ToUpper(want.method) + " " + want.path
		op := specOperation(t, spec, want.method, want.path)
		responses := op["responses"].(map[string]any)
		var got []string
		for status, raw := range responses {
			got = append(got, status)
			schema, _ := raw.(map[string]any)["schema"].(map[string]any)
			ref, _ := schema["$ref"].(string)
			wantRef := "#/definitions/web.errorBody"
			if status == "200" {
				wantRef = "#/definitions/" + want.success
			}
			if status == "403" && want.forbidden != "" {
				wantRef = "#/definitions/" + want.forbidden
			}
			if ref != wantRef {
				t.Errorf("%s %s schema = %q, want %q", pattern, status, ref, wantRef)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, want.statuses) {
			t.Errorf("%s documents statuses %v, want exactly %v", pattern, got, want.statuses)
		}
	}
}

func TestAdviceForbiddenSchemaCoversBothErrorShapes(t *testing.T) {
	spec := loadSwaggerSpec(t)
	definition := spec["definitions"].(map[string]any)["web.adviceForbiddenBody"].(map[string]any)
	properties := definition["properties"].(map[string]any)
	required := definition["required"].([]any)
	if !slices.Contains(required, any("detail")) || !slices.Contains(required, any("code")) || slices.Contains(required, any("character")) {
		t.Fatalf("403 fields required = %v; character must be optional", required)
	}
	if _, ok := properties["character"].(map[string]any)["$ref"].(string); !ok {
		t.Fatalf("inactive 403 character is not a Character reference: %v", properties["character"])
	}
	codes := properties["code"].(map[string]any)["enum"].([]any)
	for _, code := range []string{"character_inactive", "insufficient_scope"} {
		if !slices.Contains(codes, any(code)) {
			t.Errorf("403 schema does not allow %s: %v", code, codes)
		}
	}
}

func TestPersonalRequestsAreDocumentedAsStrict(t *testing.T) {
	spec := loadSwaggerSpec(t)
	definitions := spec["definitions"].(map[string]any)

	// The Quote's request carries live Character and world context with
	// spendable resources, plus the path's Character and item id.
	quote := specOperation(t, spec, "get", "/api/characters/{character_id}/quote/{item_id}")
	got := specParameters(quote)
	var names []string
	for name, param := range got {
		names = append(names, name)
		wantType := "integer"
		if name == "query:active_offers" || name == "query:membership" || name == "path:character_id" {
			wantType = "string"
		}
		if name == "query:f2p_world" {
			wantType = "boolean"
		}
		if param["type"] != wantType || param["required"] != true {
			t.Errorf("Quote parameter %s = %v, want a required %s", name, param, wantType)
		}
	}
	slices.Sort(names)
	if want := []string{"path:character_id", "path:item_id", "query:active_offers", "query:f2p_world", "query:gold", "query:horizon", "query:membership", "query:slots"}; !slices.Equal(names, want) {
		t.Errorf("Quote parameters = %v, want exactly %v", names, want)
	}
	if _, hasBody := quote["consumes"]; hasBody {
		t.Error("GET /api/characters/{character_id}/quote/{item_id} documents a request body")
	}

	// The Decision's body is exactly eight required members; the decision
	// id is not optional and a legacy run_id is not an alias for the
	// recommendation id.
	decision := definitions["web.DecisionRequestDoc"].(map[string]any)
	props := schemaProperties(decision)
	wantDecision := []string{"action", "buy", "decision_id", "item_id", "net_unit", "qty", "recommendation_id", "sell"}
	if !slices.Equal(props, wantDecision) {
		t.Errorf("DecisionRequestDoc properties = %v, want exactly %v", props, wantDecision)
	}
	if required := schemaRequired(decision); !slices.Equal(required, wantDecision) {
		t.Errorf("DecisionRequestDoc required = %v, want every member", required)
	}
	if enum := decision["properties"].(map[string]any)["action"].(map[string]any)["enum"]; !reflect.DeepEqual(enum, []any{"accept", "skip"}) {
		t.Errorf("action enum = %v, want accept and skip", enum)
	}

	// The recommendation body takes exclusions as JSON arrays of integers,
	// never as a delimited string.
	recommendation := definitions["web.RecommendationRequestDoc"].(map[string]any)
	for _, member := range []string{"skip", "holding"} {
		prop := recommendation["properties"].(map[string]any)[member].(map[string]any)
		items, _ := prop["items"].(map[string]any)
		if prop["type"] != "array" || items["type"] != "integer" {
			t.Errorf("RecommendationRequestDoc.%s = %v, want an array of integers", member, prop)
		}
	}
	if required := schemaRequired(recommendation); !slices.Equal(required, []string{"active_offers", "f2p_world", "gold", "membership", "slots"}) {
		t.Errorf("RecommendationRequestDoc required = %v, want the complete live game context", required)
	}
}

// TestPersonalResponseSchemasAreExact holds each served response type to its
// documented schema: every member present and required, and nullable exactly
// where the Go type is a pointer.
func TestPersonalResponseSchemasAreExact(t *testing.T) {
	spec := loadSwaggerSpec(t)
	definitions := spec["definitions"].(map[string]any)
	for name, served := range map[string]any{
		"web.recommendationResponse": recommendationResponse{},
		"web.recommendationItem":     recommendationItem{},
		"web.quoteResponse":          quoteResponse{},
		"web.decisionResponse":       decisionResponse{},
	} {
		schema, ok := definitions[name].(map[string]any)
		if !ok {
			t.Fatalf("swagger definitions are missing %s", name)
		}
		typ := reflect.TypeOf(served)
		var want []string
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			member, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			want = append(want, member)
			prop, _ := schema["properties"].(map[string]any)[member].(map[string]any)
			if prop == nil {
				continue // reported by the member-set comparison below
			}
			nullable := prop["x-nullable"] == true
			if isPointer := field.Type.Kind() == reflect.Pointer; isPointer != nullable {
				t.Errorf("%s.%s: Go pointer = %v but documented x-nullable = %v", name, member, isPointer, nullable)
			}
		}
		slices.Sort(want)
		if got := schemaProperties(schema); !slices.Equal(got, want) {
			t.Errorf("%s properties = %v, want exactly %v", name, got, want)
		}
		if got := schemaRequired(schema); !slices.Equal(got, want) {
			t.Errorf("%s required = %v, want every member (null is a value, absence is not)", name, got)
		}
	}
}

// TestSwaggerHasNoRetiredRecommendationContract is the removal check: the
// authenticated surface documents no GET recommendation operation, no
// comma-separated exclusion, and none of the seconds-based timestamp aliases
// the millisecond fields replaced.
func TestSwaggerHasNoRetiredRecommendationContract(t *testing.T) {
	spec := loadSwaggerSpec(t)

	methods := spec["paths"].(map[string]any)["/api/characters/{character_id}/recommendations"].(map[string]any)
	if len(methods) != 1 || methods["post"] == nil {
		t.Errorf("/api/characters/{character_id}/recommendations documents %v, want only post", keys(methods))
	}

	retired := map[string]bool{
		"run_id": true, "generated_at": true, "imported_at": true, "updated_at": true,
		"notified_at": true, "decided_at": true,
	}
	var walk func(path string, node any)
	walk = func(path string, node any) {
		switch v := node.(type) {
		case map[string]any:
			for key, child := range v {
				if retired[key] {
					t.Errorf("swagger.json carries the retired member %q at %s", key, path)
				}
				walk(path+"/"+key, child)
			}
		case []any:
			for i, child := range v {
				walk(path+"/"+strconv.Itoa(i), child)
			}
		case string:
			// A parameter or property NAME is a map key or a "name" value.
			if strings.HasSuffix(path, "/name") && retired[v] {
				t.Errorf("swagger.json documents a retired parameter named %q at %s", v, path)
			}
		}
	}
	walk("", spec)

	// Every timestamp the personal contracts expose is a Unix-millisecond
	// field with the _ms suffix, never an alias for seconds.
	for _, name := range []string{"web.recommendationResponse", "web.quoteResponse"} {
		for _, member := range schemaProperties(spec["definitions"].(map[string]any)[name].(map[string]any)) {
			if strings.Contains(member, "_at") && !strings.HasSuffix(member, "_ms") {
				t.Errorf("%s.%s is a timestamp without the _ms suffix", name, member)
			}
		}
	}

	// The registry agrees: no GET recommendation route is registered for the
	// authenticated server.
	s := newTestServer(t, nil, nil)
	for _, pattern := range []string{"GET /api/characters/{character_id}/recommendations", "GET /api/recommendations"} {
		if _, registered := s.policies[pattern]; registered {
			t.Errorf("%s is registered on the authenticated surface", pattern)
		}
	}
}

func schemaProperties(schema map[string]any) []string {
	var out []string
	for name := range schema["properties"].(map[string]any) {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func schemaRequired(schema map[string]any) []string {
	var out []string
	for _, name := range schema["required"].([]any) {
		out = append(out, name.(string))
	}
	slices.Sort(out)
	return out
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
