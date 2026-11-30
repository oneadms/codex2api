package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/codex2api/internal/purgeprompt"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// TraeCN is the channel this port was asked for, and it has a property the other
// channels do not: the gateway rewrites the canonical Responses body into a
// Trae chat payload before forwarding, turning `instructions` into a
// `messages[].role=system` entry. An injection that only lives in `instructions`
// would therefore never reach the upstream on this channel.
//
// So the assertion here is on the body Trae actually receives, not on the body
// this gateway accepted.

func newPurgeTraeCNHandler(t *testing.T, policy database.PurgePolicy, seen *[][]byte) *Handler {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*seen = append(*seen, body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: output\ndata: {\"type\":\"text\",\"content\":\"reply\"}\n\nevent: done\ndata: {\"finish_reason\":\"stop\"}\n\n")
	}))
	t.Cleanup(upstream.Close)

	store := auth.NewStore(nil, nil, &database.SystemSettings{MaxConcurrency: 1, MaxRetries: 0})
	t.Cleanup(store.Stop)
	store.AddAccount(&auth.Account{
		DBID: 91080, UpstreamType: auth.UpstreamTraeCN,
		AccessToken: "AT", RefreshToken: "RT", ExpiresAt: time.Now().Add(time.Hour),
		TraeCNHost: upstream.URL,
	})
	policy.APIKeyID = 0
	store.PublishPurgePolicyForTest(0, policy)
	return NewHandler(store, nil, nil, nil)
}

func invokePurgeTraeCN(t *testing.T, handler *Handler, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return invokeResponsesHandlerWithContext(t, func(c *gin.Context) {
		c.Set(contextAPIKeyRow, &database.APIKeyRow{
			ID:     92000,
			Limits: database.APIKeyLimits{UpstreamChannel: database.UpstreamChannelTraeCN},
		})
	}, handler.Responses, raw)
}

// systemTextOf returns every system message Trae received, joined. The Trae
// payload carries instructions as a system message, and a client may already
// have sent one, so the check has to look at all of them.
func systemTextOf(t *testing.T, body []byte) string {
	t.Helper()
	parts := make([]string, 0, 2)
	for _, message := range gjson.GetBytes(body, "messages").Array() {
		if message.Get("role").String() != "system" {
			continue
		}
		for _, part := range message.Get("content").Array() {
			parts = append(parts, part.Get("text").String())
		}
	}
	return strings.Join(parts, "\n")
}

func TestPurgePolicyReachesTraeCNUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	seen := make([][]byte, 0, 1)
	handler := newPurgeTraeCNHandler(t, database.PurgePolicy{
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Trae policy: answer in Simplified Chinese.",
	}, &seen)

	request := map[string]any{
		"model":        "DeepSeek-V4-Pro",
		"stream":       false,
		"instructions": "client rule",
		"input":        "hi",
	}
	recorder := invokePurgeTraeCN(t, handler, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	if len(seen) == 0 {
		t.Fatal("Trae never received a request")
	}

	system := systemTextOf(t, seen[0])
	if !strings.Contains(system, "client rule") {
		t.Fatalf("client instructions were dropped on the Trae path: %q", system)
	}
	if !strings.Contains(system, "Simplified Chinese") {
		t.Fatalf("policy never reached the Trae upstream: %q (body=%s)", system, seen[0])
	}
	if count := strings.Count(system, purgeprompt.DefaultMarker); count != 1 {
		t.Fatalf("marker count = %d, want 1 (system=%q)", count, system)
	}
}

func TestPurgePolicyReachesTraeCNUpstreamOnStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	seen := make([][]byte, 0, 1)
	handler := newPurgeTraeCNHandler(t, database.PurgePolicy{
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Trae stream policy.",
	}, &seen)

	request := map[string]any{"model": "DeepSeek-V4-Pro", "stream": true, "input": "hi"}
	recorder := invokePurgeTraeCN(t, handler, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	if len(seen) == 0 {
		t.Fatal("Trae never received a request")
	}
	if !strings.Contains(systemTextOf(t, seen[0]), "Trae stream policy") {
		t.Fatalf("policy missing on the streaming Trae path: %s", seen[0])
	}
}

func TestPurgePolicyShadowLeavesTraeCNUpstreamAlone(t *testing.T) {
	gin.SetMode(gin.TestMode)
	seen := make([][]byte, 0, 1)
	handler := newPurgeTraeCNHandler(t, database.PurgePolicy{
		Enabled:  true,
		Mode:     database.PurgePolicyModeShadow,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Trae shadow policy.",
	}, &seen)

	request := map[string]any{"model": "DeepSeek-V4-Pro", "stream": false, "input": "hi"}
	recorder := invokePurgeTraeCN(t, handler, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	if len(seen) == 0 {
		t.Fatal("Trae never received a request")
	}
	if strings.Contains(systemTextOf(t, seen[0]), "Trae shadow policy") {
		t.Fatalf("shadow mode reached the Trae upstream: %s", seen[0])
	}
}
