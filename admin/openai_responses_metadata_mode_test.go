package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/gin-gonic/gin"
)

func TestOpenAIResponsesCodexClientMetadataModeLifecycle(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTestAdminDB(t)
	store := auth.NewStore(db, nil, nil)
	handler := &Handler{db: db, store: store}

	mode := auth.CodexClientMetadataModeAlways
	addRecorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPost, "/api/admin/accounts/openai-responses", nil, addOpenAIResponsesAccountReq{
		Name:                    "responses-relay",
		BaseURL:                 "https://relay.example.com",
		APIKey:                  "relay-token",
		Models:                  []string{"openrouter/gpt-5:free"},
		CodexClientMetadataMode: &mode,
	}, handler.AddOpenAIResponsesAccount)
	if addRecorder.Code != http.StatusOK {
		t.Fatalf("add status = %d, want %d: %s", addRecorder.Code, http.StatusOK, addRecorder.Body.String())
	}
	var added struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(addRecorder.Body.Bytes(), &added); err != nil {
		t.Fatalf("decode add response: %v", err)
	}
	assertOpenAIResponsesMetadataMode(t, db, store, added.ID, auth.CodexClientMetadataModeAlways)

	listRecorder := httptest.NewRecorder()
	listContext, _ := gin.CreateTestContext(listRecorder)
	listContext.Request = httptest.NewRequest(http.MethodGet, "/api/admin/accounts", nil)
	handler.ListAccounts(listContext)
	if listRecorder.Code != http.StatusOK {
		t.Fatalf("list status = %d, want %d: %s", listRecorder.Code, http.StatusOK, listRecorder.Body.String())
	}
	var listed accountsResponse
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listed.Accounts) != 1 || listed.Accounts[0].CodexClientMetadataMode != auth.CodexClientMetadataModeAlways {
		t.Fatalf("listed accounts = %#v, want metadata mode %q", listed.Accounts, auth.CodexClientMetadataModeAlways)
	}

	updatePath := fmt.Sprintf("/api/admin/accounts/%d/openai-responses", added.ID)
	params := gin.Params{{Key: "id", Value: fmt.Sprintf("%d", added.ID)}}
	preserveRecorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPut, updatePath, params, addOpenAIResponsesAccountReq{
		Name:    "responses-relay",
		BaseURL: "https://relay.example.com",
		Models:  []string{"openrouter/gpt-5:free"},
	}, handler.UpdateOpenAIResponsesAccount)
	if preserveRecorder.Code != http.StatusOK {
		t.Fatalf("preserve update status = %d, want %d: %s", preserveRecorder.Code, http.StatusOK, preserveRecorder.Body.String())
	}
	assertOpenAIResponsesMetadataMode(t, db, store, added.ID, auth.CodexClientMetadataModeAlways)

	mode = auth.CodexClientMetadataModeOff
	offRecorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPut, updatePath, params, addOpenAIResponsesAccountReq{
		Name:                    "responses-relay",
		BaseURL:                 "https://relay.example.com",
		Models:                  []string{"openrouter/gpt-5:free"},
		CodexClientMetadataMode: &mode,
	}, handler.UpdateOpenAIResponsesAccount)
	if offRecorder.Code != http.StatusOK {
		t.Fatalf("off update status = %d, want %d: %s", offRecorder.Code, http.StatusOK, offRecorder.Body.String())
	}
	assertOpenAIResponsesMetadataMode(t, db, store, added.ID, auth.CodexClientMetadataModeOff)
}

func TestAddOpenAIResponsesAccountCanJoinTraeCNGroup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTestAdminDB(t)
	store := auth.NewStore(db, nil, nil)
	t.Cleanup(store.Stop)
	handler := &Handler{db: db, store: store}

	created := invokeAccountGroupHandler(t, http.MethodPost, "/api/admin/account-groups", nil,
		`{"name":"traecn-responses","channel":"traecn"}`, handler.CreateAccountGroup)
	if created.Code != http.StatusOK {
		t.Fatalf("create TRAECN group status = %d: %s", created.Code, created.Body.String())
	}
	var group struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &group); err != nil {
		t.Fatalf("decode group response: %v", err)
	}

	recorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPost, "/api/admin/accounts/openai-responses", nil,
		addOpenAIResponsesAccountReq{
			Name:     "responses-traecn",
			BaseURL:  "https://responses.example",
			APIKey:   "sk-traecn-test",
			Models:   []string{"gpt-4.1"},
			GroupIDs: json.RawMessage(fmt.Sprintf("[%d]", group.ID)),
		}, handler.AddOpenAIResponsesAccount)
	if recorder.Code != http.StatusOK {
		t.Fatalf("add Responses API account status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var added struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &added); err != nil {
		t.Fatalf("decode account response: %v", err)
	}
	groupIDs, err := db.GetAccountGroupIDs(context.Background(), added.ID)
	if err != nil || len(groupIDs) != 1 || groupIDs[0] != group.ID {
		t.Fatalf("account groups = %v (err %v), want [%d]", groupIDs, err, group.ID)
	}
}

func TestAddOpenAIResponsesAccountPersistsSchedulerPriority(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTestAdminDB(t)
	store := auth.NewStore(db, nil, nil)
	t.Cleanup(store.Stop)
	handler := &Handler{db: db, store: store}
	const priority int64 = 99999

	recorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPost, "/api/admin/accounts/openai-responses", nil,
		addOpenAIResponsesAccountReq{
			Name:              "responses-priority",
			BaseURL:           "https://responses.example",
			APIKey:            "sk-responses-priority",
			Models:            []string{"gpt-4.1"},
			TraeCNChannel:     true,
			SchedulerPriority: json.RawMessage("99999"),
		}, handler.AddOpenAIResponsesAccount)
	if recorder.Code != http.StatusOK {
		t.Fatalf("add Responses API account status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var added struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &added); err != nil {
		t.Fatalf("decode account response: %v", err)
	}
	row, err := db.GetAccountByID(context.Background(), added.ID)
	if err != nil {
		t.Fatalf("GetAccountByID: %v", err)
	}
	if got, ok := row.GetCredentialInt64("scheduler_priority"); !ok || got != priority {
		t.Fatalf("persisted scheduler_priority = (%d, %t), want %d", got, ok, priority)
	}
	account := store.FindByID(added.ID)
	if account == nil || account.GetSchedulerPriority() != priority {
		t.Fatalf("runtime scheduler priority = %v, want %d", account, priority)
	}
}

func TestUpdateOpenAIResponsesAccountSettingsGroupsAndPriority(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newTestAdminDB(t)
	store := auth.NewStore(db, nil, nil)
	t.Cleanup(store.Stop)
	handler := &Handler{db: db, store: store}

	createdGroup := invokeAccountGroupHandler(t, http.MethodPost, "/api/admin/account-groups", nil,
		`{"name":"traecn-responses-edit","channel":"traecn"}`, handler.CreateAccountGroup)
	if createdGroup.Code != http.StatusOK {
		t.Fatalf("create TRAECN group status = %d: %s", createdGroup.Code, createdGroup.Body.String())
	}
	var group struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(createdGroup.Body.Bytes(), &group); err != nil {
		t.Fatalf("decode group response: %v", err)
	}

	addRecorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPost, "/api/admin/accounts/openai-responses", nil,
		addOpenAIResponsesAccountReq{
			Name:          "responses-before-edit",
			BaseURL:       "https://before.example",
			APIKey:        "sk-responses-edit",
			Models:        []string{"gpt-4.1"},
			TraeCNChannel: true,
		}, handler.AddOpenAIResponsesAccount)
	if addRecorder.Code != http.StatusOK {
		t.Fatalf("add Responses API account status = %d: %s", addRecorder.Code, addRecorder.Body.String())
	}
	var added struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(addRecorder.Body.Bytes(), &added); err != nil {
		t.Fatalf("decode added account: %v", err)
	}

	updatePath := fmt.Sprintf("/api/admin/accounts/%d/openai-responses", added.ID)
	params := gin.Params{{Key: "id", Value: fmt.Sprintf("%d", added.ID)}}
	updateRecorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPut, updatePath, params, addOpenAIResponsesAccountReq{
		Name:              "responses-after-edit",
		BaseURL:           "https://after.example/v1",
		Models:            []string{"gpt-4.1", "gpt-5"},
		GroupIDs:          json.RawMessage(fmt.Sprintf("[%d]", group.ID)),
		ProxyURL:          "http://127.0.0.1:7890",
		SchedulerPriority: json.RawMessage("99999"),
	}, handler.UpdateOpenAIResponsesAccount)
	if updateRecorder.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", updateRecorder.Code, updateRecorder.Body.String())
	}

	row, err := db.GetAccountByID(context.Background(), added.ID)
	if err != nil {
		t.Fatalf("GetAccountByID: %v", err)
	}
	if row.Name != "responses-after-edit" || row.GetCredential("base_url") != "https://after.example/v1" || row.ProxyURL != "http://127.0.0.1:7890" {
		t.Fatalf("updated account = name %q base %q proxy %q", row.Name, row.GetCredential("base_url"), row.ProxyURL)
	}
	models := row.GetCredentialStringSlice("models")
	if len(models) != 2 || models[0] != "gpt-4.1" || models[1] != "gpt-5" {
		t.Fatalf("updated models = %v, want [gpt-4.1 gpt-5]", models)
	}
	if got, ok := row.GetCredentialInt64("scheduler_priority"); !ok || got != 99999 {
		t.Fatalf("persisted scheduler_priority = (%d, %t), want 99999", got, ok)
	}
	groupIDs, err := db.GetAccountGroupIDs(context.Background(), added.ID)
	if err != nil || len(groupIDs) != 1 || groupIDs[0] != group.ID {
		t.Fatalf("account groups = %v (err %v), want [%d]", groupIDs, err, group.ID)
	}
	account := store.FindByID(added.ID)
	if account == nil || account.GetSchedulerPriority() != 99999 {
		t.Fatalf("runtime scheduler priority = %v, want 99999", account)
	}
	if snapshot := account.GetAccountListRuntimeSnapshot(); len(snapshot.GroupIDs) != 1 || snapshot.GroupIDs[0] != group.ID {
		t.Fatalf("runtime groups = %v, want [%d]", snapshot.GroupIDs, group.ID)
	}

	resetRecorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPut, updatePath, params, addOpenAIResponsesAccountReq{
		Name:              "responses-after-edit",
		BaseURL:           "https://after.example/v1",
		Models:            []string{"gpt-4.1", "gpt-5"},
		GroupIDs:          json.RawMessage("[]"),
		SchedulerPriority: json.RawMessage("null"),
	}, handler.UpdateOpenAIResponsesAccount)
	if resetRecorder.Code != http.StatusOK {
		t.Fatalf("reset status = %d: %s", resetRecorder.Code, resetRecorder.Body.String())
	}
	account = store.FindByID(added.ID)
	if account == nil || account.GetSchedulerPriority() != 0 {
		t.Fatalf("runtime scheduler priority after reset = %v, want 0", account)
	}
	if groupIDs, err := db.GetAccountGroupIDs(context.Background(), added.ID); err != nil || len(groupIDs) != 0 {
		t.Fatalf("account groups after clear = %v (err %v), want empty", groupIDs, err)
	}
}

func TestAddOpenAIResponsesCodexClientMetadataModeDefaultsAndValidation(t *testing.T) {
	t.Run("omitted defaults to auto", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		db := newTestAdminDB(t)
		store := auth.NewStore(db, nil, nil)
		handler := &Handler{db: db, store: store}

		recorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPost, "/api/admin/accounts/openai-responses", nil, addOpenAIResponsesAccountReq{
			BaseURL: "https://relay.example.com",
			APIKey:  "relay-token-default",
			Models:  []string{"gpt-5.5"},
		}, handler.AddOpenAIResponsesAccount)
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d: %s", recorder.Code, http.StatusOK, recorder.Body.String())
		}
		var added struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &added); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		assertOpenAIResponsesMetadataMode(t, db, store, added.ID, auth.CodexClientMetadataModeAuto)
	})

	t.Run("invalid mode is rejected", func(t *testing.T) {
		gin.SetMode(gin.TestMode)
		db := newTestAdminDB(t)
		store := auth.NewStore(db, nil, nil)
		handler := &Handler{db: db, store: store}
		mode := "sometimes"

		recorder := invokeOpenAIResponsesJSONHandler(t, http.MethodPost, "/api/admin/accounts/openai-responses", nil, addOpenAIResponsesAccountReq{
			BaseURL:                 "https://relay.example.com",
			APIKey:                  "relay-token-invalid",
			Models:                  []string{"gpt-5.5"},
			CodexClientMetadataMode: &mode,
		}, handler.AddOpenAIResponsesAccount)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d: %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
		}
	})
}

func invokeOpenAIResponsesJSONHandler(t *testing.T, method, path string, params gin.Params, body any, handler func(*gin.Context)) *httptest.ResponseRecorder {
	t.Helper()
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode request: %v", err)
	}
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = params
	ctx.Request = httptest.NewRequest(method, path, bytes.NewReader(payload))
	ctx.Request.Header.Set("Content-Type", "application/json")
	handler(ctx)
	return recorder
}

func assertOpenAIResponsesMetadataMode(t *testing.T, db *database.DB, store *auth.Store, accountID int64, want string) {
	t.Helper()
	row, err := db.GetAccountByID(context.Background(), accountID)
	if err != nil {
		t.Fatalf("GetAccountByID(%d): %v", accountID, err)
	}
	if got := row.GetCredential("codex_client_metadata_mode"); got != want {
		t.Fatalf("persisted metadata mode = %q, want %q", got, want)
	}
	account := store.FindByID(accountID)
	if account == nil {
		t.Fatalf("runtime account %d not found", accountID)
	}
	if got := account.OpenAIResponsesCodexClientMetadataMode(); got != want {
		t.Fatalf("runtime metadata mode = %q, want %q", got, want)
	}
}
