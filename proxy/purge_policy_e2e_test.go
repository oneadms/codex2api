package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/config"
	"github.com/codex2api/database"
	"github.com/codex2api/internal/purgeprompt"
	"github.com/codex2api/security/promptfilter"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/tidwall/gjson"
)

const purgeE2EResponse = `{"id":"resp_purge","object":"response","status":"completed","model":"gpt-5.5","output":[{"id":"msg_purge","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`
const purgeE2ECompletion = `data: {"type":"response.completed","response":` + purgeE2EResponse + "}\n\n"

func newPurgeE2EUpstream(t *testing.T) (*httptest.Server, chan []byte) {
	t.Helper()
	bodies := make(chan []byte, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		if gjson.GetBytes(body, "stream").Bool() {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, purgeE2ECompletion)
		} else {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, purgeE2EResponse)
		}
	}))
	t.Cleanup(server.Close)
	return server, bodies
}

func purgeE2EHandler(t *testing.T, upstreamURL string, policy database.PurgePolicy) *Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store := auth.NewStore(nil, nil, &database.SystemSettings{MaxConcurrency: 2, MaxRetries: 0, MaxRateLimitRetries: 0, TestModel: "gpt-5.5"})
	t.Cleanup(store.Stop)
	store.AddAccount(&auth.Account{
		DBID:         1,
		UpstreamType: auth.UpstreamOpenAIResponses,
		BaseURL:      upstreamURL,
		APIKey:       "relay-test",
		PlanType:     "api",
		Models:       []string{"gpt-5.5"},
	})
	store.PublishPurgePolicyForTest(0, policy)
	return NewHandler(store, nil, &config.Config{AllowAnonymousV1: true}, nil)
}

func awaitPurgeBody(t *testing.T, bodies chan []byte) []byte {
	t.Helper()
	select {
	case body := <-bodies:
		return body
	default:
		t.Fatal("upstream never received a request")
		return nil
	}
}

func TestPurgePolicyReachesUpstreamBody(t *testing.T) {
	upstream, bodies := newPurgeE2EUpstream(t)
	handler := purgeE2EHandler(t, upstream.URL, database.PurgePolicy{
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Gateway policy: answer in Simplified Chinese.",
	})
	router := gin.New()
	handler.RegisterRoutes(router)
	server := httptest.NewServer(router)
	defer server.Close()

	payload := `{"model":"gpt-5.5","instructions":"client rule","input":[{"role":"user","content":"hi"}]}`
	response, err := http.Post(server.URL+"/v1/responses", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer response.Body.Close()
	if body, err := io.ReadAll(response.Body); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("responses: status %d, body %s, read error %v", response.StatusCode, body, err)
	}

	body := awaitPurgeBody(t, bodies)
	instructions := gjson.GetBytes(body, "instructions").String()
	if !strings.Contains(instructions, "client rule") {
		t.Fatalf("client instructions were dropped upstream: %q", instructions)
	}
	if !strings.Contains(instructions, "Simplified Chinese") {
		t.Fatalf("policy never reached the upstream: %q", instructions)
	}
	if count := strings.Count(instructions, purgeprompt.DefaultMarker); count != 1 {
		t.Fatalf("marker count upstream = %d, want 1", count)
	}
}

func TestPurgePolicyShadowLeavesUpstreamBodyAlone(t *testing.T) {
	upstream, bodies := newPurgeE2EUpstream(t)
	handler := purgeE2EHandler(t, upstream.URL, database.PurgePolicy{
		Enabled:  true,
		Mode:     database.PurgePolicyModeShadow,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Shadow policy text.",
	})
	router := gin.New()
	handler.RegisterRoutes(router)
	server := httptest.NewServer(router)
	defer server.Close()

	payload := `{"model":"gpt-5.5","input":[{"role":"user","content":"hi"}]}`
	response, err := http.Post(server.URL+"/v1/responses", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer response.Body.Close()
	if body, err := io.ReadAll(response.Body); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("shadow responses: status %d, body %s, read error %v", response.StatusCode, body, err)
	}

	body := awaitPurgeBody(t, bodies)
	if strings.Contains(string(body), "Shadow policy text") {
		t.Fatalf("shadow mode reached the upstream: %s", body)
	}
}

func TestPurgePolicyReachesUpstreamBodyOnChat(t *testing.T) {
	upstream, bodies := newPurgeE2EUpstream(t)
	handler := purgeE2EHandler(t, upstream.URL, database.PurgePolicy{
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Chat policy: answer in Simplified Chinese.",
	})
	router := gin.New()
	handler.RegisterRoutes(router)
	server := httptest.NewServer(router)
	defer server.Close()

	payload := `{"model":"gpt-5.5","messages":[{"role":"system","content":"client sys"},{"role":"user","content":"hi"}]}`
	response, err := http.Post(server.URL+"/v1/chat/completions", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer response.Body.Close()
	if body, err := io.ReadAll(response.Body); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("chat: status %d, body %s, read error %v", response.StatusCode, body, err)
	}

	body := awaitPurgeBody(t, bodies)
	raw := string(body)
	if !strings.Contains(raw, "client sys") {
		t.Fatalf("client system prompt was dropped upstream: %s", raw)
	}
	if !strings.Contains(raw, "Chat policy") {
		t.Fatalf("policy never reached the upstream: %s", raw)
	}
	if !strings.Contains(raw, purgeprompt.DefaultMarker) {
		t.Fatalf("marker missing upstream: %s", raw)
	}
}

func TestPurgePolicyReachesUpstreamBodyOnAnthropic(t *testing.T) {
	upstream, bodies := newPurgeE2EUpstream(t)
	handler := purgeE2EHandler(t, upstream.URL, database.PurgePolicy{
		Enabled:  true,
		Mode:     database.PurgePolicyModeEnforce,
		Target:   database.PurgePolicyTargetSystem,
		Template: "Anthropic policy: answer in Simplified Chinese.",
	})
	router := gin.New()
	handler.RegisterRoutes(router)
	server := httptest.NewServer(router)
	defer server.Close()

	payload := `{"model":"gpt-5.5","max_tokens":64,"system":"client sys","messages":[{"role":"user","content":"hi"}]}`
	response, err := http.Post(server.URL+"/v1/messages", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer response.Body.Close()
	if body, err := io.ReadAll(response.Body); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("messages: status %d, body %s, read error %v", response.StatusCode, body, err)
	}

	body := awaitPurgeBody(t, bodies)
	raw := string(body)
	if !strings.Contains(raw, "client sys") {
		t.Fatalf("client system prompt was dropped upstream: %s", raw)
	}
	if !strings.Contains(raw, "Anthropic policy") {
		t.Fatalf("policy never reached the upstream: %s", raw)
	}
}

func TestPurgePolicyReachesUpstreamBodyOnWebSocket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	bodies := make(chan []byte, 1)
	previousExec := WebsocketExecuteFunc
	t.Cleanup(func() { WebsocketExecuteFunc = previousExec })
	WebsocketExecuteFunc = func(_ context.Context, _ *auth.Account, body []byte, _, _, _ string, _ *DeviceProfileConfig, _ http.Header, _ string) (*http.Response, error) {
		bodies <- body
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(purgeE2ECompletion))}, nil
	}
	store := newCompactionAffinityStore(&auth.Account{DBID: 1, AccessToken: "ws-test", PlanType: "plus", AccountID: "ws-test"})
	t.Cleanup(store.Stop)
	store.PublishPurgePolicyForTest(0, database.PurgePolicy{
		Enabled: true, Mode: database.PurgePolicyModeEnforce, Template: "WebSocket policy.",
	})
	handler := NewHandler(store, nil, &config.Config{AllowAnonymousV1: true}, nil)
	router := gin.New()
	handler.RegisterRoutes(router)
	server := httptest.NewServer(router)
	defer server.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/v1/responses", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"gpt-5.5","instructions":"client rule","input":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		_, frame, err := conn.ReadMessage()
		if err != nil {
			t.Fatal(err)
		}
		switch gjson.GetBytes(frame, "type").String() {
		case "response.completed":
			instructions := gjson.GetBytes(awaitPurgeBody(t, bodies), "instructions").String()
			if instructions != "client rule\n\nWebSocket policy.\n\n"+purgeprompt.DefaultMarker {
				t.Fatalf("upstream instructions = %q", instructions)
			}
			return
		case "error":
			t.Fatalf("WebSocket error: %s", frame)
		}
	}
}

func TestPurgePolicyReachesCompactUpstream(t *testing.T) {
	bodies := make(chan []byte, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		if !strings.HasSuffix(r.URL.Path, "/responses/compact") {
			http.Error(w, "not compact", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"cmp-purge","object":"response.compaction","output":[{"type":"compaction","encrypted_content":"test-state"}]}`)
	}))
	defer upstream.Close()
	handler := purgeE2EHandler(t, upstream.URL, database.PurgePolicy{
		Enabled: true, Mode: database.PurgePolicyModeEnforce, Template: "Compact policy.",
	})
	router := gin.New()
	handler.RegisterRoutes(router)
	for _, testCase := range []struct{ path, input string }{
		{"/v1/responses/compact", `"hi"`},
		{"/v1/responses", `[{"role":"user","content":"hi"},{"type":"compaction_trigger"}]`},
	} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, testCase.path, strings.NewReader(`{"model":"gpt-5.5","instructions":"client rule","input":`+testCase.input+`}`))
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", testCase.path, recorder.Code, recorder.Body.String())
		}
		instructions := gjson.GetBytes(awaitPurgeBody(t, bodies), "instructions").String()
		if instructions != "client rule\n\nCompact policy.\n\n"+purgeprompt.DefaultMarker {
			t.Fatalf("%s: upstream instructions = %q", testCase.path, instructions)
		}
	}
}

func TestPurgePolicyReachesGeminiUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	bodies := make(chan []byte, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, geminiStreamTestAnswer)
	}))
	t.Cleanup(upstream.Close)
	previousEndpoints := antigravityOAuthEndpointBases
	antigravityOAuthEndpointBases = []string{upstream.URL}
	t.Cleanup(func() { antigravityOAuthEndpointBases = previousEndpoints })
	store := newCompactionAffinityStore(&auth.Account{
		DBID: 1, UpstreamType: auth.UpstreamAntigravity, AccessToken: "test-token", AntigravityProjectID: "test-project",
		Models: []string{"gemini-3.7-flash-tiered"}, Status: auth.StatusReady,
	})
	t.Cleanup(store.Stop)
	store.PublishPurgePolicyForTest(0, database.PurgePolicy{
		Enabled: true, Mode: database.PurgePolicyModeEnforce, Template: "Gateway rule.",
	})
	handler := NewHandler(store, nil, &config.Config{AllowAnonymousV1: true}, nil)
	router := gin.New()
	handler.RegisterRoutes(router)
	payload := `{"systemInstruction":{"parts":[{"text":"camel rule"}]},"system_instruction":{"parts":[{"text":"client rule"}]},"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-3.7-flash-low:generateContent", strings.NewReader(payload)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("gemini: status %d: %s", recorder.Code, recorder.Body.String())
	}
	parts := gjson.GetBytes(awaitPurgeBody(t, bodies), "request.systemInstruction.parts").Array()
	if len(parts) != 2 || parts[0].Get("text").String() != "client rule" || parts[1].Get("text").String() != "Gateway rule.\n\n"+purgeprompt.DefaultMarker {
		t.Fatalf("upstream system instruction parts = %v", parts)
	}
}

func TestPurgePolicyChatRunsBeforePromptFilter(t *testing.T) {
	upstream, bodies := newPurgeE2EUpstream(t)
	handler := purgeE2EHandler(t, upstream.URL, database.PurgePolicy{
		Enabled: true, Mode: database.PurgePolicyModeEnforce, Template: "blocked-content",
	})
	db, err := database.New("sqlite", filepath.Join(t.TempDir(), "purge-audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	handler.db = db
	filter := newConfiguredLocalBlockMessageHandler("Blocked by Example Gateway").store.GetPromptFilterConfig()
	filter.Advanced.Guard.Layers.System.Mode = promptfilter.GuardModeShadow
	filter.Advanced.Guard.Performance.AsyncShadowAuxiliaryEnabled = false
	handler.store.SetPromptFilterConfig(filter)
	router := gin.New()
	handler.RegisterRoutes(router)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gpt-5.5","messages":[{"role":"user","content":"hello"}]}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("chat: status %d: %s", recorder.Code, recorder.Body.String())
	}
	_ = awaitPurgeBody(t, bodies)
	waitPromptFilterAuditIdle(t, db)
	logs, err := db.ListPromptFilterLogs(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range logs {
		if entry.Endpoint == "/v1/chat/completions" && entry.Action == promptfilter.ActionAllow && strings.Contains(entry.MatchedPatterns, "custom_message_block") {
			return
		}
	}
	t.Fatalf("no audit match for the injected system text: %+v", logs)
}
