package proxy

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/codex2api/internal/purgeprompt"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// newPurgeTestHandler builds a handler whose store publishes one policy for the
// given API key. The store is the only wiring the request path needs, which is
// what makes this test independent of the database.
func newPurgeTestHandler(t *testing.T, apiKeyID int64, policy database.PurgePolicy) *Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store := auth.NewStore(nil, nil, &database.SystemSettings{MaxConcurrency: 1, TestConcurrency: 1})
	store.PublishPurgePolicyForTest(apiKeyID, policy)
	return NewHandler(store, nil, nil, nil)
}

func purgeTestContext(apiKeyID int64, path string) *gin.Context {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, path, nil)
	if apiKeyID != 0 {
		c.Set(contextAPIKeyID, apiKeyID)
	}
	return c
}

func TestApplyPurgePolicyChatEnforce(t *testing.T) {
	handler := newPurgeTestHandler(t, 42, database.PurgePolicy{
		APIKeyID: 42,
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Gateway policy: answer in Simplified Chinese.",
	})
	c := purgeTestContext(42, "/v1/chat/completions")
	body := []byte(`{"model":"gpt-5.5","messages":[{"role":"user","content":"hi"}]}`)

	rewritten, err := handler.applyPurgePolicy(c, purgeprompt.ProtocolChat, body)
	if err != nil {
		t.Fatalf("applyPurgePolicy: %v", err)
	}
	messages := gjson.GetBytes(rewritten, "messages").Array()
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(messages))
	}
	if messages[0].Get("role").String() != "system" {
		t.Fatalf("first role = %s, want system", messages[0].Get("role").String())
	}
	if !strings.Contains(messages[0].Get("content").String(), "Simplified Chinese") {
		t.Fatalf("policy text missing: %s", rewritten)
	}
}

func TestApplyPurgePolicyShadowKeepsOriginalBody(t *testing.T) {
	handler := newPurgeTestHandler(t, 7, database.PurgePolicy{
		APIKeyID: 7,
		Enabled:  true,
		Mode:     database.PurgePolicyModeShadow,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Shadow only.",
	})
	c := purgeTestContext(7, "/v1/chat/completions")
	body := []byte(`{"model":"gpt-5.5","messages":[{"role":"user","content":"hi"}]}`)

	var logs bytes.Buffer
	previousWriter := log.Writer()
	log.SetOutput(&logs)
	rewritten, err := handler.applyPurgePolicy(c, purgeprompt.ProtocolChat, body)
	invalidBody := []byte(`[]`)
	invalidForwarded, invalidErr := handler.applyPurgePolicy(c, purgeprompt.ProtocolChat, invalidBody)
	log.SetOutput(previousWriter)
	if err != nil {
		t.Fatalf("applyPurgePolicy: %v", err)
	}
	if string(rewritten) != string(body) {
		t.Fatalf("shadow mode rewrote the body: %s", rewritten)
	}
	if !bytes.Equal(invalidForwarded, invalidBody) || invalidErr != nil {
		t.Fatalf("shadow transform failure changed the request: %s, %v", invalidForwarded, invalidErr)
	}
	if logged := logs.String(); !strings.Contains(logged, "mode=shadow api_key_id=7 policy_key_id=7") ||
		!strings.Contains(logged, "would_apply=true") || !strings.Contains(logged, purgeprompt.ErrBodyNotObject.Error()) ||
		strings.Contains(logged, "Shadow only.") {
		t.Fatalf("unexpected shadow logs: %s", logged)
	}
}

func TestApplyPurgePolicyUnboundKeyIsUntouched(t *testing.T) {
	handler := newPurgeTestHandler(t, 1, database.PurgePolicy{
		APIKeyID: 1,
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Template: "Only for key 1.",
	})
	c := purgeTestContext(999, "/v1/chat/completions")
	body := []byte(`{"model":"gpt-5.5","messages":[{"role":"user","content":"hi"}]}`)

	rewritten, err := handler.applyPurgePolicy(c, purgeprompt.ProtocolChat, body)
	if err != nil {
		t.Fatalf("applyPurgePolicy: %v", err)
	}
	if string(rewritten) != string(body) {
		t.Fatalf("unbound key was rewritten: %s", rewritten)
	}
}

func TestApplyPurgePolicyInactiveRowsBeatGlobalDefault(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := auth.NewStore(nil, nil, &database.SystemSettings{MaxConcurrency: 1, TestConcurrency: 1})
	store.PublishPurgePolicyForTest(0, database.PurgePolicy{
		APIKeyID: 0,
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Template: "Global default.",
	})
	store.PublishPurgePolicyForTest(5, database.PurgePolicy{
		Enabled:  true,
		Mode:     database.PurgePolicyModeOff,
		Template: "Off policy.",
	})
	store.PublishPurgePolicyForTest(7, database.PurgePolicy{
		Enabled:  false,
		Mode:     database.PurgePolicyModeEnforce,
		Template: "Disabled policy.",
	})
	store.PublishPurgePolicyForTest(8, database.PurgePolicy{
		Enabled:  true,
		Mode:     "unknown",
		Template: "Unsupported mode.",
	})
	handler := NewHandler(store, nil, nil, nil)

	body := []byte(`{"model":"gpt-5.5","input":"hi"}`)
	for _, apiKeyID := range []int64{5, 7, 8} {
		c := purgeTestContext(apiKeyID, "/v1/responses")
		rewritten, err := handler.applyPurgePolicy(c, purgeprompt.ProtocolResponses, body)
		if err != nil || !bytes.Equal(rewritten, body) {
			t.Fatalf("inactive key %d changed the body: %s, %v", apiKeyID, rewritten, err)
		}
	}

	other := purgeTestContext(6, "/v1/responses")
	rewritten, err := handler.applyPurgePolicy(other, purgeprompt.ProtocolResponses, body)
	if err != nil {
		t.Fatalf("applyPurgePolicy: %v", err)
	}
	if !strings.Contains(gjson.GetBytes(rewritten, "instructions").String(), "Global default") {
		t.Fatalf("global default did not apply: %s", rewritten)
	}
}

func TestApplyPurgePolicyIsIdempotentAcrossRetries(t *testing.T) {
	handler := newPurgeTestHandler(t, 11, database.PurgePolicy{
		APIKeyID: 11,
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Template: "Retry-safe policy.",
	})
	c := purgeTestContext(11, "/v1/responses")
	body := []byte(`{"model":"gpt-5.5","input":"hi"}`)

	first, err := handler.applyPurgePolicy(c, purgeprompt.ProtocolResponses, body)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	// A retry re-runs against the original body, never the rewritten one.
	second, err := handler.applyPurgePolicy(c, purgeprompt.ProtocolResponses, body)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if string(first) != string(second) {
		t.Fatalf("retry produced a different body")
	}
	if count := strings.Count(gjson.GetBytes(second, "instructions").String(), purgeprompt.DefaultMarker); count != 1 {
		t.Fatalf("marker count = %d, want 1", count)
	}
}

func TestApplyPurgePolicyEnforceFailureIsSurfaced(t *testing.T) {
	handler := newPurgeTestHandler(t, 3, database.PurgePolicy{
		APIKeyID: 3,
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Template: "Broken body test.",
	})
	c := purgeTestContext(3, "/v1/chat/completions")
	if _, err := handler.applyPurgePolicy(c, purgeprompt.ProtocolChat, []byte(`[1,2,3]`)); err == nil {
		t.Fatal("expected a transform error for a non-object body")
	}
}

func TestApplyPurgePolicyReusesRenderedTemplateAtSizeLimit(t *testing.T) {
	template := strings.Repeat("a", purgeprompt.MaxTemplateBytes)
	preview, err := purgeprompt.Render(template, "", "")
	if err != nil {
		t.Fatal(err)
	}
	handler := newPurgeTestHandler(t, 13, database.PurgePolicy{
		Enabled: true, Mode: database.PurgePolicyModeEnforce, Template: template,
	})
	c := purgeTestContext(13, "/v1/responses")
	rewritten, err := handler.applyPurgePolicy(c, purgeprompt.ProtocolResponses, []byte(`{"input":"hi"}`))
	if err != nil || gjson.GetBytes(rewritten, "instructions").String() != preview {
		t.Fatalf("maximum-length template did not match preview: %v", err)
	}
}
