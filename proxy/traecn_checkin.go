package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/security"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

// Trae CN 的积分签到走账号体系域名（不是推理用的 mchost host），认证头沿用同一枚
// Cloud-IDE-JWT 访问令牌，但要求额外的市场客户端标识。
const (
	TraeCNCheckinHost       = "https://api.trae.cn"
	traeCNCheckinStatusPath = "/trae/api/v2/ug/checkin_credits/status"
	traeCNCheckinClaimPath  = "/trae/api/v2/ug/checkin_credits/claim"
)

// traeCNCheckinMarketClientID 是桌面端上报的市场客户端标识。
const traeCNCheckinMarketClientID = "VSCode 1.107.1"

// traeCNCheckinEgressLabel 只保留出口的 host:port：账号事件和日志里绝不能出现代理凭据。
// 账号没配代理时记 none，此时进程环境代理（HTTP(S)_PROXY）仍可能生效。
func traeCNCheckinEgressLabel(proxyURL string) string {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		return "none"
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return "configured"
	}
	return parsed.Host
}

var (
	traeCNCheckinHTMLTitleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	traeCNCheckinRayIDRe     = regexp.MustCompile(`(?is)Cloudflare Ray ID:[^<]*<strong[^>]*>([^<]+)</strong>`)
	traeCNCheckinTagRe       = regexp.MustCompile(`(?s)<[^>]*>`)
)

// traeCNCheckinErrorSummary 把上游错误体压成一行可读文本。签到失败时上游可能回整页
// HTML（Cloudflare/代理的 502 页面），原样写进账号事件既看不懂也看不出是谁拒的，
// 这里只保留页面标题与 Cloudflare Ray ID。
func traeCNCheckinErrorSummary(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return ""
	}
	if strings.HasPrefix(text, "<") {
		var parts []string
		if match := traeCNCheckinHTMLTitleRe.FindStringSubmatch(text); len(match) == 2 {
			parts = append(parts, strings.Join(strings.Fields(match[1]), " "))
		}
		if match := traeCNCheckinRayIDRe.FindStringSubmatch(text); len(match) == 2 {
			parts = append(parts, "Ray "+strings.TrimSpace(match[1]))
		}
		if len(parts) == 0 {
			parts = append(parts, strings.Join(strings.Fields(traeCNCheckinTagRe.ReplaceAllString(text, " ")), " "))
		}
		text = strings.Join(parts, " | ")
	}
	return security.SafeTruncate(text, 200)
}

type traeCNCheckinStatus struct {
	Code      int64
	Enabled   bool
	CheckedIn bool
	Credits   int64
	Extra     int64
	Message   string
}

// traeCNCheckinOutcome 是单次签到尝试的结果，供调度器与管理台共用。
type traeCNCheckinOutcome struct {
	CheckedIn bool
	Claimed   bool
	// Egress 记录本次固定使用的脱敏出口，失败日志不再根据热更新后的配置推断。
	Egress string
	// Skipped 非空表示没有发起领取：disabled（上游关闭签到）、already（今天已签）、
	// not_enabled（本账号无签到资格）。
	Skipped string
	Status  traeCNCheckinStatus
}

// Message 生成一句可读结果，写入账号事件。
func (o traeCNCheckinOutcome) Message() string {
	switch {
	case o.Skipped == "disabled":
		return "上游未开启签到"
	case o.Skipped == "not_enabled":
		return "账号没有签到资格"
	case o.Skipped == "already":
		return fmt.Sprintf("今日已签到（积分 %d）", o.Status.Credits)
	case o.Claimed:
		return fmt.Sprintf("签到成功（积分 %d，额外 %d）", o.Status.Credits, o.Status.Extra)
	default:
		return o.Status.Message
	}
}

// RunTraeCNCheckin 查询并领取签到奖励，再探测实际可用额度以恢复调度。
func RunTraeCNCheckin(ctx context.Context, store *auth.Store, account *auth.Account, proxyOverride string) (traeCNCheckinOutcome, error) {
	return runTraeCNCheckin(ctx, store, account, proxyOverride, TraeCNCheckinHost)
}

func runTraeCNCheckin(ctx context.Context, store *auth.Store, account *auth.Account, proxyOverride, host string) (traeCNCheckinOutcome, error) {
	var outcome traeCNCheckinOutcome
	if account == nil || !account.IsTraeCNAPI() {
		return outcome, fmt.Errorf("traecn account is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(proxyOverride) == "" {
		account.Mu().RLock()
		proxyOverride = strings.TrimSpace(account.ProxyURL)
		account.Mu().RUnlock()
	}
	// 刷新令牌、查询状态和领取共用同一份 Resin 配置，避免热更新时中途切换出口。
	ctx = withTraeCNResinContext(ctx)
	viaResin := IsResinEnabledForContext(ctx) && account.ID() > 0
	outcome.Egress = traeCNCheckinEgressLabel(proxyOverride)
	if viaResin {
		if ResinPlatformFromContext(ctx) == "" {
			ctx = WithResinPlatform(ctx, ResinPlatformForSessionFromContext(ctx, ""))
		}
		outcome.Egress = "resin"
	}
	// 签到与推理共用同一枚会轮换的 RT/AT：先确保令牌有效再发请求。
	var err error
	if store != nil {
		err = store.EnsureTraeCNAccountWithProxy(ctx, account, proxyOverride)
	} else {
		err = account.EnsureTraeCNAccessToken(ctx, proxyOverride, false)
	}
	if err != nil {
		return outcome, fmt.Errorf("refresh Trae CN token: %w", err)
	}
	_, accessToken := account.TraeCNCredentials()
	if strings.TrimSpace(accessToken) == "" {
		return outcome, fmt.Errorf("traecn credentials are incomplete")
	}
	host = strings.TrimRight(strings.TrimSpace(host), "/")
	if host == "" {
		host = TraeCNCheckinHost
	}
	defer func() {
		if !outcome.Claimed && !outcome.CheckedIn {
			return
		}
		// 签到奖励数不等于可用余额；今日已签也要探测，允许恢复此前耗尽的账号。
		// 查询失败保留签到成功结果，后续仍由额度探针继续确认。
		if _, probeErr := queryTraeCNCredits(ctx, store, account, host, proxyOverride); probeErr != nil {
			log.Printf("[traecn-checkin] account=%d result=credits_query_failed error=%q", account.ID(), probeErr.Error())
		}
	}()
	post := func(path string) (gjson.Result, error) {
		requestCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		body, _ := json.Marshal(map[string]any{"req_source": 1})
		egress := ResolveCodexEgressForContext(ctx, account, host+path, proxyOverride)
		endpoint := egress.URL
		req, requestErr := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, bytes.NewReader(body))
		if requestErr != nil {
			return gjson.Result{}, requestErr
		}
		req.Header = auth.TraeCNCheckinHeaders(account, accessToken, uuid.NewString())
		egress.ApplyHeaders(req.Header)
		resp, requestErr := egress.Client().Do(req)
		if requestErr != nil {
			// http.Client 的错误包含完整请求地址，Resin 路径中的访问令牌不能写入日志。
			if viaResin {
				if urlErr, ok := requestErr.(*url.Error); ok {
					requestErr = urlErr.Err
				}
			}
			return gjson.Result{}, requestErr
		}
		defer resp.Body.Close()
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if readErr != nil {
			return gjson.Result{}, readErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return gjson.Result{}, fmt.Errorf("HTTP %d %s", resp.StatusCode, traeCNCheckinErrorSummary(raw))
		}
		return gjson.ParseBytes(raw), nil
	}

	statusOf := func(root gjson.Result) traeCNCheckinStatus {
		return traeCNCheckinStatus{
			Code:      root.Get("code").Int(),
			Enabled:   !root.Get("enable").Exists() || root.Get("enable").Bool(),
			CheckedIn: root.Get("checked_in").Bool(),
			Credits:   root.Get("credits").Int(),
			Extra:     root.Get("extra_credits").Int(),
			Message:   strings.TrimSpace(root.Get("message").String()),
		}
	}

	root, err := post(traeCNCheckinStatusPath)
	if err != nil {
		return outcome, fmt.Errorf("traecn checkin status: %w", err)
	}
	outcome.Status = statusOf(root)
	if !outcome.Status.Enabled {
		outcome.Skipped = "disabled"
		return outcome, nil
	}
	if outcome.Status.CheckedIn {
		outcome.Skipped = "already"
		outcome.CheckedIn = true
		return outcome, nil
	}
	claim, err := post(traeCNCheckinClaimPath)
	if err != nil {
		return outcome, fmt.Errorf("traecn checkin claim: %w", err)
	}
	if code := claim.Get("code").Int(); code != 0 {
		message := strings.TrimSpace(claim.Get("message").String())
		if message == "" {
			message = "上游拒绝签到"
		}
		return outcome, fmt.Errorf("traecn checkin claim: %s (code %d)", message, code)
	}
	outcome.Claimed = true
	// 领取后重新读一次状态：积分与额外积分只有状态接口会回。
	if latest, latestErr := post(traeCNCheckinStatusPath); latestErr == nil {
		outcome.Status = statusOf(latest)
		outcome.CheckedIn = outcome.Status.CheckedIn
	} else {
		outcome.CheckedIn = true
	}
	return outcome, nil
}
