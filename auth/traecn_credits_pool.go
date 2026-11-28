package auth

import (
	"strings"
	"time"
)

// Trae CN 的积分按“端点”分池：权益包里的 available_endpoint=0 是 IDE/Code 侧可用
// 额度，=1 是 Work 专属额度，两者分开消耗。推理请求用 body 里的 access_type 选择
// 端点（实测 access_type=1 扣 Work 池，缺省/0 扣 IDE 池），所以网关必须知道
// 每个账号当前该走哪个池。
const (
	// TraeCNCreditsPoolCredentialKey 是账号级积分池设置：auto（默认）/ code / work。
	TraeCNCreditsPoolCredentialKey = "traecn_credits_pool"

	TraeCNCreditsPoolAuto = "auto"
	TraeCNCreditsPoolCode = "code"
	TraeCNCreditsPoolWork = "work"

	// TraeCNWorkAccessType 是 llm_utils_chat 里选择 Work 端点的取值（实测 1、2 都扣
	// Work 池，1 是 Lite/Work 客户端的默认值）。
	TraeCNWorkAccessType = 1

	// traeCNCreditsBalanceTTL 是余额快照的有效期：过期就回到 IDE 池，避免一直用
	// 可能已经补满的旧结论。
	traeCNCreditsBalanceTTL = 15 * time.Minute
)

// NormalizeTraeCNCreditsPoolMode 把未知取值收敛到 auto。
func NormalizeTraeCNCreditsPoolMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case TraeCNCreditsPoolCode:
		return TraeCNCreditsPoolCode
	case TraeCNCreditsPoolWork:
		return TraeCNCreditsPoolWork
	default:
		return TraeCNCreditsPoolAuto
	}
}

// TraeCNCreditsPoolMode 返回账号的积分池设置（未知或未设置都是 auto）。
func (a *Account) TraeCNCreditsPoolMode() string {
	if a == nil {
		return TraeCNCreditsPoolAuto
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return NormalizeTraeCNCreditsPoolMode(a.TraeCNCreditsPool)
}

// TraeCNCreditsBalance 是最近一次观测到的两个端点余额。
type TraeCNCreditsBalance struct {
	CodeRemaining float64
	WorkRemaining float64
	ObservedAt    time.Time
	// 单池查询失败时保留未知状态，不能把未返回的余额当成 0。
	CodeUnknown bool
	WorkUnknown bool
}

// BeginTraeCNDispatch 给真实推理（包括测试、恢复探针）编号，用于排除采样期间的其他扣分。
func (a *Account) BeginTraeCNDispatch() (seq uint64, idleSince time.Time, isolated bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.traeCNDispatchSeq++
	a.traeCNDispatchActive++
	return a.traeCNDispatchSeq, a.traeCNLastDispatchEnd, a.traeCNDispatchActive == 1
}

func (a *Account) EndTraeCNDispatch() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.traeCNDispatchActive--
	a.traeCNLastDispatchEnd = time.Now()
}

func (a *Account) TraeCNDispatchUnchanged(seq uint64) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.traeCNDispatchSeq == seq
}

// Known 报告这份余额是否还在有效期内。
func (b TraeCNCreditsBalance) Known(now time.Time) bool {
	return !b.ObservedAt.IsZero() && now.Sub(b.ObservedAt) < traeCNCreditsBalanceTTL
}

// TraeCNCreditsBalance 返回最近一次观测到的双端点余额。
func (a *Account) TraeCNCreditsBalance() TraeCNCreditsBalance {
	if a == nil {
		return TraeCNCreditsBalance{}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.traeCNCreditsBalance
}

// SetTraeCNCreditsBalance 记录余额观测结果，供后续请求选择积分池。
func (a *Account) SetTraeCNCreditsBalance(balance TraeCNCreditsBalance) {
	if a == nil || balance.ObservedAt.IsZero() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.traeCNCreditsBalance = balance
}

// SetTraeCNCreditsBalanceFromPools 用两个池的剩余量更新余额快照。
func (a *Account) SetTraeCNCreditsBalanceFromPools(codeRemaining, workRemaining float64, now time.Time) {
	a.SetTraeCNCreditsBalance(TraeCNCreditsBalance{
		CodeRemaining: codeRemaining,
		WorkRemaining: workRemaining,
		ObservedAt:    now.UTC(),
	})
}

// TraeCNShouldUseWorkPool 判断这次推理请求是否走 Work 端点（access_type=1）。
//
// auto（默认）在 IDE 池耗尽或未知、且 Work 池有明确余额时切换；快照过期就回到
// IDE 池，避免上游补满额度后还继续扣 Work 积分。
func (a *Account) TraeCNShouldUseWorkPool() bool {
	return TraeCNShouldUseWorkPool(a.TraeCNCreditsPoolMode(), a.TraeCNCreditsBalance(), time.Now())
}

// TraeCNShouldUseWorkPool 是上面的纯函数版本，便于测试与跨实例复用。
func TraeCNShouldUseWorkPool(mode string, balance TraeCNCreditsBalance, now time.Time) bool {
	switch NormalizeTraeCNCreditsPoolMode(mode) {
	case TraeCNCreditsPoolWork:
		return true
	case TraeCNCreditsPoolCode:
		return false
	default:
		if !balance.Known(now) {
			return false
		}
		return (balance.CodeUnknown || balance.CodeRemaining <= 0) && !balance.WorkUnknown && balance.WorkRemaining > 0
	}
}

// 账号当前的积分可用性（给管理台状态列用）：额度快照过期就回到 unknown，
// 不能用旧结论把账号一直标成耗尽或一直标成可用。
const (
	TraeCNCreditsStateUnknown   = "unknown"
	TraeCNCreditsStateOK        = "ok"
	TraeCNCreditsStateWorkOnly  = "work_only"
	TraeCNCreditsStateExhausted = "exhausted"
)

// TraeCNCreditsState 汇总账号当下能不能出货：
//   - ok：Code 池还有额度（Work 池有没有都无所谓）；
//   - work_only：Code 池用尽，但 auto/work 模式还能用 Work 池；
//   - exhausted：可用的池都为 0，请求会被上游回 4008；
//   - unknown：快照过期，或仍有可选积分池余额未知，不能确认耗尽。
func (a *Account) TraeCNCreditsState() string {
	if a == nil {
		return TraeCNCreditsStateUnknown
	}
	return TraeCNCreditsStateFor(a.TraeCNCreditsPoolMode(), a.TraeCNCreditsBalance(), time.Now())
}

// TraeCNCreditsStateFor 是上面的纯函数版本，便于测试。
func TraeCNCreditsStateFor(mode string, balance TraeCNCreditsBalance, now time.Time) string {
	if !balance.Known(now) {
		return TraeCNCreditsStateUnknown
	}
	mode = NormalizeTraeCNCreditsPoolMode(mode)
	codeUsable := !balance.CodeUnknown && balance.CodeRemaining > 0 && mode != TraeCNCreditsPoolWork
	workUsable := !balance.WorkUnknown && balance.WorkRemaining > 0 && mode != TraeCNCreditsPoolCode
	switch {
	case codeUsable:
		return TraeCNCreditsStateOK
	case workUsable:
		return TraeCNCreditsStateWorkOnly
	case balance.CodeUnknown && mode != TraeCNCreditsPoolWork,
		balance.WorkUnknown && mode != TraeCNCreditsPoolCode:
		return TraeCNCreditsStateUnknown
	default:
		return TraeCNCreditsStateExhausted
	}
}
