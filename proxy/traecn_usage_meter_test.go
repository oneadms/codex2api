package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/codex2api/auth"
)

func TestTraeCNCreditSampleRejectsUnattributableChanges(t *testing.T) {
	start := traeCNCounters{"gift": {100, 3}, "work": {20, 1}}
	for label, end := range map[string]traeCNCounters{
		"unknown": nil, "no charge": start, "replaced": {"other": {100, 9}, "work": {20, 1}},
		"topped up": {"gift": {110, 4}, "work": {20, 1}}, "reset": {"gift": {100, 2}, "work": {20, 7}},
		"check-in": {"gift": {100, 4}, "work": {20, 1}, "reward": {10, 0}},
	} {
		if n := start.spent(end); n != 0 {
			t.Errorf("%s: %v points attributed", label, n)
		}
	}
	if n := start.spent(traeCNCounters{"gift": {100, 4.5}, "work": {20, 2}}); n != 2.5 {
		t.Fatalf("charge = %v", n)
	}
	// 即使夹在两次权益查询之间的另一笔请求已经结束，序号也不能重新变成有效。
	account := &auth.Account{}
	seq, _, ok := account.BeginTraeCNDispatch()
	if !ok {
		t.Fatal("first dispatch not isolated")
	}
	_, _, overlap := account.BeginTraeCNDispatch()
	account.EndTraeCNDispatch()
	account.EndTraeCNDispatch()
	if overlap || account.TraeCNDispatchUnchanged(seq) {
		t.Fatal("overlap accepted")
	}
}

func TestTraeCNModelSampleRejectsDispatchDuringSettlement(t *testing.T) {
	store := auth.NewStore(nil, nil, nil)
	defer store.Stop()
	account := &auth.Account{DBID: 11, UpstreamType: auth.UpstreamTraeCN, AccessToken: "AT"}
	store.AddAccount(account)
	var reads atomic.Int32
	ledger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch reads.Add(1) {
		case 1:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		case 3:
			// 模拟另一笔已结束的真实探针，余额本身仍然看起来像一次正常扣分。
			account.BeginTraeCNDispatch()
			account.EndTraeCNDispatch()
		}
		fmt.Fprint(w, `{"is_credits_billing":true,"usage_summary":{"consumed_amount":5},"user_entitlement_pack_list":[{"entitlement_base_info":{"entitlement_id":"p","quota":{"credits_limit":100}},"usage":{"credits_amount":5}}]}`)
	}))
	defer ledger.Close()
	seq, _, _ := account.BeginTraeCNDispatch()
	account.EndTraeCNDispatch()
	s := &traeCNUsageSample{account: account, seq: seq, model: "glm", before: traeCNCounters{"p": {100, 1}}, request: traeCNCreditsRequest{account: account, accessToken: "AT", egress: CodexEgress{URL: ledger.URL, client: ledger.Client()}}, source: traeCNCreditsWorkReqSource}
	meter := newTraeCNUsageSampler()
	for _, want := range []float64{0, 4, 0} {
		if got := s.settledCredits(t.Context(), meter, store); got != want {
			t.Fatalf("ledger read %d: got %v want %v", reads.Load(), got, want)
		}
	}
}
