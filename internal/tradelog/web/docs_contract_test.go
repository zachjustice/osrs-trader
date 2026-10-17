package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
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
	observationPath, ok := paths["/api/characters/{character_id}/offer-observations"].(map[string]any)
	if !ok {
		t.Fatal("swagger paths are missing POST /api/characters/{character_id}/offer-observations")
	}
	if _, ok := observationPath["post"]; !ok {
		t.Fatal("/api/characters/{character_id}/offer-observations is missing its POST operation")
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
	for _, property := range []string{"batch_id", "acknowledged_event_ids", "unresolved_events", "rejected_events"} {
		if _, ok := responseProperties[property]; !ok {
			t.Errorf("OfferObservationBatchResponseDoc is missing %s", property)
		}
	}
	// Issue #121: the batch carries normalized Parents, Observations name
	// exactly the kinds this step accepts, and unresolved reasons are typed.
	if ref := requestProperties["offers"].(map[string]any)["items"].(map[string]any)["$ref"]; ref != "#/definitions/web.ParentDoc" {
		t.Errorf("observation batch offers = %v, want the normalized ParentDoc", ref)
	}
	if max := requestProperties["observations"].(map[string]any)["maxItems"]; max != float64(5000) {
		t.Errorf("observation batch maxItems = %v, want 5000", max)
	}
	observationProperties := definitions["web.OfferObservationDoc"].(map[string]any)["properties"].(map[string]any)
	if kinds := observationProperties["kind"].(map[string]any)["enum"]; !jsonEqual(kinds, []string{"posted", "fill_change", "snapshot", "terminal", "departed"}) {
		t.Errorf("observation kinds = %v", kinds)
	}
	if spent := observationProperties["spent"].(map[string]any); spent["x-nullable"] != true {
		t.Errorf("observation spent = %v, want nullable", spent)
	}
	// Issue #122: the optional cumulative field of a departure, and the slot
	// read's exact eight-entry shape.
	if qty := observationProperties["qty_filled"].(map[string]any); qty["x-nullable"] != true {
		t.Errorf("observation qty_filled = %v, want optional (departed omits it)", qty)
	}
	observationRequired, _ := definitions["web.OfferObservationDoc"].(map[string]any)["required"].([]any)
	for _, r := range observationRequired {
		if r == "qty_filled" {
			t.Error("qty_filled must not be required: a departed Observation may omit it")
		}
	}
	slotsPath, ok := paths["/api/characters/{character_id}/slots"].(map[string]any)
	if !ok || slotsPath["get"] == nil {
		t.Fatal("swagger paths are missing GET /api/characters/{character_id}/slots")
	}
	slotsProperties := definitions["web.SlotsResponseDoc"].(map[string]any)["properties"].(map[string]any)["slots"].(map[string]any)
	if slotsProperties["minItems"] != float64(8) || slotsProperties["maxItems"] != float64(8) {
		t.Errorf("slots response = %v, want exactly eight entries", slotsProperties)
	}
	unresolvedReason := definitions["web.UnresolvedObservationDoc"].(map[string]any)["properties"].(map[string]any)["reason"].(map[string]any)
	if !jsonEqual(unresolvedReason["enum"], []string{"identity_mismatch", "inconsistent_progress", "ambiguous_duplicate"}) {
		t.Errorf("unresolved reasons = %v", unresolvedReason["enum"])
	}
	if _, stale := definitions["web.OfferObservationParentDoc"]; stale {
		t.Error("the abbreviated observation Parent schema is still documented")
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
	changePasswordSchema, ok := definitions["web.changePasswordRequest"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing web.changePasswordRequest")
	}
	wantChangePasswordProperties := []string{"current_password", "new_password"}
	changePasswordProperties := changePasswordSchema["properties"].(map[string]any)
	for _, property := range wantChangePasswordProperties {
		if _, ok := changePasswordProperties[property]; !ok {
			t.Errorf("changePasswordRequest is missing %s", property)
		}
	}
	// Both members, by name rather than by count: a generated client that
	// treated either as optional would submit a body the handler answers 422.
	changePasswordRequired, _ := changePasswordSchema["required"].([]any)
	requiredNames := make([]string, 0, len(changePasswordRequired))
	for _, name := range changePasswordRequired {
		text, _ := name.(string)
		requiredNames = append(requiredNames, text)
	}
	slices.Sort(requiredNames)
	if want := slices.Clone(wantChangePasswordProperties); !slices.Equal(requiredNames, want) {
		t.Errorf("changePasswordRequest required fields = %v, want exactly %v; add `binding:\"required\"` to the DTO and regenerate with go generate ./cmd/flip",
			requiredNames, want)
	}
	// Registration (issue #77): the exact three-member DTO, all of it
	// required, and the 503 a deployment with no mail transport answers with
	// -- a generated client that treated that as an unexpected failure would
	// misreport an intentional, documented state.
	registerPath, ok := paths["/api/auth/register"].(map[string]any)
	if !ok || registerPath["post"] == nil {
		t.Fatal("swagger paths are missing POST /api/auth/register")
	}
	registerResponses := registerPath["post"].(map[string]any)["responses"].(map[string]any)
	for _, status := range []string{"202", "422", "429", "503"} {
		if _, ok := registerResponses[status]; !ok {
			t.Errorf("POST /api/auth/register does not document its %s response", status)
		}
	}
	registerSchema, ok := definitions["web.registerRequest"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing web.registerRequest")
	}
	wantRegisterProperties := []string{"display_name", "email", "password"}
	registerProperties := registerSchema["properties"].(map[string]any)
	for _, property := range wantRegisterProperties {
		if _, ok := registerProperties[property]; !ok {
			t.Errorf("registerRequest is missing %s", property)
		}
	}
	if len(registerProperties) != len(wantRegisterProperties) {
		t.Errorf("registerRequest has %d properties, want exactly %d (%v); the route accepts nothing else",
			len(registerProperties), len(wantRegisterProperties), wantRegisterProperties)
	}
	registerRequired, _ := registerSchema["required"].([]any)
	registerRequiredNames := make([]string, 0, len(registerRequired))
	for _, name := range registerRequired {
		text, _ := name.(string)
		registerRequiredNames = append(registerRequiredNames, text)
	}
	slices.Sort(registerRequiredNames)
	if !slices.Equal(registerRequiredNames, wantRegisterProperties) {
		t.Errorf("registerRequest required fields = %v, want exactly %v; add `binding:\"required\"` to the DTO and regenerate with go generate ./cmd/flip",
			registerRequiredNames, wantRegisterProperties)
	}

	// The standalone verification resend (issue #77): one member, required,
	// and the same documented 503 -- a generated client must not treat the
	// no-transport state as an unexpected failure here either.
	verificationPath, ok := paths["/api/auth/email/verification"].(map[string]any)
	if !ok || verificationPath["post"] == nil {
		t.Fatal("swagger paths are missing POST /api/auth/email/verification")
	}
	verificationResponses := verificationPath["post"].(map[string]any)["responses"].(map[string]any)
	for _, status := range []string{"202", "422", "429", "503"} {
		if _, ok := verificationResponses[status]; !ok {
			t.Errorf("POST /api/auth/email/verification does not document its %s response", status)
		}
	}
	verificationSchema, ok := definitions["web.requestVerificationRequest"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing web.requestVerificationRequest")
	}
	verificationProperties := verificationSchema["properties"].(map[string]any)
	if _, ok := verificationProperties["email"]; !ok {
		t.Error("requestVerificationRequest is missing email")
	}
	if len(verificationProperties) != 1 {
		t.Errorf("requestVerificationRequest has %d properties, want exactly 1 (email); the route accepts nothing else",
			len(verificationProperties))
	}
	verificationRequired, _ := verificationSchema["required"].([]any)
	verificationRequiredNames := make([]string, 0, len(verificationRequired))
	for _, name := range verificationRequired {
		text, _ := name.(string)
		verificationRequiredNames = append(verificationRequiredNames, text)
	}
	if !slices.Equal(verificationRequiredNames, []string{"email"}) {
		t.Errorf("requestVerificationRequest required fields = %v, want exactly [email]; add `binding:\"required\"` to the DTO and regenerate with go generate ./cmd/flip",
			verificationRequiredNames)
	}

	// The redemption (issue #77): one member, required, and NO documented
	// 503 -- unlike the two routes that send, this one needs no transport, so
	// a generated client must not be told to expect one. Its success is a 200
	// Message rather than a 204: api.md step 04 pins the body.
	verifyPath, ok := paths["/api/auth/email/verify"].(map[string]any)
	if !ok || verifyPath["post"] == nil {
		t.Fatal("swagger paths are missing POST /api/auth/email/verify")
	}
	verifyResponses := verifyPath["post"].(map[string]any)["responses"].(map[string]any)
	for _, status := range []string{"200", "422", "429"} {
		if _, ok := verifyResponses[status]; !ok {
			t.Errorf("POST /api/auth/email/verify does not document its %s response", status)
		}
	}
	if _, ok := verifyResponses["503"]; ok {
		t.Error("POST /api/auth/email/verify documents a 503; it sends nothing and needs no mail transport")
	}
	verifySchema, ok := definitions["web.verifyEmailRequest"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing web.verifyEmailRequest")
	}
	verifyProperties := verifySchema["properties"].(map[string]any)
	if _, ok := verifyProperties["token"]; !ok {
		t.Error("verifyEmailRequest is missing token")
	}
	if len(verifyProperties) != 1 {
		t.Errorf("verifyEmailRequest has %d properties, want exactly 1 (token); the route accepts nothing else",
			len(verifyProperties))
	}
	verifyRequired, _ := verifySchema["required"].([]any)
	verifyRequiredNames := make([]string, 0, len(verifyRequired))
	for _, name := range verifyRequired {
		text, _ := name.(string)
		verifyRequiredNames = append(verifyRequiredNames, text)
	}
	if !slices.Equal(verifyRequiredNames, []string{"token"}) {
		t.Errorf("verifyEmailRequest required fields = %v, want exactly [token]; add `binding:\"required\"` to the DTO and regenerate with go generate ./cmd/flip",
			verifyRequiredNames)
	}

	// The owned Offer ledger (issue #31): its three operations, the exact
	// Offer wire type, and the separately documented CSRF header on the one
	// mutation.
	offersPath, ok := paths["/api/characters/{character_id}/offers"].(map[string]any)
	if !ok || offersPath["get"] == nil {
		t.Fatal("swagger paths are missing GET /api/characters/{character_id}/offers")
	}
	lastBuyPath, ok := paths["/api/characters/{character_id}/last-buy/{item_id}"].(map[string]any)
	if !ok || lastBuyPath["get"] == nil {
		t.Fatal("swagger paths are missing GET /api/characters/{character_id}/last-buy/{item_id}")
	}
	overridePath, ok := paths["/api/characters/{character_id}/overrides/{uuid}"].(map[string]any)
	if !ok || overridePath["put"] == nil {
		t.Fatal("swagger paths are missing PUT /api/characters/{character_id}/overrides/{uuid}")
	}
	// SecureHandler can reject each operation before dispatch with a 400 for
	// malformed forwarding/origin information or conflicting credentials.
	// Keep those transport-level failures visible in the public contract.
	for _, operation := range []struct {
		name string
		doc  any
	}{
		{"GET /api/characters/{character_id}/offers", offersPath["get"]},
		{"GET /api/characters/{character_id}/last-buy/{item_id}", lastBuyPath["get"]},
		{"PUT /api/characters/{character_id}/overrides/{uuid}", overridePath["put"]},
	} {
		doc, ok := operation.doc.(map[string]any)
		if !ok {
			t.Fatalf("swagger operation %s is malformed", operation.name)
		}
		responses, ok := doc["responses"].(map[string]any)
		if !ok {
			t.Fatalf("swagger operation %s has no responses", operation.name)
		}
		if _, ok := responses["400"]; !ok {
			t.Errorf("swagger operation %s does not document its possible 400 response", operation.name)
		}
	}
	offerSchema, ok := definitions["web.OfferDoc"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing the Offer type served by GET /api/characters/{character_id}/offers")
	}
	offerProperties := offerSchema["properties"].(map[string]any)
	wantOfferProperties := []string{
		"uuid", "item_id", "item_name", "is_buy", "price", "qty_filled", "qty_total",
		"slot", "state", "completed_at_ms", "posted_at_ms", "imported_at_ms", "spent", "override",
	}
	for _, property := range wantOfferProperties {
		if _, ok := offerProperties[property]; !ok {
			t.Errorf("OfferDoc is missing %s", property)
		}
	}
	if len(offerProperties) != len(wantOfferProperties) {
		t.Errorf("OfferDoc has %d properties, want exactly %d (%v); the wire shape is closed",
			len(offerProperties), len(wantOfferProperties), wantOfferProperties)
	}
	if required, _ := offerSchema["required"].([]any); len(required) != len(wantOfferProperties) {
		t.Errorf("OfferDoc required fields = %v, want all %v -- a nullable field is present as null, never omitted",
			required, wantOfferProperties)
	}
	// api.md step 13: "separate CSRF header documentation". The mutation
	// documents X-CSRF-Token as its own parameter, not folded into the
	// cookie scheme.
	var sawCSRFHeader bool
	for _, parameter := range overridePath["put"].(map[string]any)["parameters"].([]any) {
		p, _ := parameter.(map[string]any)
		if p["in"] == "header" && p["name"] == "X-CSRF-Token" {
			sawCSRFHeader = true
		}
	}
	if !sawCSRFHeader {
		t.Error("PUT /api/characters/{character_id}/overrides/{uuid} does not document its X-CSRF-Token header parameter")
	}

	// The PKCE code exchange (issue #92): the form grammar, the exact closed
	// credential response, the OAuth error schema on every failure status, and
	// the absence of any refresh credential or realistic secret.
	tokenPath, ok := paths["/api/auth/token"].(map[string]any)
	if !ok || tokenPath["post"] == nil {
		t.Fatal("swagger paths are missing POST /api/auth/token")
	}
	tokenPost := tokenPath["post"].(map[string]any)
	if consumes, _ := tokenPost["consumes"].([]any); len(consumes) != 1 || consumes[0] != "application/x-www-form-urlencoded" {
		t.Errorf("POST /api/auth/token consumes = %v, want only the form encoding", tokenPost["consumes"])
	}
	wantTokenParams := []string{"grant_type", "client_id", "code", "redirect_uri", "code_verifier", "refresh_token", "refresh_request_id"}
	var tokenParamNames []string
	for _, parameter := range tokenPost["parameters"].([]any) {
		p, _ := parameter.(map[string]any)
		if p["in"] != "formData" {
			t.Errorf("POST /api/auth/token documents a %v parameter %v; the grammar is form-encoded only", p["in"], p["name"])
			continue
		}
		name, _ := p["name"].(string)
		// grant_type and client_id are common to both grants; every other
		// parameter belongs to exactly one, so Swagger 2.0 can only call it
		// optional and the description says which grant requires it.
		if required, _ := p["required"].(bool); required != (name == "grant_type" || name == "client_id") {
			t.Errorf("POST /api/auth/token documents %v required=%v; only grant_type and client_id are common to both grants", name, required)
		}
		tokenParamNames = append(tokenParamNames, name)
	}
	slices.Sort(tokenParamNames)
	if want := slices.Sorted(slices.Values(wantTokenParams)); !slices.Equal(tokenParamNames, want) {
		t.Errorf("POST /api/auth/token parameters = %v, want exactly %v", tokenParamNames, want)
	}
	tokenResponses := tokenPost["responses"].(map[string]any)
	for _, status := range []string{"400", "401", "409", "413", "415", "429", "500", "503"} {
		response, ok := tokenResponses[status].(map[string]any)
		if !ok {
			t.Errorf("POST /api/auth/token does not document its %s response", status)
			continue
		}
		schema, _ := response["schema"].(map[string]any)
		if schema["$ref"] != "#/definitions/web.oauthErrorBody" {
			t.Errorf("POST /api/auth/token %s schema = %v, want the OAuth error schema", status, schema)
		}
	}
	if _, ok := tokenResponses["200"]; !ok {
		t.Fatal("POST /api/auth/token does not document its 200 response")
	}
	// A cookie-authenticated route would carry a BrowserSession requirement;
	// this one never may, and the same goes for any bearer scheme.
	if _, secured := tokenPost["security"]; secured {
		t.Error("POST /api/auth/token documents a security requirement; the submitted grant is the only credential it accepts")
	}
	tokenSchema, ok := definitions["web.tokenResponse"].(map[string]any)
	if !ok {
		t.Fatal("swagger definitions are missing web.tokenResponse")
	}
	wantTokenProperties := []string{"access_token", "token_type", "expires_in", "scope", "refresh_token"}
	tokenProperties := tokenSchema["properties"].(map[string]any)
	for _, property := range wantTokenProperties {
		if _, ok := tokenProperties[property]; !ok {
			t.Errorf("tokenResponse is missing %s", property)
		}
	}
	if len(tokenProperties) != len(wantTokenProperties) {
		t.Errorf("tokenResponse has %d properties, want exactly %d (%v); the credential response is closed",
			len(tokenProperties), len(wantTokenProperties), wantTokenProperties)
	}
	// access_token and expires_in are absent together from a recovery whose
	// access credential has expired (issue #233); the rest always appear.
	wantRequired := []string{"refresh_token", "scope", "token_type"}
	var tokenRequired []string
	for _, name := range tokenSchema["required"].([]any) {
		tokenRequired = append(tokenRequired, name.(string))
	}
	slices.Sort(tokenRequired)
	if !slices.Equal(tokenRequired, wantRequired) {
		t.Errorf("tokenResponse required fields = %v, want exactly %v", tokenRequired, wantRequired)
	}
	// "without realistic secrets": no example value may look like a usable
	// credential, and the documented lifetime is the real one hour.
	for _, credential := range []string{"access_token", "refresh_token"} {
		property := tokenProperties[credential].(map[string]any)
		if _, hasExample := property["example"]; hasExample {
			t.Errorf("tokenResponse.%s documents an example value %v; a published contract must carry no credential-shaped string", credential, property["example"])
		}
	}
	if got := tokenProperties["expires_in"].(map[string]any)["example"]; got != float64(3600) {
		t.Errorf("tokenResponse.expires_in example = %v, want 3600", got)
	}
	tokenDescription, _ := tokenPost["description"].(string)
	for _, phrase := range []string{"flip-runelite", "grant_type=refresh_token", "revokes its whole session", "no scope",
		"ORIGINAL refresh_request_id", "less than 24 hours old", "omits access_token and expires_in", "503 temporarily_unavailable"} {
		if !strings.Contains(tokenDescription, phrase) {
			t.Errorf("POST /api/auth/token description does not state %q: %q", phrase, tokenDescription)
		}
	}

	// Refresh-credential logout (issue #236): the same form grammar and OAuth
	// error schema, no security requirement, and an empty 200 for every
	// well-formed credential.
	revokePath, ok := paths["/api/auth/revoke"].(map[string]any)
	if !ok || revokePath["post"] == nil {
		t.Fatal("swagger paths are missing POST /api/auth/revoke")
	}
	revokePost := revokePath["post"].(map[string]any)
	if consumes, _ := revokePost["consumes"].([]any); len(consumes) != 1 || consumes[0] != "application/x-www-form-urlencoded" {
		t.Errorf("POST /api/auth/revoke consumes = %v, want only the form encoding", revokePost["consumes"])
	}
	var revokeParamNames []string
	for _, parameter := range revokePost["parameters"].([]any) {
		p, _ := parameter.(map[string]any)
		if p["in"] != "formData" {
			t.Errorf("POST /api/auth/revoke documents a %v parameter %v", p["in"], p["name"])
		}
		name, _ := p["name"].(string)
		revokeParamNames = append(revokeParamNames, name)
	}
	slices.Sort(revokeParamNames)
	if want := []string{"client_id", "token", "token_type_hint"}; !slices.Equal(revokeParamNames, want) {
		t.Errorf("POST /api/auth/revoke parameters = %v, want exactly %v", revokeParamNames, want)
	}
	revokeResponses := revokePost["responses"].(map[string]any)
	if ok200, _ := revokeResponses["200"].(map[string]any); ok200 == nil || ok200["schema"] != nil {
		t.Errorf("POST /api/auth/revoke 200 = %v, want a documented response with no body", revokeResponses["200"])
	}
	for _, status := range []string{"400", "401", "413", "415", "429", "500"} {
		response, ok := revokeResponses[status].(map[string]any)
		if !ok {
			t.Errorf("POST /api/auth/revoke does not document its %s response", status)
			continue
		}
		schema, _ := response["schema"].(map[string]any)
		if schema["$ref"] != "#/definitions/web.oauthErrorBody" {
			t.Errorf("POST /api/auth/revoke %s schema = %v, want the OAuth error schema", status, schema)
		}
	}
	if _, secured := revokePost["security"]; secured {
		t.Error("POST /api/auth/revoke documents a security requirement; the refresh credential is the only one it accepts")
	}
	revokeDescription, _ := revokePost["description"].(string)
	for _, phrase := range []string{"flip-runelite", "consumed predecessor", "no access credential", "only the family",
		"same empty 200"} {
		if !strings.Contains(revokeDescription, phrase) {
			t.Errorf("POST /api/auth/revoke description does not state %q: %q", phrase, revokeDescription)
		}
	}

	securityDefinitions, ok := checkedIn.(map[string]any)["securityDefinitions"].(map[string]any)
	if !ok || securityDefinitions["BrowserSession"] == nil {
		t.Fatal("swagger securityDefinitions are missing BrowserSession")
	}
	browserSession, ok := securityDefinitions["BrowserSession"].(map[string]any)
	if !ok || browserSession["type"] != "apiKey" || browserSession["in"] != "header" || browserSession["name"] != "Cookie" {
		t.Errorf("BrowserSession = %v, want Swagger 2.0 Cookie-header apiKey", browserSession)
	}
	// Issue #93 wires up the bearer verifier: PluginBearer is now a real
	// scheme, documented as an apiKey in the Authorization header (Swagger
	// 2.0 cannot express "Bearer <token>" natively either).
	pluginBearer, ok := securityDefinitions["PluginBearer"].(map[string]any)
	if !ok || pluginBearer["type"] != "apiKey" || pluginBearer["in"] != "header" || pluginBearer["name"] != "Authorization" {
		t.Errorf("PluginBearer = %v, want Swagger 2.0 Authorization-header apiKey", pluginBearer)
	}

	// Generated operations may describe only paths actually present in this
	// build's centralized route registry. This prevents a future/final API
	// inventory from leaking into today's document merely because it appears
	// in plans/userlogin/contracts/api.md.
	s := newTestServer(t, nil, nil)
	for route, methods := range paths {
		for method := range methods.(map[string]any) {
			pattern := strings.ToUpper(method) + " " + route
			if _, registered := s.policies[pattern]; !registered {
				t.Errorf("swagger documents %s, but this build does not register it", pattern)
			}
		}
	}
}

// browserSessionRegenerateHint is the one fix for every failure below: the
// spec is generated from the @-annotations, so no hand-edit of swagger.json
// can resolve a mismatch this test reports.
const browserSessionRegenerateHint = "add `// @Security BrowserSession` above the handler's @Router line and regenerate with go generate ./cmd/flip"

// pluginBearerRegenerateHint is browserSessionRegenerateHint's PluginBearer
// counterpart (issue #93).
const pluginBearerRegenerateHint = "add `// @Security PluginBearer` above the handler's @Router line and regenerate with go generate ./cmd/flip"

// documentsSecurityScheme reports whether spec's operation at method+path
// carries security: [{scheme: []}] as one of (possibly several) independent
// requirement objects, and whether the operation is documented at all.
func documentsSecurityScheme(spec map[string]any, method, path, scheme string) (secured, documented bool) {
	paths, ok := spec["paths"].(map[string]any)
	if !ok {
		return false, false
	}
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
		requirementScheme, _ := requirement.(map[string]any)
		if _, ok := requirementScheme[scheme]; ok {
			return true, true
		}
	}
	return false, true
}

func loadSwaggerSpec(t *testing.T) map[string]any {
	t.Helper()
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
	return spec
}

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
// Scoped to BrowserSession, which is now the documented requirement of
// policies: PolicyBrowser (a live cookie session, pending Accounts
// included), PolicyVerifiedBrowser (the same cookie plus a verified active
// Account -- an additional constraint on the same credential, spelled out in
// each operation's @Description rather than as a second Swagger 2.0 scheme,
// which cannot express it), and PolicyBrowserOrPlugin (issue #93's
// GET /api/me, which accepts a Browser cookie as one of two independent
// credentials -- see TestPluginRoutesDocumentThePluginBearerRequirement for
// its other half). Page policies are not JSON API operations and Swagger's
// own operational routes do not describe themselves in the generated
// document, so neither belongs in this check.
func TestBrowserRoutesDocumentTheBrowserSessionRequirement(t *testing.T) {
	spec := loadSwaggerSpec(t)
	s := newTestServer(t, nil, nil)

	// undocumented collects cookie-authenticated JSON API patterns the spec
	// does not describe at all. Page and Swagger-serving policies are excluded
	// above by design, so the legitimate set is only the unscoped aliases of
	// Portfolio routes, which are documented under their Character.
	var undocumented []string
	for pattern, policy := range s.policies {
		method, path, ok := strings.Cut(pattern, " ")
		if !ok {
			t.Errorf("route pattern %q is not %q", pattern, "METHOD /path")
			continue
		}
		cookieChecked := policy == PolicyBrowser || policy == PolicyVerifiedBrowser || policy == PolicyBrowserOrPlugin || policy == PolicyBrowserOrPluginScope
		secured, documented := documentsSecurityScheme(spec, method, path, "BrowserSession")
		switch {
		case cookieChecked && !documented:
			undocumented = append(undocumented, pattern)
		case cookieChecked && !secured:
			t.Errorf("route %q is %v but its swagger operation documents no BrowserSession requirement; %s", pattern, policy, browserSessionRegenerateHint)
		case !cookieChecked && secured:
			t.Errorf("route %q is %v but its swagger operation documents a BrowserSession requirement; the spec must not promise credentials the policy registry does not check", pattern, policy)
		}
	}

	slices.Sort(undocumented)
	if want := unscopedPortfolioAliases(s, undocumented); !slices.Equal(undocumented, want) {
		t.Errorf("cookie-authenticated routes absent from swagger.json = %v, want exactly %v; %s", undocumented, want, browserSessionRegenerateHint)
	}
}

// TestPluginRoutesDocumentThePluginBearerRequirement is
// TestBrowserRoutesDocumentTheBrowserSessionRequirement's counterpart for
// issue #93's bearer scheme: every PolicyPlugin route (the fixed-scope
// offer-upload routes), PolicyBrowserOrPlugin's GET /api/me (any scope) and
// PolicyPluginSession's Character detection must document a PluginBearer
// requirement, and no other route may -- a
// route the policy registry does not check a bearer token for must not
// promise a generated client that it accepts one.
func TestPluginRoutesDocumentThePluginBearerRequirement(t *testing.T) {
	spec := loadSwaggerSpec(t)
	s := newTestServer(t, nil, nil)

	var undocumented []string
	for pattern, policy := range s.policies {
		method, path, ok := strings.Cut(pattern, " ")
		if !ok {
			continue
		}
		bearerChecked := policy == PolicyPlugin || policy == PolicyBrowserOrPlugin || policy == PolicyBrowserOrPluginScope ||
			policy == PolicyPluginSession
		secured, documented := documentsSecurityScheme(spec, method, path, "PluginBearer")
		switch {
		case bearerChecked && !documented:
			undocumented = append(undocumented, pattern)
		case bearerChecked && !secured:
			t.Errorf("route %q is %v but its swagger operation documents no PluginBearer requirement; %s", pattern, policy, pluginBearerRegenerateHint)
		case !bearerChecked && secured:
			t.Errorf("route %q is %v but its swagger operation documents a PluginBearer requirement; the spec must not promise credentials the policy registry does not check", pattern, policy)
		}
	}

	slices.Sort(undocumented)
	if want := unscopedPortfolioAliases(s, undocumented); !slices.Equal(undocumented, want) {
		t.Errorf("Plugin-authenticated routes absent from swagger.json = %v, want exactly %v; %s", undocumented, want, pluginBearerRegenerateHint)
	}
}

// unscopedPortfolioAliases keeps the patterns of candidates that are the
// unscoped spelling of a registered Character route with the same policy and
// Plugin scope: the only routes the spec leaves out.
func unscopedPortfolioAliases(s *Server, candidates []string) []string {
	aliases := []string{}
	for _, pattern := range candidates {
		method, path, _ := strings.Cut(pattern, " ")
		rest, ok := strings.CutPrefix(path, "/api/")
		if !ok {
			continue
		}
		scoped := method + " /api/characters/{character_id}/" + rest
		policy, registered := s.policies[scoped]
		if registered && policy == s.policies[pattern] && s.pluginScopes[scoped] == s.pluginScopes[pattern] {
			aliases = append(aliases, pattern)
		}
	}
	return aliases
}

// TestOfferDocMirrorsTheServedOfferShape closes the one gap the generated
// spec cannot close by itself. docs_types.go's types exist to be reflected
// on by swag, and OfferDoc mirrors offerJSON -- the struct GET /api/offers
// actually serializes -- field for field. Nothing but this test connects
// them, so a field added, renamed or retyped on one side would leave the
// published contract quietly describing a response the server no longer
// sends.
//
// It compares json tags in ORDER: the two are meant to be read side by
// side, and a reviewer checking that they agree should not have to sort
// them mentally first.
func TestOfferDocMirrorsTheServedOfferShape(t *testing.T) {
	jsonTags := func(v any) []string {
		typ := reflect.TypeOf(v)
		tags := make([]string, 0, typ.NumField())
		for i := 0; i < typ.NumField(); i++ {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			tags = append(tags, name)
		}
		return tags
	}
	served, documented := jsonTags(offerJSON{}), jsonTags(OfferDoc{})
	if !slices.Equal(served, documented) {
		t.Errorf("OfferDoc fields = %v, but GET /api/characters/{character_id}/offers serializes %v;\n"+
			"the documentation type must mirror offerJSON exactly, then regenerate with go generate ./cmd/flip",
			documented, served)
	}

	// The wire shape is closed: an omitempty on a nullable field would make
	// it disappear from a response instead of appearing as null, which
	// api.md forbids ("nullable fields are present as null").
	offerType := reflect.TypeOf(offerJSON{})
	for i := 0; i < offerType.NumField(); i++ {
		field := offerType.Field(i)
		if strings.Contains(field.Tag.Get("json"), ",omitempty") {
			t.Errorf("offerJSON.%s is omitempty; every Offer field must be present, null included", field.Name)
		}
	}
}

// TestRecommendationsDocMatchesTheServedContract pins issue #158's documented
// request and response against what POST /api/characters/{character_id}/recommendations accepts and
// sends, plus issue #159's required Idempotency-Key, 409 and 429: the documented body members are exactly the ones the strict decoder
// accepts (gold and slots required), and the documented response schemas
// name exactly the served structs' fields, every one required.
func TestRecommendationsDocMatchesTheServedContract(t *testing.T) {
	spec := loadSwaggerSpec(t)
	definitions := spec["definitions"].(map[string]any)
	propertyNames := func(name string) (props, required []string) {
		schema, ok := definitions[name].(map[string]any)
		if !ok {
			t.Fatalf("swagger definitions are missing %s", name)
		}
		for p := range schema["properties"].(map[string]any) {
			props = append(props, p)
		}
		for _, r := range schema["required"].([]any) {
			required = append(required, r.(string))
		}
		slices.Sort(props)
		slices.Sort(required)
		return props, required
	}
	jsonNames := func(v any) []string {
		typ := reflect.TypeOf(v)
		names := make([]string, 0, typ.NumField())
		for i := 0; i < typ.NumField(); i++ {
			name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			names = append(names, name)
		}
		slices.Sort(names)
		return names
	}

	operation, ok := spec["paths"].(map[string]any)["/api/characters/{character_id}/recommendations"].(map[string]any)["post"].(map[string]any)
	if !ok {
		t.Fatal("swagger paths are missing POST /api/characters/{character_id}/recommendations")
	}
	for _, status := range []string{"200", "400", "401", "403", "409", "413", "422", "429", "500", "503"} {
		if _, ok := operation["responses"].(map[string]any)[status]; !ok {
			t.Errorf("POST /api/characters/{character_id}/recommendations documents no %s response", status)
		}
	}
	// Issue #159: the Idempotency-Key header is documented and required.
	documentedKey := false
	for _, raw := range operation["parameters"].([]any) {
		param := raw.(map[string]any)
		if param["in"] == "header" && param["name"] == idempotencyKeyHeader {
			documentedKey = param["required"] == true
		}
	}
	if !documentedKey {
		t.Errorf("POST /api/characters/{character_id}/recommendations does not document a required %s header", idempotencyKeyHeader)
	}

	props, required := propertyNames("web.RecommendationRequestDoc")
	if want := jsonNames(RecommendationRequestDoc{}); !slices.Equal(props, want) {
		t.Errorf("request doc properties = %v, want %v", props, want)
	}
	if !slices.Equal(required, []string{"active_offers", "f2p_world", "gold", "membership", "slots"}) {
		t.Errorf("request doc required = %v, want active_offers, gold and slots", required)
	}
	s := newTestServer(t, nil, nil)
	if _, detail, ok := s.decodeRecommendationRequest([]byte(`{"active_offers":[],"gold":1,"slots":1,"membership":"member","f2p_world":false,"skip":[2],"holding":[3],"horizon_minutes":` +
		strconv.Itoa(s.horizonTiers()[0]) + `}`)); !ok {
		t.Errorf("a body with every documented member was refused: %s", detail)
	}

	for name, served := range map[string]any{
		"web.recommendationResponse": recommendationResponse{},
		"web.recommendationItem":     recommendationItem{},
	} {
		props, required := propertyNames(name)
		want := jsonNames(served)
		if !slices.Equal(props, want) || !slices.Equal(required, want) {
			t.Errorf("%s properties = %v, required = %v, want exactly %v", name, props, required, want)
		}
	}
}
