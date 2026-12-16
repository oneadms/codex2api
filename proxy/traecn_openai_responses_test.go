package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestTraeCNChannelUsesOpenAIResponsesAccountAndInjectsInstructions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withPayloadRules(t, `{"override":[{"models":["gpt-4.1-direct"],"params":{"instructions":"TRAECN injected prompt"}}]}`)
	var seenPath, seenAuth string
	var seenBody []byte
	upstream := newOpenAIResponsesSSEUpstream(&seenPath, &seenAuth, &seenBody)
	defer upstream.Close()

	store := newOpenAIResponsesRelayStore(upstream.URL)
	defer store.Stop()
	// 该上游由 TRAECN 页面添加，必须只归 TRAECN 渠道。
	store.FindByID(1).TraeCNUpstream = true
	handler := NewHandler(store, nil, nil, nil)
	request := []byte(`{"model":"gpt-4.1-direct","instructions":"client prompt","input":"Say hi","stream":true}`)
	recorder := invokeResponsesHandlerWithContext(t, func(c *gin.Context) {
		c.Set(contextAPIKeyRow, &database.APIKeyRow{
			ID:     92030,
			Limits: database.APIKeyLimits{UpstreamChannel: database.UpstreamChannelTraeCN},
		})
	}, handler.Responses, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if seenPath != "/v1/responses" || seenAuth != "Bearer sk-direct" {
		t.Fatalf("upstream path=%q auth=%q", seenPath, seenAuth)
	}
	if got := gjson.GetBytes(seenBody, "instructions").String(); got != "TRAECN injected prompt" {
		t.Fatalf("upstream instructions=%q", got)
	}
}

func TestTraeCNChannelRejectsCodexOpenAIResponsesAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var seenPath string
	upstream := newOpenAIResponsesSSEUpstream(&seenPath, new(string), new([]byte))
	defer upstream.Close()

	store := newOpenAIResponsesRelayStore(upstream.URL)
	defer store.Stop()
	handler := NewHandler(store, nil, nil, nil)
	request := []byte(`{"model":"gpt-4.1-direct","input":"Say hi","stream":true}`)
	recorder := invokeResponsesHandlerWithContext(t, func(c *gin.Context) {
		c.Set(contextAPIKeyRow, &database.APIKeyRow{
			ID:     92031,
			Limits: database.APIKeyLimits{UpstreamChannel: database.UpstreamChannelTraeCN},
		})
	}, handler.Responses, request)

	if recorder.Code == http.StatusOK {
		t.Fatalf("Codex 渠道的 Responses 账号不应被 TRAECN Key 调度到, body=%s", recorder.Body.String())
	}
	if seenPath != "" {
		t.Fatalf("upstream 不应被调用, path=%q", seenPath)
	}
}

// 调度器硬门(APIKeyAllowsAccount)与 proxy 渠道过滤必须放行同一批账号，
// 否则 TRAECN 页面添加的 Responses 上游会在最后一层被静默拒掉。
func TestTraeCNChannelSchedulerGateAllowsTraeCNUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var seenPath string
	upstream := newOpenAIResponsesSSEUpstream(&seenPath, new(string), new([]byte))
	defer upstream.Close()

	store := newOpenAIResponsesRelayStore(upstream.URL)
	defer store.Stop()
	account := store.FindByID(1)
	account.TraeCNUpstream = true
	store.SetAPIKeyUpstreamChannel(92032, database.UpstreamChannelTraeCN)
	if !store.APIKeyAllowsAccount(92032, account) {
		t.Fatal("TRAECN key must allow a Responses upstream added in the TRAECN page")
	}
	store.SetAPIKeyUpstreamChannel(92033, database.UpstreamChannelCodex)
	if store.APIKeyAllowsAccount(92033, account) {
		t.Fatal("Codex key must not allow a Responses upstream added in the TRAECN page")
	}

	handler := NewHandler(store, nil, nil, nil)
	request := []byte(`{"model":"gpt-4.1-direct","input":"Say hi","stream":true}`)
	recorder := invokeResponsesHandlerWithContext(t, func(c *gin.Context) {
		c.Set(contextAPIKeyRow, &database.APIKeyRow{
			ID:     92032,
			Limits: database.APIKeyLimits{UpstreamChannel: database.UpstreamChannelTraeCN},
		})
	}, handler.Responses, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if seenPath != "/v1/responses" {
		t.Fatalf("upstream path=%q, want /v1/responses", seenPath)
	}
}

func TestTraeCNPayloadRulesLiftChatSystemPromptForOpenAIResponsesAccount(t *testing.T) {
	withPayloadRules(t, `{"append":[{"params":{"instructions":"injected guard"}}]}`)
	account := &auth.Account{
		UpstreamType: auth.UpstreamOpenAIResponses,
		BaseURL:      "https://responses.example",
		APIKey:       "sk-test",
		Models:       []string{"gpt-4.1-direct"},
	}
	ctx := WithPayloadRuleIdentity(context.Background(), &PayloadRuleIdentity{TraeCNChannel: true})
	body := []byte(`{"model":"gpt-4.1-direct","input":[{"role":"system","content":"client system prompt"},{"role":"user","content":"hello"}]}`)
	got := applyTraeCNPayloadRules(ctx, account, GrokProtocolChatCompletions, body, http.Header{})

	if prompt := gjson.GetBytes(got, "instructions").String(); prompt != "client system prompt\n\ninjected guard" {
		t.Fatalf("instructions=%q", prompt)
	}
	if input := gjson.GetBytes(got, "input").Array(); len(input) != 1 || input[0].Get("role").String() != "user" {
		t.Fatalf("input=%s", gjson.GetBytes(got, "input").Raw)
	}
}

func TestTraeCNGatewayFailuresRetryWithoutPenalizingAccount(t *testing.T) {
	account := &auth.Account{UpstreamType: auth.UpstreamTraeCN, AccessToken: "AT"}
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		retries := 0
		if !shouldRetryTraeCNGatewayStatus(status, &retries, 2) || retries != 1 {
			t.Errorf("status %d did not consume a retry", status)
		}
		if !traeCNNonPenalizingUpstreamFailure(account, status) {
			t.Errorf("status %d should not count against a Trae account", status)
		}
	}
}
// newChatCompletionsSSEUpstream 模拟一个只支持 /v1/chat/completions 的上游，
// 用于覆盖 newapi 实际走的入站协议。
func newChatCompletionsSSEUpstream(seenPath *string, seenAuth *string, seenBody *[]byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seenPath = r.URL.Path
		*seenAuth = r.Header.Get("Authorization")
		*seenBody = readUpstreamRequestBody(r)
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"response.created","response":{"id":"resp_chat_test"}}`,
			`{"type":"response.output_text.delta","delta":"OK"}`,
			`{"type":"response.completed","response":{"id":"resp_chat_test","status":"completed","usage":{"input_tokens":10,"output_tokens":2}}}`,
		}
		for _, event := range events {
			_, _ = io.WriteString(w, "data: "+event+"\n\n")
		}
	}))
}

// newapi 走的是 /v1/chat/completions，与 /v1/responses 是两条独立路径。
// TRAECN Key 在这条路径上必须同样能选中 TRAECN 页面添加的 Responses 上游。
func TestTraeCNChannelChatCompletionsUsesTraeCNUpstreamAndInjects(t *testing.T) {
	gin.SetMode(gin.TestMode)
	withPayloadRules(t, `{"override":[{"models":["gpt-4.1-direct"],"params":{"instructions":"TRAECN injected prompt"}}]}`)
	var seenPath, seenAuth string
	var seenBody []byte
	upstream := newChatCompletionsSSEUpstream(&seenPath, &seenAuth, &seenBody)
	defer upstream.Close()

	store := newOpenAIResponsesRelayStore(upstream.URL)
	defer store.Stop()
	store.FindByID(1).TraeCNUpstream = true
	store.SetAPIKeyUpstreamChannel(92034, database.UpstreamChannelTraeCN)
	handler := NewHandler(store, nil, nil, nil)
	request := []byte(`{"model":"gpt-4.1-direct","messages":[{"role":"user","content":"Say hi"}],"stream":true}`)
	recorder := invokeResponsesHandlerWithContext(t, func(c *gin.Context) {
		c.Request.URL.Path = "/v1/chat/completions"
		c.Set(contextAPIKeyRow, &database.APIKeyRow{
			ID:     92034,
			Limits: database.APIKeyLimits{UpstreamChannel: database.UpstreamChannelTraeCN},
		})
	}, handler.ChatCompletions, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if seenPath != "/v1/responses" || seenAuth != "Bearer sk-direct" {
		t.Fatalf("upstream path=%q auth=%q", seenPath, seenAuth)
	}
	if got := gjson.GetBytes(seenBody, "instructions").String(); got != "TRAECN injected prompt" {
		t.Fatalf("upstream instructions=%q", got)
	}
}

