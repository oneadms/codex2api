package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/codex2api/internal/purgeprompt"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestPurgePolicyAdminValidatesBeforePublishing(t *testing.T) {
	db := newTestAdminDB(t)
	store := auth.NewStore(db, nil, &database.SystemSettings{})
	handler := &Handler{db: db, store: store}
	router := gin.New()
	router.PUT("/purge-policies/:api_key_id", handler.SavePurgePolicy)
	router.POST("/purge-policies/preview", handler.PreviewPurgePolicy)
	router.DELETE("/purge-policies/:api_key_id", handler.DeletePurgePolicy)
	invoke := func(method, path string, payload purgePolicyWriteRequest) *httptest.ResponseRecorder {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, request)
		return recorder
	}
	path := "/purge-policies/0"
	request := purgePolicyWriteRequest{Enabled: true, Mode: "enforce", Template: "<|im_start|>system:<project_instructions>"}
	if got := invoke(http.MethodPut, path, request); got.Code != http.StatusBadRequest {
		t.Fatalf("empty rendered template: %d %s", got.Code, got.Body.String())
	}
	request.Template = strings.Repeat("a", purgeprompt.MaxTemplateBytes)
	for _, target := range []string{"user", "developer"} {
		request.Target = target
		if got := invoke(http.MethodPut, path, request); got.Code != http.StatusBadRequest {
			t.Fatalf("invalid role %s: %d %s", target, got.Code, got.Body.String())
		}
	}
	if _, err := db.GetPurgePolicy(t.Context(), 0); !database.PurgePolicyMissing(err) {
		t.Fatalf("invalid policy must not be persisted: %v", err)
	}
	request.Target = ""
	preview := invoke(http.MethodPost, "/purge-policies/preview", request)
	saved := invoke(http.MethodPut, path, request)
	policy, found := store.ResolvePurgePolicy(26)
	if preview.Code != http.StatusOK || saved.Code != http.StatusOK || !found || !policy.Active() || policy.Version != 1 ||
		gjson.Get(saved.Body.String(), "policy.version").Int() != 1 ||
		gjson.Get(preview.Body.String(), "instruction").String() != policy.Instruction ||
		gjson.Get(preview.Body.String(), "bytes").Int() != int64(len(policy.Instruction)) {
		t.Fatalf("published policy does not match preview: preview %d, save %d, version %d", preview.Code, saved.Code, policy.Version)
	}
	request.Enabled = false
	saved = invoke(http.MethodPut, path, request)
	policy, found = store.ResolvePurgePolicy(26)
	if saved.Code != http.StatusOK || !found || policy.Active() || policy.Version != 2 {
		t.Fatalf("turning off retained configuration must stop injection: %d %+v", saved.Code, policy)
	}
	if got := invoke(http.MethodDelete, path, purgePolicyWriteRequest{}); got.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", got.Code, got.Body.String())
	}
	if _, found := store.ResolvePurgePolicy(26); found {
		t.Fatal("deleted default is still in use")
	}
}

func TestPurgePolicyConcurrentSavesAndKeyDeletion(t *testing.T) {
	db := newTestAdminDB(t)
	store := auth.NewStore(db, nil, &database.SystemSettings{})
	keyID, err := db.InsertAPIKey(t.Context(), "prompt injection test", "sk-purge-policy-test")
	if err != nil {
		t.Fatal(err)
	}
	const writes = 12
	var pending sync.WaitGroup
	start := make(chan struct{})
	errors := make(chan error, writes)
	for revision := range writes {
		pending.Go(func() {
			<-start
			errors <- store.SavePurgePolicy(t.Context(), &database.PurgePolicy{
				APIKeyID: keyID, Enabled: true, Mode: "enforce", Template: "template " + strconv.Itoa(revision),
			})
		})
	}
	close(start)
	pending.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	stored, err := db.GetPurgePolicy(t.Context(), keyID)
	if err != nil {
		t.Fatal(err)
	}
	policy, found := store.ResolvePurgePolicy(keyID)
	if !found || policy.Version != writes || policy.Version != stored.Version || !strings.HasPrefix(policy.Instruction, stored.Template+"\n\n") {
		t.Fatalf("persisted version %d differs from published %+v", stored.Version, policy)
	}
	if err := store.DeleteAPIKey(t.Context(), keyID); err != nil {
		t.Fatal(err)
	}
	if _, found := store.ResolvePurgePolicy(keyID); found {
		t.Fatal("deleted Key still has a policy in memory")
	}
	if _, err := db.GetPurgePolicy(t.Context(), keyID); !database.PurgePolicyMissing(err) {
		t.Fatalf("deleted Key still has a stored policy: %v", err)
	}
}
