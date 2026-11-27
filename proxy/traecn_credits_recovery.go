package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/codex2api/auth"
	"github.com/tidwall/gjson"
)

// reconcileTraeCNCredits 根据本次查询恢复额度耗尽的账号。余额不足只触发真实请求
// 探测，不能单凭权益查询给账号追加冷却。
func reconcileTraeCNCredits(ctx context.Context, store *auth.Store, account *auth.Account, snapshot TraeCNCreditsSnapshot, proxyOverride string) string {
	state := recordTraeCNCreditsBalance(account, snapshot)
	if store == nil || !traeCNAccountNeedsCreditsProbe(account) {
		return "unchanged"
	}
	if state == auth.TraeCNCreditsStateOK || state == auth.TraeCNCreditsStateWorkOnly {
		if liftTraeCNCreditsCooldown(store, account, snapshot) {
			return "recovered"
		}
		return "unchanged"
	}
	if state != auth.TraeCNCreditsStateExhausted {
		return "unknown"
	}
	observedAt := time.Now()
	available, err := probeTraeCNCreditsAvailability(ctx, store, account, proxyOverride)
	if err != nil {
		log.Printf("[traecn-credits-probe] account=%d result=request_inconclusive error=%q", account.ID(), err.Error())
		return "unknown"
	}
	if available {
		if clearTraeCNQuotaBlock(store, account, observedAt) {
			return "recovered"
		}
		return "unchanged"
	}
	// 探测期间可能被管理员停用，或被其它请求标记鉴权失败；不能覆盖这些状态。
	if !traeCNAccountNeedsCreditsProbe(account) {
		return "unchanged"
	}
	applyTraeCNLimitCooldown(store, account, []byte(`{"error":{"type":"insufficient_quota","message":"Trae CN 真实请求确认积分不足，等待后续探测恢复"}}`), nil)
	return "still_exhausted"
}

func clearTraeCNQuotaBlock(store *auth.Store, account *auth.Account, observedAt time.Time) bool {
	if store == nil || !traeCNAccountNeedsCreditsProbe(account) {
		return false
	}
	account.Mu().RLock()
	status, failedAt := account.Status, account.LastFailureAt
	account.Mu().RUnlock()
	if status == auth.StatusCooldown {
		if !store.ClearUsageLimitCooldownSince(account, observedAt) {
			return false
		}
	} else {
		if failedAt.After(observedAt) {
			return false
		}
		store.ClearCooldown(account)
	}
	log.Printf("[TRAECN] stage=credits_recovered account=%d action=clear_quota_block", account.ID())
	return true
}

// probeTraeCNCreditsAvailability 沿用正式推理的令牌、模型映射、积分池和出口。
// HTTP 200 仍可能携带流内业务错误，必须读取转换后的终态才能确认请求成功。
func probeTraeCNCreditsAvailability(ctx context.Context, store *auth.Store, account *auth.Account, proxyOverride string) (bool, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	model := store.GetTraeCNTestModel()
	models := account.TraeCNEffectiveModels()
	if !account.TraeCNSupportsModel(model) && len(models) > 0 {
		model = models[0]
	}
	payload, _ := json.Marshal(map[string]any{
		"model": model, "input": "Reply with OK.", "max_output_tokens": 16, "stream": false,
	})
	resp, err := ExecuteTraeCNRequestWithStore(probeCtx, store, account, GrokProtocolResponses, payload, nil, proxyOverride, nil)
	if err != nil {
		return false, fmt.Errorf("真实请求探测连接失败或超时")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	if err != nil || len(body) > 1<<20 {
		return false, fmt.Errorf("真实请求探测响应读取失败")
	}
	if IsTraeCNQuotaError(body) {
		return false, nil
	}
	if resp.StatusCode != http.StatusOK || gjson.GetBytes(body, "status").String() != "completed" {
		return false, fmt.Errorf("真实请求探测未成功完成（HTTP %d）", resp.StatusCode)
	}
	return true, nil
}
