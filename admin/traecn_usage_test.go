package admin

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/codex2api/auth"
	"github.com/codex2api/cache"
	"github.com/codex2api/database"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestTraeCNUsageAdminRoutes(t *testing.T) {
	db := newTestAdminDB(t)
	tc := cache.NewMemory(1)
	defer tc.Close()
	h := NewHandler(auth.NewStore(db, tc, nil), db, tc, nil, "stats-admin")
	router := gin.New()
	h.RegisterRoutes(router)
	for _, model := range []string{"glm", "kimi"} {
		if err := db.InsertUsageLog(t.Context(), &database.UsageLogInput{AccountID: 68, Channel: "traecn", Model: model, InputTokens: 400, OutputTokens: 20, StatusCode: 200}); err != nil {
			t.Fatal(err)
		}
	}
	db.FlushUsageLogs()
	if err := db.RecordTraeCNCreditSample(t.Context(), 68, "glm", 0.4, 20); err != nil {
		t.Fatal(err)
	}
	get := func(path string, status int) gjson.Result {
		req := httptest.NewRequest(http.MethodGet, "/api/admin/accounts/traecn/"+path, nil)
		req.Header.Set("X-Admin-Key", "stats-admin")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("GET %s: %d: %s", path, rec.Code, rec.Body.String())
		}
		return gjson.ParseBytes(rec.Body.Bytes())
	}
	accounts := get("usage?ids=68,69", 200).Get("accounts")
	if accounts.Get("68.requests").Int() != 2 || accounts.Get("68.account_usd").Float() <= 0 || !accounts.Get("69.account_usd").Exists() || accounts.Get("69.account_usd").Float() != 0 {
		t.Fatal(accounts.Raw)
	}
	get("usage?ids=x", 400)
	models := get("model-usage", 200).Get("models")
	if models.Get(`#(model=="glm").usd_per_100_credits`).Float() != 2 || models.Get(`#(model=="kimi").usd_per_100_credits`).Type != gjson.Null {
		t.Fatal(models.Raw)
	}
}
