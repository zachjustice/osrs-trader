package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	webdocs "github.com/zachjustice/osrs-trader/internal/tradelog/web/docs"
	"gopkg.in/yaml.v3"
)

// TestSwaggerArtifactsAreValidAndAligned protects the checked-in generated
// files from drifting apart. docs.go is what the running server registers;
// swagger.json and swagger.yaml are the reviewable/downloadable artifacts.
// Keep this test limited to documentation contracts so it does not couple
// API behavior tests to the generated source format.
func TestSwaggerArtifactsAreValidAndAligned(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	docsDir := filepath.Join(filepath.Dir(thisFile), "docs")

	jsonBytes, err := os.ReadFile(filepath.Join(docsDir, "swagger.json"))
	if err != nil {
		t.Fatal(err)
	}
	var checkedIn any
	if err := json.Unmarshal(jsonBytes, &checkedIn); err != nil {
		t.Fatalf("swagger.json is not valid JSON: %v", err)
	}

	var embedded any
	if err := json.Unmarshal([]byte(webdocs.SwaggerInfo.ReadDoc()), &embedded); err != nil {
		t.Fatalf("docs.go embedded template is not valid JSON: %v", err)
	}
	// swag omits an empty host from the checked-in JSON artifact, while the
	// runtime Spec includes the empty Host field in its template. Both forms
	// mean the same thing for this host-relative API.
	embeddedMap := embedded.(map[string]any)
	for _, key := range []string{"host", "schemes"} {
		value, present := embeddedMap[key]
		empty := value == ""
		if list, ok := value.([]any); ok {
			empty = len(list) == 0
		}
		if present && empty {
			delete(embeddedMap, key)
		}
	}
	checkedInCanonical, err := json.Marshal(checkedIn)
	if err != nil {
		t.Fatal(err)
	}
	embeddedCanonical, err := json.Marshal(embedded)
	if err != nil {
		t.Fatal(err)
	}
	if string(checkedInCanonical) != string(embeddedCanonical) {
		t.Fatalf("swagger.json differs from the spec embedded in docs.go (checked-in %d bytes, embedded %d bytes); regenerate with go generate ./cmd/flip", len(checkedInCanonical), len(embeddedCanonical))
	}

	yamlBytes, err := os.ReadFile(filepath.Join(docsDir, "swagger.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var yamlDoc yaml.Node
	if err := yaml.Unmarshal(yamlBytes, &yamlDoc); err != nil {
		t.Fatalf("swagger.yaml is not valid YAML: %v", err)
	}
	if len(yamlDoc.Content) == 0 {
		t.Fatal("swagger.yaml is empty")
	}

	paths, ok := checkedIn.(map[string]any)["paths"].(map[string]any)
	if !ok || len(paths) == 0 {
		t.Fatal("swagger.json has no documented paths")
	}
	decisionSchema := checkedIn.(map[string]any)["definitions"].(map[string]any)["web.DecisionRequestDoc"].(map[string]any)
	properties := decisionSchema["properties"].(map[string]any)
	if _, ok := properties["decision_id"]; !ok {
		t.Fatal("DecisionRequestDoc is missing decision_id")
	}
	observationPath, ok := paths["/api/offer-observations"].(map[string]any)
	if !ok {
		t.Fatal("swagger paths are missing POST /api/offer-observations")
	}
	if _, ok := observationPath["post"]; !ok {
		t.Fatal("/api/offer-observations is missing its POST operation")
	}
	definitions := checkedIn.(map[string]any)["definitions"].(map[string]any)
	requestSchema, ok := definitions["web.OfferObservationBatchRequestDoc"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing OfferObservationBatchRequestDoc")
	}
	requestProperties := requestSchema["properties"].(map[string]any)
	for _, property := range []string{"batch_id", "sent_at_ms", "offers", "observations"} {
		if _, ok := requestProperties[property]; !ok {
			t.Errorf("OfferObservationBatchRequestDoc is missing %s", property)
		}
	}
	responseSchema, ok := definitions["web.OfferObservationBatchResponseDoc"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing OfferObservationBatchResponseDoc")
	}
	responseProperties := responseSchema["properties"].(map[string]any)
	for _, property := range []string{"batch_id", "acknowledged_event_ids", "rejected_events"} {
		if _, ok := responseProperties[property]; !ok {
			t.Errorf("OfferObservationBatchResponseDoc is missing %s", property)
		}
	}
	sessionsPath, ok := paths["/api/sessions"].(map[string]any)
	if !ok || sessionsPath["get"] == nil {
		t.Fatal("swagger paths are missing GET /api/sessions")
	}
	sessionPath, ok := paths["/api/sessions/{id}"].(map[string]any)
	if !ok || sessionPath["delete"] == nil {
		t.Fatal("swagger paths are missing DELETE /api/sessions/{id}")
	}
	sessionSchema, ok := definitions["web.SessionDoc"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing the shared SessionDoc")
	}
	sessionProperties := sessionSchema["properties"].(map[string]any)
	wantSessionProperties := []string{"id", "kind", "device_id", "label", "created_at_ms", "last_seen_at_ms", "expires_at_ms", "current"}
	for _, property := range wantSessionProperties {
		if _, ok := sessionProperties[property]; !ok {
			t.Errorf("SessionDoc is missing %s", property)
		}
	}
	required := sessionSchema["required"].([]any)
	if len(required) != len(wantSessionProperties) {
		t.Errorf("SessionDoc required fields = %v, want all %v", required, wantSessionProperties)
	}
	securityDefinitions, ok := checkedIn.(map[string]any)["securityDefinitions"].(map[string]any)
	if !ok || securityDefinitions["BrowserSession"] == nil {
		t.Fatal("swagger securityDefinitions are missing BrowserSession")
	}
}

// browserSessionRegenerateHint is the one fix for every failure below: the
// spec is generated from the @-annotations, so no hand-edit of swagger.json
// can resolve a mismatch this test reports.
const browserSessionRegenerateHint = "add `// @Security BrowserSession` above the handler's @Router line and regenerate with go generate ./cmd/flip"

// TestBrowserRoutesDocumentTheBrowserSessionRequirement pins the generated
// spec's security blocks against the route registry, which is the actual
// authority on what a route requires (policy.go). PR #68 added the
// BrowserSession securityDefinition but applied @Security to only the two
// session-management routes, so the spec documented GET /api/me and
// POST /api/auth/logout -- same PolicyBrowser cookie requirement -- as
// taking no credentials. TestSwaggerArtifactsAreValidAndAligned above only
// checks that the DEFINITION exists, which is exactly why that drift went
// unnoticed; this test checks that it is APPLIED, in both directions.
//
// Deliberately scoped to BrowserSession: the VerifiedBrowser, Plugin and
// Admin policies have no securityDefinition in this build because no
// verifier accepts their credentials yet (issues #31, #6, #33). Each of
// those slices adds its own definition and extends this test when it lands.
func TestBrowserRoutesDocumentTheBrowserSessionRequirement(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	jsonBytes, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "docs", "swagger.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(jsonBytes, &spec); err != nil {
		t.Fatalf("swagger.json is not valid JSON: %v", err)
	}
	paths, ok := spec["paths"].(map[string]any)
	if !ok {
		t.Fatal("swagger.json has no paths")
	}

	// documentsBrowserSession reports whether the operation at method+path
	// carries security: [{"BrowserSession": []}], and whether it is
	// documented at all.
	documentsBrowserSession := func(method, path string) (secured, documented bool) {
		ops, ok := paths[path].(map[string]any)
		if !ok {
			return false, false
		}
		op, ok := ops[strings.ToLower(method)].(map[string]any)
		if !ok {
			return false, false
		}
		requirements, _ := op["security"].([]any)
		for _, requirement := range requirements {
			scheme, _ := requirement.(map[string]any)
			if _, ok := scheme["BrowserSession"]; ok {
				return true, true
			}
		}
		return false, true
	}

	s := newTestServer(t, nil, nil)

	// undocumented collects the PolicyBrowser patterns the spec does not
	// describe at all. Exactly one is legitimate today -- see the check
	// below the loop.
	var undocumented []string
	for pattern, policy := range s.policies {
		method, path, ok := strings.Cut(pattern, " ")
		if !ok {
			t.Errorf("route pattern %q is not %q", pattern, "METHOD /path")
			continue
		}
		secured, documented := documentsBrowserSession(method, path)
		switch {
		case policy == PolicyBrowser && !documented:
			undocumented = append(undocumented, pattern)
		case policy == PolicyBrowser && !secured:
			t.Errorf("route %q is PolicyBrowser but its swagger operation documents no BrowserSession requirement; %s", pattern, browserSessionRegenerateHint)
		case policy != PolicyBrowser && secured:
			t.Errorf("route %q is %v but its swagger operation documents a BrowserSession requirement; the spec must not promise credentials the policy registry does not check", pattern, policy)
		}
	}

	// GET / is the personal navigation shell (web.go's handleRoot), not a
	// JSON API route, so it carries no swagger annotations. Pinning the
	// exception as an exact set means a NEW Browser API route that ships
	// without annotations fails here, instead of escaping both checks above
	// by being absent from the spec entirely.
	slices.Sort(undocumented)
	if want := []string{"GET /"}; !slices.Equal(undocumented, want) {
		t.Errorf("PolicyBrowser routes absent from swagger.json = %v, want exactly %v; %s", undocumented, want, browserSessionRegenerateHint)
	}
}
