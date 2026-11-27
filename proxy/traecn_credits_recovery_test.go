package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/tidwall/gjson"
)

const traeCNCreditsCodeRecoveryFixture = `{"is_credits_billing":true,"user_entitlement_pack_list":[{"entitlement_base_info":{"entitlement_id":"checkin","available_endpoint":0,"quota":{"credits_limit":150}},"usage":{"credits_amount":25}}]}`

func TestTraeCNCheckinRestoresSchedulingFromRealCredits(t *testing.T) {
	for _, already := range []bool{false, true} {
		for _, fast := range []bool{false, true} {
			name := "claim"
			if already {
				name = "already"
			}
			if fast {
				name += "_fast"
			}
			t.Run(name, func(t *testing.T) {
				var claimCalls, creditsCalls atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case traeCNCheckinStatusPath:
						if already || claimCalls.Load() > 0 {
							io.WriteString(w, `{"code":0,"enable":true,"checked_in":true,"credits":150}`)
						} else {
							io.WriteString(w, `{"code":0,"enable":true,"checked_in":false}`)
						}
					case traeCNCheckinClaimPath:
						claimCalls.Add(1)
						io.WriteString(w, `{"code":0}`)
					case traeCNCreditsUsagePath:
						creditsCalls.Add(1)
						io.WriteString(w, traeCNCreditsCodeRecoveryFixture)
					default:
						http.NotFound(w, r)
					}
				}))
				defer server.Close()
				account := traeCNProbeTestAccount(auth.TraeCNCreditsPoolAuto)
				account.ExpiresAt = time.Now().Add(time.Hour)
				store := newTraeCNProbeTestStore(t, account)
				store.SetFastSchedulerEnabled(fast)
				store.SetAPIKeyUpstreamChannel(11, database.UpstreamChannelTraeCN)
				store.MarkCooldownWithError(account, 24*time.Hour, "rate_limited", "Your requests have exceeded the quota.")
				if got := store.NextExcluding(11, nil); got != nil {
					t.Fatal("exhausted account must start outside the scheduling pool")
				}
				outcome, err := runTraeCNCheckin(WithResinConfig(t.Context(), nil), store, account, "", server.URL)
				if err != nil || !outcome.CheckedIn || outcome.Claimed == already {
					t.Fatalf("checkin = %+v, %v", outcome, err)
				}
				balance := account.TraeCNCreditsBalance()
				if creditsCalls.Load() != 1 || balance.CodeRemaining != 125 {
					t.Fatalf("must query real remaining credits after checkin: calls=%d balance=%+v", creditsCalls.Load(), balance)
				}
				if got := store.NextExcluding(11, nil); got != account {
					t.Fatalf("recovered account was not returned to the scheduler: got=%p status=%s", got, account.RuntimeStatus())
				} else {
					store.Release(got)
				}
			})
		}
	}
}

func TestTraeCNCreditsIncompleteProbeDoesNotExtendCooldown(t *testing.T) {
	account := traeCNProbeTestAccount(auth.TraeCNCreditsPoolAuto)
	store := newTraeCNProbeTestStore(t, account)
	store.MarkCooldownWithError(account, 10*time.Minute, "rate_limited", "额度不足")
	until := account.CooldownUtil
	runTraeCNCreditsProbe(t.Context(), store, nil, account, func(context.Context, *auth.Account) (TraeCNCreditsSnapshot, error) {
		return TraeCNCreditsSnapshot{Pools: []TraeCNCreditsPool{
			{Kind: TraeCNCreditsPoolCode, UpdatedAt: time.Now()},
			{Kind: TraeCNCreditsPoolWork, Error: "上游未返回 Work 侧权益"},
		}}, nil
	})
	if !account.CooldownUtil.Equal(until) || account.IsAvailable() {
		t.Fatalf("unknown balance must preserve cooldown: before=%v after=%v", until, account.CooldownUtil)
	}
}

func TestTraeCNCreditsFallbackRecoversKnownCodeBalance(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if gjson.GetBytes(raw, "req_source").Int() == traeCNCreditsWorkReqSource {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		io.WriteString(w, traeCNCreditsCodeRecoveryFixture)
	}))
	defer server.Close()
	account := traeCNProbeTestAccount(auth.TraeCNCreditsPoolAuto)
	account.ExpiresAt = time.Now().Add(time.Hour)
	store := newTraeCNProbeTestStore(t, account)
	account.SetTraeCNCreditsBalanceFromPools(0, 0, time.Now().Add(-time.Minute))
	store.MarkCooldownWithError(account, 24*time.Hour, "rate_limited", "额度不足")
	if _, err := queryTraeCNCredits(WithResinConfig(t.Context(), nil), store, account, server.URL, ""); err != nil {
		t.Fatal(err)
	}
	if !account.IsAvailable() || account.TraeCNCreditsState() != auth.TraeCNCreditsStateOK || account.TraeCNShouldUseWorkPool() {
		t.Fatalf("known Code credits must restore Code routing: status=%s balance=%+v", account.RuntimeStatus(), account.TraeCNCreditsBalance())
	}
}

func TestTraeCNCreditsExhaustionRequiresRealRequest(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		recovered  bool
		exhausted  bool
	}{
		{"completed", "event: output\ndata: {\"type\":\"text\",\"content\":\"OK\"}\n\nevent: done\ndata: {\"finish_reason\":\"stop\"}\n\n", 200, true, false},
		{"http_quota", `{"code":4008,"message":"Your requests have exceeded the quota."}`, 400, false, true},
		{"stream_quota", "event: error\ndata: {\"code\":4008,\"message\":\"Your requests have exceeded the quota.\"}\n\n", 200, false, true},
		{"rate_limit", `{"code":4011,"message":"Too many requests"}`, 429, false, false},
		{"server_error", `{"error":"unavailable"}`, 503, false, false},
		{"empty_stream", "", 200, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inferenceCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case traeCNCreditsUsagePath:
					io.WriteString(w, traeCNCreditsCodeOnlyFixture)
				case auth.TraeCNChatPath:
					inferenceCalls.Add(1)
					raw, _ := io.ReadAll(r.Body)
					if r.Method != http.MethodPost || !gjson.ValidBytes(raw) || !gjson.GetBytes(raw, "messages").IsArray() {
						t.Errorf("not a real inference request: %s %s", r.Method, raw)
					}
					w.WriteHeader(tc.status)
					io.WriteString(w, tc.body)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			account := traeCNProbeTestAccount(auth.TraeCNCreditsPoolAuto)
			account.ExpiresAt = time.Now().Add(time.Hour)
			account.TraeCNHost = server.URL
			store := newTraeCNProbeTestStore(t, account)
			store.MarkCooldownWithError(account, 10*time.Minute, "rate_limited", "额度不足")
			until := account.CooldownUtil
			if _, err := queryTraeCNCredits(WithResinConfig(t.Context(), nil), store, account, server.URL, ""); err != nil {
				t.Fatal(err)
			}
			if inferenceCalls.Load() != 1 {
				t.Fatalf("zero balance must trigger one real request, got %d", inferenceCalls.Load())
			}
			if account.IsAvailable() != tc.recovered {
				t.Fatalf("availability = %t, want %t", account.IsAvailable(), tc.recovered)
			}
			if tc.exhausted && time.Until(account.CooldownUtil) < 23*time.Hour {
				t.Fatalf("confirmed quota exhaustion must cool down: %v", account.CooldownUtil)
			}
			if !tc.recovered && !tc.exhausted && !account.CooldownUtil.Equal(until) {
				t.Fatalf("inconclusive request extended cooldown: before=%v after=%v", until, account.CooldownUtil)
			}
		})
	}
}

func TestTraeCNCreditsRecoveryPreservesOtherBlocks(t *testing.T) {
	for _, tc := range []struct {
		name, reason, message string
		disabled              bool
	}{
		{"rate_limit", "rate_limited", "Your requests have exceeded the rate limit.", false},
		{"unauthorized", "unauthorized", "invalid token", false},
		{"disabled", "rate_limited", "额度不足", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := traeCNProbeTestAccount(auth.TraeCNCreditsPoolAuto)
			store := newTraeCNProbeTestStore(t, account)
			store.MarkCooldownWithError(account, 24*time.Hour, tc.reason, tc.message)
			if tc.disabled {
				atomic.StoreInt32(&account.Disabled, 1)
			}
			account.SetTraeCNCreditsBalanceFromPools(125, 0, time.Now())
			liftTraeCNCreditsCooldown(store, account, TraeCNCreditsSnapshot{})
			if account.IsAvailable() || tc.disabled && atomic.LoadInt32(&account.Disabled) != 1 {
				t.Fatal("credits must only release quota exhaustion")
			}
		})
	}
}

func TestTraeCNCreditsProbeAccountsForDailyAttempts(t *testing.T) {
	account := traeCNProbeTestAccount(auth.TraeCNCreditsPoolAuto)
	account.DBID = 7019
	account.ExpiresAt = time.Now().Add(time.Hour)
	store := newTraeCNProbeTestStore(t, account)
	store.MarkCooldownWithError(account, 24*time.Hour, "rate_limited", "额度不足")
	midnight := time.Date(2026, 11, 27, 0, 0, 0, 0, time.Local)
	day := midnight.Format(traeCNCreditsProbeDayFormat)
	key := traeCNCreditsProbeAttemptKey(account.DBID, day)
	traeCNCreditsProbeAttempts.Lock()
	delete(traeCNCreditsProbeAttempts.entries, key)
	traeCNCreditsProbeAttempts.Unlock()
	t.Cleanup(func() {
		traeCNCreditsProbeAttempts.Lock()
		delete(traeCNCreditsProbeAttempts.entries, key)
		traeCNCreditsProbeAttempts.Unlock()
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	for range traeCNCreditsProbeMaxAttempts {
		runTraeCNCreditsProbeForAccount(WithResinConfig(t.Context(), nil), store, nil, account, day, server.URL)
	}
	if traeCNCreditsProbeDue(account, day, midnight.Add(24*time.Hour), midnight, "test-salt") {
		t.Fatal("failed daily probes must count toward the retry limit")
	}
}

func TestTraeCNCheckinConfirmsZeroBalanceWithRealRequest(t *testing.T) {
	for _, tc := range []struct {
		name       string
		automatic  bool
		queryError bool
		quotaError bool
	}{
		{name: "manual"},
		{name: "automatic", automatic: true},
		{name: "query_failed", queryError: true},
		{name: "confirmed_exhausted", quotaError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var inferenceCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case traeCNCheckinStatusPath:
					io.WriteString(w, `{"code":0,"enable":true,"checked_in":true,"credits":150}`)
				case traeCNCreditsUsagePath:
					if tc.queryError {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					io.WriteString(w, traeCNCreditsCodeOnlyFixture)
				case auth.TraeCNChatPath:
					inferenceCalls.Add(1)
					if tc.quotaError {
						io.WriteString(w, "event: error\ndata: {\"code\":4008}\n\n")
						return
					}
					io.WriteString(w, "event: output\ndata: {\"type\":\"text\",\"content\":\"OK\"}\n\nevent: done\ndata: {\"finish_reason\":\"stop\"}\n\n")
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			account := traeCNProbeTestAccount(auth.TraeCNCreditsPoolAuto)
			account.DBID = 7073
			account.ExpiresAt = time.Now().Add(time.Hour)
			account.TraeCNHost = server.URL
			store := newTraeCNProbeTestStore(t, account)
			store.MarkCooldownWithError(account, 10*time.Minute, "rate_limited", "额度不足")
			until := account.CooldownUtil
			ctx := WithResinConfig(t.Context(), nil)
			if tc.automatic {
				day := time.Now().Format(traeCNCheckinDayFormat)
				runTraeCNCheckinForAccount(ctx, store, nil, account, day, server.URL)
				if account.TraeCNCheckinDate() != day {
					t.Fatal("automatic checkin must persist its success")
				}
			} else {
				outcome, err := runTraeCNCheckin(ctx, store, account, "", server.URL)
				if err != nil || !outcome.CheckedIn {
					t.Fatalf("credits probe must not change checkin success: %+v, %v", outcome, err)
				}
			}
			wantCalls := int32(1)
			if tc.queryError {
				wantCalls = 0
				if !account.CooldownUtil.Equal(until) {
					t.Fatal("failed credits query changed cooldown")
				}
			}
			if inferenceCalls.Load() != wantCalls || account.IsAvailable() != (!tc.queryError && !tc.quotaError) {
				t.Fatalf("requests=%d available=%t", inferenceCalls.Load(), account.IsAvailable())
			}
		})
	}
}
