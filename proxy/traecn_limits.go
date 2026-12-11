package proxy

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/codex2api/auth"
	"github.com/tidwall/gjson"
)

// TRAE 的业务错误可能藏在 HTTP 200 流内，限流与额度耗尽都需要按 429 处理。
func IsTraeCNRateLimitError(payload []byte) bool {
	return traeCNLimitPayloadKind(payload) != ""
}

func IsTraeCNQuotaError(payload []byte) bool {
	return traeCNLimitPayloadKind(payload) == "usage_limit"
}

func traeCNLimitPayloadKind(payload []byte) string {
	if !gjson.ValidBytes(payload) {
		return ""
	}
	root := gjson.ParseBytes(payload)
	if root.Type == gjson.String {
		root = gjson.Parse(root.String())
	}
	for depth := 0; depth <= 4; depth++ {
		current := root
		explicitError := false
		for _, path := range []string{"response.error", "response.status_details.error", "error"} {
			if nested := root.Get(path); nested.IsObject() {
				current, explicitError = nested, true
				break
			}
		}
		code := traeFirstText(current, "code", "error_code", "errorCode") + " " + current.Get("type").String()
		message := traeFirstText(current, "message", "msg", "detail", "extra.message")
		if message == "" && current.Get("error").Type == gjson.String {
			message = current.Get("error").String()
		}
		kind := traeCNLimitKind(code, message)
		if kind != "" || explicitError {
			return kind
		}
		if nested := root.Get("data"); nested.IsObject() {
			root = nested
		} else {
			break
		}
	}
	return ""
}

func traeCNLimitKind(code, message string) string {
	fields := strings.Fields(strings.ToLower(code))
	message = strings.ToLower(strings.TrimSpace(message))
	for _, field := range fields {
		switch field {
		case "4008", "insufficient_quota", "quota_exceeded", "quota_exhausted", "usage_limit_reached", "usage_limited":
			return "usage_limit"
		}
	}
	if strings.Contains(message, "exceeded the quota") || strings.Contains(message, "quota has been exhausted") {
		return "usage_limit"
	}
	for _, field := range fields {
		switch field {
		case "4011", "429", "rate_limit", "rate_limited", "rate_limit_exceeded":
			return "rate_limited"
		}
	}
	if strings.Contains(message, "exceeded the rate limit") || strings.Contains(message, "too many requests") || strings.Contains(message, "rate limit exceeded") {
		return "rate_limited"
	}
	return ""
}

// 错误体只检查有界前缀，并原样交还调用方；大型或非 JSON 错误不猜测状态码。
func normalizeTraeCNLimitHTTPResponse(resp *http.Response) {
	if resp == nil || resp.Body == nil || resp.StatusCode < 400 {
		return
	}
	const maxErrorBytes = 64 << 10
	original := resp.Body
	prefix, err := io.ReadAll(io.LimitReader(original, maxErrorBytes+1))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(prefix), original), original}
	if err == nil && len(prefix) <= maxErrorBytes && IsTraeCNRateLimitError(prefix) {
		resp.StatusCode = http.StatusTooManyRequests
		resp.Status = "429 Too Many Requests"
	}
}

// traeCNErrorBodyPrefix 读取错误响应体的前缀并原样放回，供日志记录使用。
// 上层日志对非 JSON 体一律省略（避免打印 HTML 错误页），而 Trae 的 4xx 恰恰是很短的
// 纯文本（例如 "invalid request"），省略后这类拒绝就彻底无法定位。
func traeCNErrorBodyPrefix(resp *http.Response) []byte {
	if resp == nil || resp.Body == nil {
		return nil
	}
	const maxBytes = 128
	original := resp.Body
	prefix, err := io.ReadAll(io.LimitReader(original, maxBytes))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(prefix), original), original}
	if err != nil {
		return nil
	}
	return prefix
}

// 账号被明确拒绝时需要退出调度，不能受普通中转默认关闭模型冷却的设置影响。
// 未给出恢复时间时采用短期冷却；该时长不代表上游额度的实际重置周期。
func applyTraeCNLimitCooldown(store *auth.Store, account *auth.Account, payload []byte, resp *http.Response) codex429Decision {
	now := time.Now()
	// 额度不足的报错里带着分池余额：记下来，下一次请求就能切到 Work 池。
	recordTraeCNCreditsRemainFromPayload(account, payload)
	reason, duration := "rate_limited", time.Minute
	switchPool := false
	if IsTraeCNQuotaError(payload) {
		// 真实请求明确拒绝额度后才进入长冷却，等待签到或后续探测恢复。
		reason, duration = "usage_limit", traeCNQuotaCooldown()
		if account != nil && account.TraeCNCreditsState() == auth.TraeCNCreditsStateWorkOnly {
			// 唯一例外：Code 池见底但 Work 池还有额度，账号立刻可用，只做换池冷却。
			reason, duration = "usage_limit", traeCNWorkPoolSwitchCooldown
			switchPool = true
		}
	}
	hint := parseRetryAfterHeaderAt(firstGJSONString(payload, "error.retry_after", "response.error.retry_after", "response.status_details.error.retry_after", "retry_after"), now)
	if resetAt, ok := parseRetryAfterResetAt(responseFailedErrorBody(payload), now); ok {
		hint = max(hint, resetAt.Sub(now))
	}
	if resp != nil {
		hint = max(hint, parseRetryAfterHeaderAt(resp.Header.Get("Retry-After"), now))
	}
	if hint > 0 && !switchPool {
		duration = min(hint, 24*time.Hour)
	}
	if account != nil {
		account.Mu().RLock()
		if !switchPool && account.CooldownReason == "rate_limited" && account.CooldownUtil.After(now.Add(duration)) {
			duration = account.CooldownUtil.Sub(now)
		}
		account.Mu().RUnlock()
	}
	decision := codex429Decision{Scope: rateLimitScopeAccount, Reason: reason, Cooldown: duration, ResetAt: now.Add(duration)}
	if store != nil && account != nil {
		store.MarkCooldownWithError(account, duration, "rate_limited", usageLogErrorMessage(http.StatusTooManyRequests, payload))
		log.Printf("[TRAECN] stage=cooldown account=%d reason=%q cooldown_seconds=%d", account.ID(), reason, int(duration/time.Second))
	}
	return decision
}

// 额度不足（4008）不是瞬时抖动：积分要等签到或订阅周期重置才会回来，所以默认直接
// 按限流处理到下一次日探针（24 小时），由每日探针确认额度恢复后再解冻，而不是每
// 5 分钟、15 分钟空撞一次。余额查询发现额度已经回来时会提前解冻
// （见 liftTraeCNCreditsCooldown）。
const (
	traeCNQuotaCooldownDefault = traeCNCreditsProbeWindow
	traeCNQuotaCooldownMin     = 5 * time.Minute
	traeCNQuotaCooldownMax     = 24 * time.Hour
	traeCNQuotaCooldownEnv     = "TRAECN_QUOTA_COOLDOWN_MINUTES"
)

// traeCNQuotaCooldown 允许运维调整额度不足的冷却时长（分钟，5–1440，默认 1440）。
func traeCNQuotaCooldown() time.Duration {
	raw := strings.TrimSpace(os.Getenv(traeCNQuotaCooldownEnv))
	if raw == "" {
		return traeCNQuotaCooldownDefault
	}
	minutes, err := strconv.Atoi(raw)
	if err != nil || minutes <= 0 {
		return traeCNQuotaCooldownDefault
	}
	duration := time.Duration(minutes) * time.Minute
	if duration < traeCNQuotaCooldownMin {
		return traeCNQuotaCooldownMin
	}
	if duration > traeCNQuotaCooldownMax {
		return traeCNQuotaCooldownMax
	}
	return duration
}

// traeCNWorkPoolSwitchCooldown 是「换池」用的短冷却：IDE 池刚报额度不足、Work 池还
// 有积分时只挡一下，让重试尽快用 Work 端点，而不是把账号整整停 5 分钟。
const traeCNWorkPoolSwitchCooldown = 5 * time.Second

// isTraeCNGatewayTransientStatus 识别 TRAE 网关边缘的瞬时故障。
//
// 502/503/504 是 Trae 前置网关（不是模型服务）在排队、重启或回源超时时给出的
// 状态码，响应体往往只有几十字节的非 JSON 文本。它描述的是这一跳链路，与账号
// 额度、令牌、健康度都无关：同一个账号过一会儿再发就能成功。
func isTraeCNGatewayTransientStatus(code int) bool {
	return code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

// traeCNNonPenalizingUpstreamFailure 判断这次失败不该计入账号健康度。
//
// 网关 5xx 换号即可继续，若照常按 server 失败扣分（每次连击 -6、并发上限减半），
// 高峰期一次抖动就会把整池账号逐个压到不可用，形成"502 之后所有号都死了"的雪崩。
func traeCNNonPenalizingUpstreamFailure(account *auth.Account, statusCode int) bool {
	if account == nil || !account.IsTraeCNAPI() {
		return false
	}
	return isTraeCNGatewayTransientStatus(statusCode)
}

// shouldRetryTraeCNGatewayStatus 让 TRAE 链路在网关 5xx 时换号重试，不依赖全局
// http_5xx 持续重试策略：那条策略是给 Codex 官方链路用的，TRAE 中转默认关闭时
// 502 会直接透传给下游，客户端看到的就是"跑着跑着断了"。
func shouldRetryTraeCNGatewayStatus(statusCode int, generalRetries *int, maxGeneralRetries int) bool {
	if !isTraeCNGatewayTransientStatus(statusCode) {
		return false
	}
	if generalRetries == nil || !retryBudgetAvailable(*generalRetries, maxGeneralRetries) {
		return false
	}
	*generalRetries++
	return true
}
