package admin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/proxy"
	"github.com/gin-gonic/gin"
)

func TestBatchTraeCNCheckinCompletesStreamAndLimitsConcurrency(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const total = 7
	started := make(chan struct{}, total)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/checkin_credits/status"):
			started <- struct{}{}
			<-release
			if r.Header.Get("X-Resin-Account") == "3" {
				http.Error(w, "checkin unavailable", http.StatusBadGateway)
				return
			}
			io.WriteString(w, `{"code":0,"enable":true,"checked_in":true,"credits":150}`)
		case strings.HasSuffix(r.URL.Path, "/ide_user_ent_usage"):
			io.WriteString(w, `{"is_credits_billing":true,"user_entitlement_pack_list":[{"entitlement_base_info":{"entitlement_id":"checkin","quota":{"credits_limit":150}},"usage":{}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	store := auth.NewStore(nil, nil, nil)
	t.Cleanup(store.Stop)
	for id := int64(1); id <= total; id++ {
		store.AddAccount(&auth.Account{
			DBID: id, UpstreamType: auth.UpstreamTraeCN, AccessToken: "AT", ExpiresAt: time.Now().Add(time.Hour),
		})
	}
	handler := &Handler{store: store}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	ctx = proxy.WithResinConfig(ctx, &proxy.ResinConfig{BaseURL: server.URL + "/lease", PlatformName: "test"})
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/admin/accounts/traecn/batch-checkin?stream=true", strings.NewReader(`{"ids":[1,2,3,4,5,6,7]}`))
	c.Request.Header.Set("Content-Type", "application/json")
	finished := make(chan struct{})
	go func() {
		handler.BatchCheckinTraeCNAccounts(c)
		close(finished)
	}()
	for range 3 {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("batch did not fill its three checkin slots")
		}
	}
	select {
	case <-started:
		t.Error("more than three checkins ran concurrently")
	case <-time.After(30 * time.Millisecond):
	}
	close(release)
	select {
	case <-finished:
	case <-ctx.Done():
		t.Fatal("checkins finished but the SSE handler never completed")
	}

	var events []batchOperationEvent
	for _, line := range strings.Split(recorder.Body.String(), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event batchOperationEvent
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
			t.Fatalf("concurrent progress writes corrupted the SSE event: %v", err)
		}
		events = append(events, event)
	}
	if len(events) != total+2 || events[0].Type != "start" {
		t.Fatalf("unexpected event count or start: %+v", events)
	}
	for index, event := range events[1 : len(events)-1] {
		if event.Type != "progress" || event.Current != index+1 || event.Success+event.Failed != int64(event.Current) {
			t.Fatalf("progress totals must advance together: %+v", event)
		}
	}
	last := events[len(events)-1]
	if last.Type != "complete" || last.Current != total || last.Success != total-1 || last.Failed != 1 {
		t.Fatalf("missing final totals: %+v", last)
	}
}
