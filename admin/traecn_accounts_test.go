package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/gin-gonic/gin"
)

func TestParseTraeCNRefreshTokensSplitsAndDeduplicates(t *testing.T) {
	t.Parallel()
	got, err := parseTraeCNRefreshTokens(json.RawMessage(`" first\nsecond,first "`), "third\r\nsecond")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"first", "second", "third"}
	if len(got) != len(want) {
		t.Fatalf("tokens = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tokens = %#v, want %#v", got, want)
		}
	}
	array, err := parseTraeCNRefreshTokens(json.RawMessage(`["a","b","a"]`), "")
	if err != nil || len(array) != 2 || array[0] != "a" || array[1] != "b" {
		t.Fatalf("array tokens = %#v, err=%v", array, err)
	}
}

func TestResolveTraeCNGroupIDsEnforcesChannelBeforeImport(t *testing.T) {
	handler, db, _, codexGroupID := newImportGroupsTestHandler(t)
	ctx := context.Background()
	traeGroupID, err := db.CreateAccountGroup(ctx, "trae", "", "", 0, 0, sql.NullInt64{})
	if err != nil {
		t.Fatal(err)
	}
	channel := database.AccountGroupChannelTraeCN
	if err := db.UpdateAccountGroup(ctx, traeGroupID, nil, nil, nil, &database.UpdateAccountGroupOpts{Channel: &channel}); err != nil {
		t.Fatal(err)
	}
	if _, err := handler.resolveTraeCNGroupIDs(ctx, json.RawMessage(`[`+itoa(codexGroupID)+`]`)); err == nil {
		t.Fatal("Codex group must be rejected for Trae CN accounts")
	}
	ids, err := handler.resolveTraeCNGroupIDs(ctx, json.RawMessage(`[`+itoa(traeGroupID)+`,`+itoa(traeGroupID)+`]`))
	if err != nil || len(ids) != 1 || ids[0] != traeGroupID {
		t.Fatalf("Trae group resolution = %v, %v", ids, err)
	}
}

// Import reserves the RT in the database before ExchangeToken so the newly
// allocated durable ID is available as the Resin lease identity on the very
// first provider request. This prevents the import exchange from using a
// transient "0" lease and then switching egress for inference.
func TestAddTraeCNAccountFirstExchangeUsesInsertedIDForResin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousDecorator := auth.ResinRequestResolver
	t.Cleanup(func() { auth.ResinRequestResolver = previousDecorator })

	type decoratedRequest struct {
		targetURL string
		accountID string
	}
	decorated := make(chan decoratedRequest, 1)
	type resinRequest struct {
		path         string
		resinAccount string
	}
	received := make(chan resinRequest, 1)
	resin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- resinRequest{path: r.URL.Path, resinAccount: r.Header.Get("X-Resin-Account")}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"import-at","refreshToken":"import-rt-rotated","expiresIn":3600,"userId":"trae-user"}`))
	}))
	defer resin.Close()
	auth.ResinRequestResolver = func(_ context.Context, targetURL, accountID string) (auth.ResinRoute, error) {
		decorated <- decoratedRequest{targetURL: targetURL, accountID: accountID}
		return auth.ResinRoute{URL: resin.URL + "/resin/exchange", Mode: auth.ResinModeReverse, AccountID: accountID}, nil
	}

	db := newTestAdminDB(t)
	store := auth.NewStore(db, nil, &database.SystemSettings{MaxConcurrency: 1})
	t.Cleanup(store.Stop)
	handler := &Handler{db: db, store: store}
	recorder := httptest.NewRecorder()
	ginContext, _ := gin.CreateTestContext(recorder)
	ginContext.Request = httptest.NewRequest(http.MethodPost, "/api/admin/accounts/traecn", strings.NewReader(`{
		"name":"resin-import",
		"refresh_token":"import-rt",
		"host":"https://trae-origin.invalid",
		"proxy_url":"http://127.0.0.1:1",
		"scheduler_priority":99999
	}`))
	ginContext.Request.Header.Set("Content-Type", "application/json")
	handler.AddTraeCNAccounts(ginContext)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Items []struct {
			ID      int64  `json:"id"`
			OK      bool   `json:"ok"`
			Warning string `json:"warning"`
		} `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode import response: %v", err)
	}
	if len(response.Items) != 1 || response.Items[0].ID <= 0 || !response.Items[0].OK {
		t.Fatalf("unexpected import result: %+v; body=%s", response.Items, recorder.Body.String())
	}
	wantAccountID := strconv.FormatInt(response.Items[0].ID, 10)

	var decoration decoratedRequest
	select {
	case decoration = <-decorated:
	case <-time.After(2 * time.Second):
		t.Fatal("first ExchangeToken was not decorated for Resin")
	}
	if decoration.targetURL != "https://trae-origin.invalid"+auth.TraeCNExchangePath {
		t.Fatalf("decorated target = %q", decoration.targetURL)
	}
	if decoration.accountID != wantAccountID {
		t.Fatalf("decorator account = %q, want inserted ID %q", decoration.accountID, wantAccountID)
	}

	var request resinRequest
	select {
	case request = <-received:
	case <-time.After(2 * time.Second):
		t.Fatal("first ExchangeToken did not reach Resin")
	}
	if request.path != "/resin/exchange" {
		t.Fatalf("Resin request path = %q, want /resin/exchange", request.path)
	}
	if request.resinAccount != wantAccountID {
		t.Fatalf("X-Resin-Account = %q, want inserted ID %q", request.resinAccount, wantAccountID)
	}

	row, err := db.GetAccountByID(context.Background(), response.Items[0].ID)
	if err != nil {
		t.Fatalf("GetAccountByID: %v", err)
	}
	if row.GetCredential("access_token") != "import-at" || row.GetCredential("refresh_token") != "import-rt-rotated" {
		t.Fatalf("persisted credentials = %q/%q", row.GetCredential("access_token"), row.GetCredential("refresh_token"))
	}
	if priority, ok := row.GetCredentialInt64("scheduler_priority"); !ok || priority != 99999 {
		t.Fatalf("persisted scheduler_priority = (%d, %t), want (99999, true)", priority, ok)
	}
	account := store.FindByID(response.Items[0].ID)
	if account == nil || account.GetSchedulerPriority() != 99999 {
		t.Fatalf("runtime scheduler priority = %v, want 99999", account)
	}
}

func TestUpdateTraeCNAccountPersistsSchedulerPriority(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTestAdminDB(t)
	store := auth.NewStore(db, nil, &database.SystemSettings{MaxConcurrency: 1})
	t.Cleanup(store.Stop)
	handler := &Handler{db: db, store: store}

	const refreshToken = "rt-traecn-priority"
	accountID, inserted, err := db.InsertAccountWithUpstreamIfRefreshTokenAbsent(
		context.Background(),
		"traecn-priority",
		"trae",
		auth.UpstreamTraeCN,
		refreshToken,
		map[string]interface{}{
			"upstream_type": auth.UpstreamTraeCN,
			"refresh_token": refreshToken,
			"traecn_host":   "https://trae-api-cn.mchost.guru",
			"plan_type":     "traecn",
		},
		"",
	)
	if err != nil || !inserted {
		t.Fatalf("insert traecn account: id=%d inserted=%t err=%v", accountID, inserted, err)
	}
	if err := store.LoadAccountByID(context.Background(), accountID); err != nil {
		t.Fatalf("LoadAccountByID: %v", err)
	}

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: strconv.FormatInt(accountID, 10)}}
	ctx.Request = httptest.NewRequest(
		http.MethodPatch,
		fmt.Sprintf("/api/admin/accounts/%d/traecn", accountID),
		strings.NewReader(`{"name":"traecn-priority","host":"https://trae-api-cn.mchost.guru","proxy_url":"","group_ids":[],"scheduler_priority":99999}`),
	)
	ctx.Request.Header.Set("Content-Type", "application/json")
	handler.UpdateTraeCNAccount(ctx)
	if recorder.Code != http.StatusOK {
		t.Fatalf("update status = %d, body=%s", recorder.Code, recorder.Body.String())
	}

	row, err := db.GetAccountByID(context.Background(), accountID)
	if err != nil {
		t.Fatalf("GetAccountByID: %v", err)
	}
	if priority, ok := row.GetCredentialInt64("scheduler_priority"); !ok || priority != 99999 {
		t.Fatalf("persisted scheduler_priority = (%d, %t), want (99999, true)", priority, ok)
	}
	if account := store.FindByID(accountID); account == nil || account.GetSchedulerPriority() != 99999 {
		t.Fatalf("runtime scheduler priority = %v, want 99999", account)
	}

	resetRecorder := httptest.NewRecorder()
	resetContext, _ := gin.CreateTestContext(resetRecorder)
	resetContext.Params = gin.Params{{Key: "id", Value: strconv.FormatInt(accountID, 10)}}
	resetContext.Request = httptest.NewRequest(
		http.MethodPatch,
		fmt.Sprintf("/api/admin/accounts/%d/traecn", accountID),
		strings.NewReader(`{"name":"traecn-priority","host":"https://trae-api-cn.mchost.guru","proxy_url":"","group_ids":[],"scheduler_priority":null}`),
	)
	resetContext.Request.Header.Set("Content-Type", "application/json")
	handler.UpdateTraeCNAccount(resetContext)
	if resetRecorder.Code != http.StatusOK {
		t.Fatalf("reset status = %d, body=%s", resetRecorder.Code, resetRecorder.Body.String())
	}
	if account := store.FindByID(accountID); account == nil || account.GetSchedulerPriority() != 0 {
		t.Fatalf("runtime scheduler priority after reset = %v, want 0", account)
	}
}

func TestSyncTraeCNUpstreamModelsPersistsCatalogAndLegacyAllowlist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			// Direct Trae hosts do not expose the wrapper's OpenAI model endpoint.
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models/detail":
			// This fixture emulates a raw Trae host; the wrapper-compatible
			// detail route is intentionally unavailable and should fall back.
			http.NotFound(w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/api/ide/v1/get_detail_param":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
  "config_info_list": [
    {"config_name":"DeepSeek-V4-Pro","usage":"chat_completion","config_switch":true},
    {"config_name":"glm-5.2_advisor_doubao","usage":"chat_completion","config_switch":true},
    {"config_name":"summary","usage":"summary","config_switch":true}
  ]
}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/ide/v1/batch_get_detail_param":
			// 同步现在优先走客户端同款批量接口。
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
  "function_configs": [
    {"function":"chat_v3","config_info_list":[
      {"config_name":"DeepSeek-V4-Pro","config_switch":true},
      {"config_name":"glm-5.2","config_switch":true}
    ]}
  ]
}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()

	db := newTestAdminDB(t)
	ctx := context.Background()
	id, err := db.InsertAccountWithUpstream(ctx, "trae-sync", "trae", auth.UpstreamTraeCN, map[string]any{
		"upstream_type": auth.UpstreamTraeCN,
		"access_token":  "AT",
		"refresh_token": "RT",
		"expires_at":    time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"traecn_host":   provider.URL,
		// This emulates a row created before the dedicated allowlist field.
		// 内置别名表已删除，允许清单必须写 provider 目录里的名字。
		"models": []string{"deepseek-v4-pro"},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	store := auth.NewStore(db, nil, &database.SystemSettings{MaxConcurrency: 1})
	t.Cleanup(store.Stop)
	if err := store.LoadAccountByID(ctx, id); err != nil {
		t.Fatalf("LoadAccountByID: %v", err)
	}
	handler := &Handler{db: db, store: store}
	recorder := httptest.NewRecorder()
	ginContext, _ := gin.CreateTestContext(recorder)
	ginContext.Params = gin.Params{{Key: "id", Value: strconv.FormatInt(id, 10)}}
	ginContext.Request = httptest.NewRequest(http.MethodPost, "/api/admin/accounts/"+strconv.FormatInt(id, 10)+"/models/sync-upstream", nil)
	handler.SyncAccountUpstreamModels(ginContext)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	var response struct {
		Models          []string `json:"models"`
		EffectiveModels []string `json:"effective_models"`
		SyncedAt        string   `json:"synced_at"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !containsStringFold(response.Models, "deepseek-v4-pro") || !containsStringFold(response.Models, "auto") {
		t.Fatalf("synced catalog = %#v", response.Models)
	}
	if len(response.EffectiveModels) != 1 || !containsStringFold(response.EffectiveModels, "deepseek-v4-pro") {
		t.Fatalf("effective models = %#v, want legacy allowlist intersection", response.EffectiveModels)
	}
	if response.SyncedAt == "" {
		t.Fatal("sync response omitted synced_at")
	}
	row, err := db.GetAccountByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !containsStringFold(row.GetCredentialStringSlice(auth.TraeCNUpstreamModelsCredentialKey), "deepseek-v4-pro") {
		t.Fatalf("persisted upstream catalog = %#v", row.GetCredentialStringSlice(auth.TraeCNUpstreamModelsCredentialKey))
	}
	if allowlist := row.GetCredentialStringSlice(auth.TraeCNModelAllowlistCredentialKey); len(allowlist) != 1 || !containsStringFold(allowlist, "deepseek-v4-pro") {
		t.Fatalf("persisted allowlist = %#v", allowlist)
	}
	runtime := store.FindByID(id)
	if runtime == nil || !runtime.TraeCNSupportsModel("deepseek-v4-pro") || runtime.TraeCNSupportsModel("glm-5.2") {
		t.Fatalf("runtime catalog/allowlist mismatch: %#v", runtime)
	}
}

func containsStringFold(values []string, want string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(want)) {
			return true
		}
	}
	return false
}

func TestAddTraeCNAccountsSyncsCatalog(t *testing.T) {
	for _, mode := range []string{"rt", "json", "json-failure"} {
		t.Run(mode, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == auth.TraeCNExchangePath {
					_, _ = w.Write([]byte(`{"token":"AT","refreshToken":"rotated-RT","expiresIn":3600,"userId":"user"}`))
					return
				}
				if mode == "json-failure" {
					http.Error(w, "catalog unavailable", http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`{"data":[{"id":"account-only-model"}]}`))
			}))
			defer provider.Close()
			db := newTestAdminDB(t)
			store := auth.NewStore(db, nil, &database.SystemSettings{MaxConcurrency: 1})
			t.Cleanup(store.Stop)
			handler := &Handler{db: db, store: store}
			payload := map[string]any{"refresh_token": "RT", "host": provider.URL}
			if mode != "rt" {
				accounts, _ := json.Marshal([]map[string]any{{"refresh_token": "RT", "access_token": "AT", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339), "host": provider.URL}})
				payload = map[string]any{"json": string(accounts)}
			}
			body, _ := json.Marshal(payload)
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
			c.Request.Header.Set("Content-Type", "application/json")
			if mode == "rt" {
				handler.AddTraeCNAccounts(c)
			} else {
				handler.TraeCNImportJSON(c)
			}
			var response struct {
				Items []traeCNImportItem `json:"items"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil || len(response.Items) != 1 || !response.Items[0].Stored {
				t.Fatalf("import failed: %s (%v)", recorder.Body.String(), err)
			}
			item := response.Items[0]
			row, err := db.GetAccountByID(context.Background(), item.ID)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "json-failure" {
				if !strings.Contains(item.Warning, "模型目录同步失败") || row.GetCredential("access_token") != "AT" {
					t.Fatalf("failed sync lost credentials or warning: %s", recorder.Body.String())
				}
				return
			}
			if item.Warning != "" || !containsStringFold(row.GetCredentialStringSlice(auth.TraeCNUpstreamModelsCredentialKey), "account-only-model") || row.GetCredential(auth.TraeCNModelsSyncedAtCredentialKey) == "" {
				t.Fatalf("catalog not persisted: %+v, response=%s", row.Credentials, recorder.Body.String())
			}
			if !store.FindByID(item.ID).TraeCNSupportsModel("account-only-model") {
				t.Fatal("runtime catalog not updated")
			}
		})
	}
}
