package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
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
