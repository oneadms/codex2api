package proxy

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
)

// Trae CN 额度不足的账号不按分钟级反复试探：上游回 4008 时直接按限流处理（默认冷却
// 到下一次日探针）。每日先查询积分，余额不足时再用真实请求确认，避免查询误判
// 把实际可用的账号一直挡在调度池外。
const (
	traeCNCreditsProbeDisableEnv  = "TRAECN_CREDITS_PROBE_DISABLED"
	traeCNCreditsProbeSaltEnv     = "TRAECN_CREDITS_PROBE_SALT"
	traeCNCreditsProbeDayFormat   = "2006-01-02"
	traeCNCreditsProbePollTick    = 5 * time.Minute
	traeCNCreditsProbeMaxAttempts = 3
	traeCNCreditsProbeTimeout     = 60 * time.Second
	// traeCNCreditsProbeWindow 是探针后仍然额度不足时的冷却时长：刚好覆盖到下一次
	// 日探针，避免每 5 分钟、15 分钟空撞一次。
	traeCNCreditsProbeWindow = 24 * time.Hour
)

// traeCNCreditsProbeAttempts 记录每个账号当天已探针次数（内存即可，重启重算）。
var traeCNCreditsProbeAttempts = struct {
	sync.Mutex
	entries map[string]int
}{entries: map[string]int{}}

func traeCNCreditsProbeAttemptKey(accountID int64, day string) string {
	return fmt.Sprintf("%d|%s", accountID, day)
}

func traeCNCreditsProbeAttemptsToday(accountID int64, day string) int {
	traeCNCreditsProbeAttempts.Lock()
	defer traeCNCreditsProbeAttempts.Unlock()
	return traeCNCreditsProbeAttempts.entries[traeCNCreditsProbeAttemptKey(accountID, day)]
}

func traeCNCreditsProbeRecordAttempt(accountID int64, day string) int {
	traeCNCreditsProbeAttempts.Lock()
	defer traeCNCreditsProbeAttempts.Unlock()
	key := traeCNCreditsProbeAttemptKey(accountID, day)
	if len(traeCNCreditsProbeAttempts.entries) > 4096 {
		traeCNCreditsProbeAttempts.entries = map[string]int{}
	}
	traeCNCreditsProbeAttempts.entries[key]++
	return traeCNCreditsProbeAttempts.entries[key]
}

// TraeCNCreditsProbeDisabled 允许运维关闭日探针（TRAECN_CREDITS_PROBE_DISABLED=1）。
func TraeCNCreditsProbeDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(traeCNCreditsProbeDisableEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func traeCNCreditsProbeSalt() string {
	if value := strings.TrimSpace(os.Getenv(traeCNCreditsProbeSaltEnv)); value != "" {
		return value
	}
	return "codex2api-trae-credits-probe"
}

// traeCNCreditsProbeOffset 返回账号当天的探针时刻偏移（[0, 24h)），与签到同一套
// 派生方式：同一天同一账号总是同一个时刻，进程重启也不会把探针挪走。
func traeCNCreditsProbeOffset(day string, accountID int64, salt string) time.Duration {
	digest := sha256.Sum256([]byte(fmt.Sprintf("credits|%s|%d|%s", day, accountID, salt)))
	minutes := binary.BigEndian.Uint32(digest[:4]) % (24 * 60)
	return time.Duration(minutes) * time.Minute
}

// StartTraeCNCreditsProbeScheduler 启动每日额度探针循环。
func StartTraeCNCreditsProbeScheduler(ctx context.Context, store *auth.Store, db *database.DB) {
	if store == nil || TraeCNCreditsProbeDisabled() {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(90 * time.Second):
		}
		ticker := time.NewTicker(traeCNCreditsProbePollTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				runTraeCNCreditsProbeDue(ctx, store, db, now)
			}
		}
	}()
}

// runTraeCNCreditsProbeDue 检查并执行到点的账号；抽出来便于测试注入时间。
func runTraeCNCreditsProbeDue(ctx context.Context, store *auth.Store, db *database.DB, now time.Time) {
	if store == nil {
		return
	}
	now = now.In(time.Local)
	day := now.Format(traeCNCreditsProbeDayFormat)
	salt := traeCNCreditsProbeSalt()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	for _, account := range store.Accounts() {
		if account == nil || !account.IsTraeCNAPI() || account.DBID <= 0 {
			continue
		}
		if !traeCNCreditsProbeDue(account, day, now, midnight, salt) {
			continue
		}
		runTraeCNCreditsProbeForAccount(ctx, store, db, account, day, TraeCNCheckinHost)
	}
}

// traeCNCreditsProbeDue 判断账号今天是否该探针：
// 只探当前不可用（冷却/错误）的账号，且当天到点、当天没探够次数。
func traeCNCreditsProbeDue(account *auth.Account, day string, now, midnight time.Time, salt string) bool {
	if account == nil || account.DBID <= 0 {
		return false
	}
	if !traeCNAccountNeedsCreditsProbe(account) {
		return false
	}
	if traeCNCreditsProbeAttemptsToday(account.DBID, day) >= traeCNCreditsProbeMaxAttempts {
		return false
	}
	target := midnight.Add(traeCNCreditsProbeOffset(day, account.DBID, salt))
	return !now.Before(target)
}

// traeCNAccountNeedsCreditsProbe 只识别额度耗尽导致的停调度，普通限流、鉴权错误
// 和管理员停用不能靠余额恢复来解除。
func traeCNAccountNeedsCreditsProbe(account *auth.Account) bool {
	if account == nil {
		return false
	}
	account.Mu().RLock()
	defer account.Mu().RUnlock()
	if atomic.LoadInt32(&account.Disabled) != 0 {
		return false
	}
	switch account.Status {
	case auth.StatusCooldown:
		switch account.CooldownReason {
		case "usage_limit", "usage_limited":
			return true
		case "rate_limited":
		default:
			return false
		}
	case auth.StatusError:
	default:
		return false
	}
	return traeCNLimitKind(account.ErrorMsg, account.ErrorMsg) == "usage_limit" ||
		strings.Contains(account.ErrorMsg, "积分不足") || strings.Contains(account.ErrorMsg, "额度不足")
}

type traeCNCreditsProbeQuery func(context.Context, *auth.Account) (TraeCNCreditsSnapshot, error)

// runTraeCNCreditsProbeForAccount 执行一次额度探针：有余额即恢复；余额不足时
// 交给真实请求确认，只有明确额度耗尽才续冷却。
func runTraeCNCreditsProbeForAccount(ctx context.Context, store *auth.Store, db *database.DB, account *auth.Account, day, host string) {
	traeCNCreditsProbeRecordAttempt(account.DBID, day)
	ctx = withTraeCNResinContext(ctx)
	runTraeCNCreditsProbe(ctx, store, db, account, func(probeCtx context.Context, target *auth.Account) (TraeCNCreditsSnapshot, error) {
		return fetchTraeCNCredits(probeCtx, store, target, host, "")
	})
}

func runTraeCNCreditsProbe(ctx context.Context, store *auth.Store, db *database.DB, account *auth.Account, query traeCNCreditsProbeQuery) {
	if account == nil || query == nil {
		return
	}
	attemptCtx, cancel := context.WithTimeout(ctx, traeCNCreditsProbeTimeout)
	defer cancel()
	snapshot, err := query(attemptCtx, account)
	if err != nil {
		// 上游/网络问题不当作“额度恢复”，也不延长冷却；当天可在次数限制内重试。
		log.Printf("[traecn-credits-probe] account=%d result=query_failed error=%q", account.ID(), err.Error())
		if db != nil {
			db.InsertAccountEventAsync(account.DBID, "traecn_credits_probe_failed", err.Error())
		}
		return
	}
	result := reconcileTraeCNCredits(attemptCtx, store, account, snapshot, "")
	if result == "recovered" {
		code, _ := snapshot.Pool(TraeCNCreditsPoolCode)
		work, _ := snapshot.Pool(TraeCNCreditsPoolWork)
		log.Printf("[traecn-credits-probe] account=%d result=recovered code_remaining=%.2f work_remaining=%.2f",
			account.ID(), code.Remaining, work.Remaining)
		if db != nil {
			db.InsertAccountEventAsync(account.DBID, "traecn_credits_probe_recovered",
				"额度探测通过，已恢复调度")
		}
		return
	}
	log.Printf("[traecn-credits-probe] account=%d result=%s", account.ID(), result)
	if db != nil && result == "still_exhausted" {
		db.InsertAccountEventAsync(account.DBID, "traecn_credits_probe_exhausted", "真实请求确认积分不足，等待后续探测恢复")
	}
}
