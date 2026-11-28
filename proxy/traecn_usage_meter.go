package proxy

import (
	"context"
	"io"
	"log"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 只对正常流量抽样。每个模型每分钟最多选一次，查账超时或遇到并发都照常转发。
type traeCNUsageSampler struct {
	mu     sync.Mutex
	last   map[string]time.Time
	slots  chan struct{}
	host   string
	settle time.Duration
}

func newTraeCNUsageSampler() *traeCNUsageSampler {
	return &traeCNUsageSampler{last: make(map[string]time.Time), slots: make(chan struct{}, 4), host: TraeCNCheckinHost, settle: 2 * time.Second}
}

type traeCNCreditPack struct{ limit, used float64 }
type traeCNCounters map[string]traeCNCreditPack

// 未使用的包可以没有 usage；以整份消费汇总交叉核对，缺包或缺用量不能假定为零。
func traeCNUsageCounters(raw []byte) traeCNCounters {
	if !gjson.ValidBytes(raw) {
		return nil
	}
	root := gjson.ParseBytes(raw)
	if code := root.Get("code"); (code.Exists() && code.String() != "0") || root.Get("is_credits_billing").Type != gjson.True || root.Get("is_dollar_usage_billing").Bool() {
		return nil
	}
	summary := root.Get("usage_summary.consumed_amount")
	if summary.Type != gjson.Number {
		return nil
	}
	var sum float64
	packs := traeCNCounters{}
	for _, item := range root.Get("user_entitlement_pack_list").Array() {
		base := item.Get("entitlement_base_info")
		limit := base.Get("quota.credits_limit").Float()
		if limit <= 0 {
			continue
		}
		id := base.Get("entitlement_id").String()
		used := item.Get("usage.credits_amount")
		if id == "" || (used.Exists() && used.Type != gjson.Number) || used.Float() < 0 || used.Float() > limit {
			return nil
		}
		pack := traeCNCreditPack{limit, used.Float()}
		if previous, ok := packs[id]; ok {
			if previous != pack {
				return nil
			}
			continue
		}
		packs[id] = pack
		sum += pack.used
	}
	if len(packs) == 0 || math.Abs(summary.Float()-sum) > 0.011 {
		return nil
	}
	return packs
}

func (before traeCNCounters) spent(after traeCNCounters) float64 {
	if len(before) != len(after) {
		return 0
	}
	var points float64
	for id, prev := range before {
		next, ok := after[id]
		if !ok || next.limit != prev.limit || next.used < prev.used {
			return 0
		}
		points += next.used - prev.used
	}
	return points
}

type traeCNSampleContextKey struct{}

const traeCNSampleLogKey = "traecn_credit_sample"

type traeCNUsageAttempt struct {
	sampler *traeCNUsageSampler
	sample  atomic.Pointer[traeCNUsageSample]
}

type traeCNUsageSample struct {
	account *auth.Account
	seq     uint64
	model   string
	before  traeCNCounters
	request traeCNCreditsRequest
	source  int
}

func (h *Handler) withTraeCNUsageAttempt(c *gin.Context, ctx context.Context, account *auth.Account) context.Context {
	if h.traeCNUsageSampler == nil || !account.IsTraeCNAPI() {
		return ctx
	}
	a := &traeCNUsageAttempt{sampler: h.traeCNUsageSampler}
	c.Set(traeCNSampleLogKey, a)
	return context.WithValue(ctx, traeCNSampleContextKey{}, a)
}

func (s *traeCNUsageSampler) read(ctx context.Context, req traeCNCreditsRequest, source int) traeCNCounters {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := req.fetch(ctx, source)
	if err != nil {
		return nil
	}
	return traeCNUsageCounters(raw)
}

func (a *traeCNUsageAttempt) start(ctx context.Context, account *auth.Account, seq uint64, idleSince time.Time, body []byte, token, proxyURL string) {
	if a == nil || time.Since(idleSince) < a.sampler.settle {
		return
	}
	model := gjson.GetBytes(body, "config_name").String()
	if model == "" {
		// 只有显式 auto 计作自动路由；目录之外的别名可能被上游回落到任意模型。
		if gjson.GetBytes(body, "function").String() != "inline_chat" {
			return
		}
		model = "auto"
	}
	source := traeCNCreditsWorkReqSource
	if TraeCNCreditsWorkPoolDisabled() {
		if gjson.GetBytes(body, "access_type").Int() != 0 {
			return
		}
		source = traeCNCreditsCodeReqSource
	}
	s := a.sampler
	s.mu.Lock()
	key := strings.ToLower(model)
	if time.Since(s.last[key]) < time.Minute {
		s.mu.Unlock()
		return
	}
	s.last[key] = time.Now()
	s.mu.Unlock()
	// 使用本次请求已有的凭据与出口；采样只读权益，不触发令牌刷新、额度恢复或探针。
	egress := ResolveCodexEgressForContext(ctx, account, s.host+traeCNCreditsUsagePath, proxyURL)
	if egress.Err != nil {
		return
	}
	req := traeCNCreditsRequest{account: account, accessToken: token, egress: egress}
	if before := s.read(ctx, req, source); before != nil && account.TraeCNDispatchUnchanged(seq) {
		a.sample.Store(&traeCNUsageSample{account, seq, model, before, req, source})
	}
}

func (h *Handler) finishTraeCNUsageSample(c *gin.Context, input *database.UsageLogInput) {
	if input.Channel != database.UpstreamChannelTraeCN || c == nil {
		return
	}
	v, ok := c.Get(traeCNSampleLogKey)
	if !ok {
		return
	}
	a := v.(*traeCNUsageAttempt)
	s := a.sample.Swap(nil)
	if s == nil || s.account.ID() != input.AccountID || input.StatusCode < 200 || input.StatusCode >= 300 || input.IsRetryAttempt || input.InternalReason != "" || input.InputTokens <= 0 || !strings.EqualFold(s.model, input.EffectiveModel) {
		return
	}
	usd := database.UsageLogBilledCost(input)
	if usd <= 0 || !s.account.TraeCNDispatchUnchanged(s.seq) {
		return
	}
	// 上游异步结算，等待和复查账单都不阻塞请求收尾。
	time.AfterFunc(a.sampler.settle, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if credits := s.settledCredits(ctx, a.sampler, h.store); credits > 0 {
			if err := h.db.RecordTraeCNCreditSample(ctx, s.account.ID(), s.model, usd, credits); err != nil {
				log.Printf("记录 TRAE CN 积分样本失败: %v", err)
			}
		}
	})
}

func (s *traeCNUsageSample) settledCredits(ctx context.Context, sampler *traeCNUsageSampler, store *auth.Store) float64 {
	unchanged := func() bool {
		return s.account.TraeCNDispatchUnchanged(s.seq) && store.FindByID(s.account.ID()) == s.account
	}
	if !unchanged() {
		return 0
	}
	after := sampler.read(ctx, s.request, s.source)
	if !unchanged() {
		return 0
	}
	return s.before.spent(after)
}

type traeCNDispatchBody struct {
	io.ReadCloser
	end func()
}

func (b *traeCNDispatchBody) Close() error {
	defer b.end()
	return b.ReadCloser.Close()
}
