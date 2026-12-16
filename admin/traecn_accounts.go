package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/codex2api/proxy"
	"github.com/codex2api/security"
	"github.com/gin-gonic/gin"
)

const traeCNImportMaxAccounts = 500

func validateSchedulerPriority(priority *int64) error {
	if priority == nil {
		return nil
	}
	if *priority < -99999 || *priority > 99999 {
		return fmt.Errorf("scheduler_priority 超出范围，必须在 -99999..99999 之间")
	}
	return nil
}

type traeCNAccountsRequest struct {
	Name              string          `json:"name"`
	RefreshTokens     json.RawMessage `json:"refresh_tokens"`
	RefreshToken      string          `json:"refresh_token"`
	ProxyURL          string          `json:"proxy_url"`
	Host              string          `json:"host"`
	Models            []string        `json:"models"`
	GroupIDs          json.RawMessage `json:"group_ids"`
	Enabled           *bool           `json:"enabled"`
	SchedulerPriority *int64          `json:"scheduler_priority"`
}

type updateTraeCNAccountRequest struct {
	Name string `json:"name"`
	Host string `json:"host"`
	// Models is a pointer so an edit that only changes host/name/proxy does not
	// accidentally clear a legacy account allowlist. An explicit empty array
	// still means "follow the whole upstream catalog".
	Models   *[]string       `json:"models"`
	ProxyURL string          `json:"proxy_url"`
	GroupIDs json.RawMessage `json:"group_ids"`
	// CreditsPool 是账号级积分池设置：空 = 不改，code 只用 IDE 侧额度，
	// work 强制走 Work 端点，auto 在 IDE 池见底、Work 池还有额度时自动切换。
	CreditsPool       string          `json:"credits_pool"`
	SchedulerPriority json.RawMessage `json:"scheduler_priority"`
}

type traeCNImportItem struct {
	Index   int64  `json:"index"`
	ID      int64  `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	UserID  string `json:"user_id,omitempty"`
	OK      bool   `json:"ok"`
	Stored  bool   `json:"stored"`
	Warning string `json:"warning,omitempty"`
	Error   string `json:"error,omitempty"`
}

func parseTraeCNRefreshTokens(raw json.RawMessage, singular string) ([]string, error) {
	values := make([]string, 0)
	if trimmed := strings.TrimSpace(string(raw)); trimmed != "" && trimmed != "null" {
		if strings.HasPrefix(trimmed, "[") {
			if err := json.Unmarshal(raw, &values); err != nil {
				return nil, fmt.Errorf("refresh_tokens 必须是字符串或字符串数组")
			}
		} else {
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return nil, fmt.Errorf("refresh_tokens 必须是字符串或字符串数组")
			}
			values = append(values, strings.FieldsFunc(value, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' })...)
		}
	}
	if strings.TrimSpace(singular) != "" {
		values = append(values, strings.FieldsFunc(singular, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' })...)
	}
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result, nil
}

// resolveTraeCNGroupIDs validates the channel before any account is created or
// edited. bindImportedAccountGroups performs the same check after insertion as
// a final database guard, but rejecting here keeps an invalid import free of
// partial side effects.
func (h *Handler) resolveTraeCNGroupIDs(ctx context.Context, raw json.RawMessage) ([]int64, error) {
	groupIDs, err := h.resolveImportGroupIDsJSON(ctx, raw)
	if err != nil || len(groupIDs) == 0 {
		return groupIDs, err
	}
	groups, err := h.db.ListAccountGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("校验分组渠道失败: %w", err)
	}
	byID := make(map[int64]database.AccountGroup, len(groups))
	for _, group := range groups {
		byID[group.ID] = group
	}
	for _, groupID := range groupIDs {
		group := byID[groupID]
		channel := database.NormalizeAccountGroupChannel(group.Channel)
		if channel != database.AccountGroupChannelTraeCN {
			return nil, fmt.Errorf("分组「%s」是 %s 渠道分组,不能加入 TRAECN 账号",
				group.Name, groupChannelDisplayName(channel))
		}
	}
	return groupIDs, nil
}

func (h *Handler) AddTraeCNAccounts(c *gin.Context) {
	var req traeCNAccountsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	name := security.SanitizeInput(strings.TrimSpace(req.Name))
	proxyURL := security.SanitizeInput(strings.TrimSpace(req.ProxyURL))
	if security.ContainsXSS(name) || security.ContainsSQLInjection(name) || utf8.RuneCountInString(name) > 100 {
		writeError(c, http.StatusBadRequest, "名称包含非法字符或长度超过100字符")
		return
	}
	if err := security.ValidateProxyURL(proxyURL); err != nil {
		writeError(c, http.StatusBadRequest, "代理URL无效")
		return
	}
	host, err := auth.NormalizeTraeCNHost(req.Host)
	if err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateSchedulerPriority(req.SchedulerPriority); err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return
	}
	refreshTokens, err := parseTraeCNRefreshTokens(req.RefreshTokens, req.RefreshToken)
	if err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return
	}
	if len(refreshTokens) == 0 {
		writeError(c, http.StatusBadRequest, "refresh_tokens 是必填字段")
		return
	}
	if len(refreshTokens) > traeCNImportMaxAccounts {
		writeError(c, http.StatusBadRequest, fmt.Sprintf("单次最多添加 %d 个 Trae CN 账号", traeCNImportMaxAccounts))
		return
	}
	models := auth.NormalizeAccountModels(req.Models)
	if len(models) > 200 {
		writeError(c, http.StatusBadRequest, "模型数量不能超过 200")
		return
	}
	for _, model := range models {
		if err := security.ValidateModelName(model); err != nil {
			writeError(c, http.StatusBadRequest, fmt.Sprintf("模型名称无效: %s", model))
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 180*time.Second)
	defer cancel()
	groupIDs, err := h.resolveTraeCNGroupIDs(ctx, req.GroupIDs)
	if err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return
	}
	existing, err := h.db.GetAllRefreshTokens(ctx)
	if err != nil {
		writeInternalError(c, err)
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	items := make([]traeCNImportItem, len(refreshTokens))
	createdIDs := make([]int64, 0, len(refreshTokens))
	var mu sync.Mutex
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for index, refreshToken := range refreshTokens {
		index, refreshToken := index, refreshToken
		wg.Add(1)
		go func() {
			defer wg.Done()
			item := traeCNImportItem{Index: int64(index + 1)}
			if existing[refreshToken] {
				item.Error = "refresh_token 已存在"
				items[index] = item
				return
			}
			accountName := name
			if accountName == "" {
				accountName = "traecn"
			}
			if len(refreshTokens) > 1 {
				accountName = fmt.Sprintf("%s-%d", accountName, index+1)
			}
			item.Name = accountName
			// Reserve the RT before contacting ExchangeToken. The reservation is
			// atomic at the database level, so concurrent import requests cannot
			// both consume and store the same rotating credential.
			// 一账号一份设备码：Trae 有风控，同设备码下的多个账号会被判定为同机
			// 批量登录。导入时就在这里绑定并落库，之后推理/签到一直用它。
			device := auth.NewTraeCNDeviceIdentity()
			credentials := map[string]interface{}{
				"upstream_type": auth.UpstreamTraeCN,
				"refresh_token": refreshToken,
				"traecn_host":   host,
				"plan_type":     "traecn",
			}
			for key, value := range device.CredentialUpdates() {
				credentials[key] = value
			}
			if len(models) > 0 {
				credentials["models"] = models
			}
			if req.SchedulerPriority != nil {
				credentials["scheduler_priority"] = *req.SchedulerPriority
			}
			// Record the setting even when the administrator leaves the list
			// empty. This is distinct from an old row whose generic `models`
			// field still needs to be treated as a legacy allowlist.
			credentials[auth.TraeCNModelAllowlistCredentialKey] = models
			credentials[auth.TraeCNModelAllowlistSetCredentialKey] = true
			id, inserted, insertErr := h.db.InsertAccountWithUpstreamIfRefreshTokenAbsent(ctx, accountName, "trae", auth.UpstreamTraeCN, refreshToken, credentials, proxyURL)
			if insertErr != nil {
				item.Error = insertErr.Error()
				items[index] = item
				return
			}
			if !inserted {
				item.Error = "refresh_token 已存在"
				items[index] = item
				return
			}
			item.ID, item.Stored = id, true
			mu.Lock()
			createdIDs = append(createdIDs, id)
			mu.Unlock()
			if !enabled {
				_ = h.db.SetAccountEnabled(ctx, id, false)
			}

			sem <- struct{}{}
			tokenCtx, tokenCancel := context.WithTimeout(ctx, auth.TraeCNExchangeTimeout)
			token, exchangeErr := auth.ExchangeTraeCNRefreshToken(tokenCtx, refreshToken, host, proxyURL, strconv.FormatInt(id, 10))
			tokenCancel()
			<-sem
			if exchangeErr == nil {
				updates := map[string]any{
					"upstream_type": auth.UpstreamTraeCN,
					"access_token":  token.AccessToken,
					"refresh_token": refreshToken,
					"expires_at":    token.ExpiresAt.UTC().Format(time.RFC3339),
				}
				if token.RefreshToken != "" {
					updates["refresh_token"] = token.RefreshToken
				}
				if token.UserID != "" {
					updates["traecn_user_id"] = token.UserID
					updates["account_id"] = token.UserID
					updates["email"] = token.UserID
					item.UserID = token.UserID
				}
				newGeneration, applied, persistErr := h.db.UpdateAccountCredentialsCAS(ctx, id, 1, updates)
				if persistErr != nil {
					item.OK = false
					item.Warning = "AT 已兑换，但凭据持久化失败: " + persistErr.Error()
				} else if !applied {
					item.OK = false
					item.Warning = fmt.Sprintf("AT 已兑换，但账号凭据已被修改，未覆盖新凭据（当前 generation=%d）", newGeneration)
				} else {
					item.OK = true
				}
			} else {
				item.OK = false
				item.Warning = "RT 已保存，但兑换 AT 失败: " + exchangeErr.Error()
				_ = h.db.UpdateCredentials(ctx, id, map[string]interface{}{"traecn_sync_error": exchangeErr.Error()})
				_ = h.db.SetError(ctx, id, exchangeErr.Error())
			}
			items[index] = item
		}()
	}
	wg.Wait()
	if len(createdIDs) > 0 {
		h.db.BatchInsertAccountEventsAsync(createdIDs, "added", "manual_traecn")
		for _, id := range createdIDs {
			if err := h.store.LoadAccountByID(ctx, id); err != nil {
				continue
			}
			if !enabled {
				h.store.ApplyAccountEnabled(id, false)
			}
		}
		if err := h.bindImportedAccountGroups(ctx, createdIDs, groupIDs); err != nil {
			for index := range items {
				if items[index].ID > 0 && items[index].Stored {
					items[index].Warning = strings.TrimSpace(strings.TrimSuffix(items[index].Warning, ".")) + "；分组绑定失败: " + err.Error()
				}
			}
		}
	}
	modelSyncIDs := make([]int64, 0, len(createdIDs))
	for _, item := range items {
		if item.OK {
			modelSyncIDs = append(modelSyncIDs, item.ID)
		}
	}
	warnings := h.syncImportedTraeCNModels(ctx, modelSyncIDs)
	for index := range items {
		if warning := warnings[items[index].ID]; warning != "" {
			items[index].Warning = strings.Trim(strings.Join([]string{items[index].Warning, warning}, "；"), "；")
		}
	}
	success, failed := 0, 0
	for _, item := range items {
		if item.Stored {
			success++
		} else {
			failed++
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"message": fmt.Sprintf("已保存 %d 个 Trae CN RT，失败 %d 个", success, failed),
		"total":   len(items), "success": success, "failed": failed, "items": items,
		"group_ids": groupIDs, "host": host,
	})
}

// fetchAndSaveTraeCNAccountModels keeps provider catalogs separate from the
// administrator allowlist. Its caller coalesces overlapping requests per account.
func (h *Handler) fetchAndSaveTraeCNAccountModels(ctx context.Context, account *auth.Account) ([]string, []string, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	models, err := proxy.FetchTraeCNModelsWithStore(ctx, h.store, account, h.store.ResolveProxyForAccount(account))
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	allowlist := account.TraeCNConfiguredModelAllowlist()
	effective := intersectTraeCNModelIDs(models, allowlist)
	syncedAt := time.Now().UTC()
	if err := h.db.UpdateCredentials(ctx, account.ID(), map[string]interface{}{
		auth.TraeCNUpstreamModelsCredentialKey:    models,
		auth.TraeCNModelAllowlistCredentialKey:    allowlist,
		auth.TraeCNModelAllowlistSetCredentialKey: true,
		auth.TraeCNModelsSyncedAtCredentialKey:    syncedAt.Format(time.RFC3339Nano),
		"models":                                  effective,
	}); err != nil {
		return nil, nil, time.Time{}, err
	}
	h.store.ApplyTraeCNUpstreamModelsWithAllowlist(account.ID(), models, syncedAt, allowlist)
	return models, effective, syncedAt, nil
}

// syncImportedTraeCNModels bounds provider requests across a batch and preserves
// saved credentials if the catalog is temporarily unavailable.
func (h *Handler) syncImportedTraeCNModels(ctx context.Context, ids []int64) map[int64]string {
	warnings := make(map[int64]string)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, id := range ids {
		wg.Add(1)
		go func(id int64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			account := h.store.FindByID(id)
			var err error
			if account == nil {
				err = fmt.Errorf("账号未加载到运行时池")
			} else {
				_, _, _, err = h.syncTraeCNAccountModels(ctx, account)
			}
			if err != nil {
				mu.Lock()
				warnings[id] = "账号已保存，但模型目录同步失败，可手动重试: " + err.Error()
				mu.Unlock()
			}
		}(id)
	}
	wg.Wait()
	return warnings
}

func (h *Handler) RefreshTraeCNAccount(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), auth.TraeCNExchangeTimeout)
	defer cancel()
	if err := h.store.RefreshTraeCNAccountByID(ctx, id); err != nil {
		writeError(c, http.StatusBadGateway, "Trae CN 刷新失败: "+err.Error())
		return
	}
	writeMessage(c, http.StatusOK, "Trae CN 账号刷新成功")
}

// UpdateTraeCNAccount updates non-secret Trae CN account settings. RT/AT are
// intentionally not accepted here; credential rotation uses the add/import
// flow so every change is explicit and auditable.
func (h *Handler) UpdateTraeCNAccount(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	var req updateTraeCNAccountRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	name := security.SanitizeInput(strings.TrimSpace(req.Name))
	proxyURL := security.SanitizeInput(strings.TrimSpace(req.ProxyURL))
	creditsPool := strings.ToLower(strings.TrimSpace(req.CreditsPool))
	switch creditsPool {
	case "", auth.TraeCNCreditsPoolAuto, auth.TraeCNCreditsPoolCode, auth.TraeCNCreditsPoolWork:
	default:
		writeError(c, http.StatusBadRequest, "积分池只能是 auto、code 或 work")
		return
	}
	if security.ContainsXSS(name) || security.ContainsSQLInjection(name) || utf8.RuneCountInString(name) > 100 {
		writeError(c, http.StatusBadRequest, "名称包含非法字符或长度超过100字符")
		return
	}
	if err := security.ValidateProxyURL(proxyURL); err != nil {
		writeError(c, http.StatusBadRequest, "代理URL无效")
		return
	}
	host, err := auth.NormalizeTraeCNHost(req.Host)
	if err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return
	}
	schedulerPriority, err := parseOptionalIntegerField(req.SchedulerPriority, "scheduler_priority", -99999, 99999)
	if err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return
	}
	var models []string
	if req.Models != nil {
		models = auth.NormalizeAccountModels(*req.Models)
	}
	if len(models) > 200 {
		writeError(c, http.StatusBadRequest, "模型数量不能超过 200")
		return
	}
	for _, model := range models {
		if err := security.ValidateModelName(model); err != nil {
			writeError(c, http.StatusBadRequest, fmt.Sprintf("模型名称无效: %s", model))
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	row, err := h.db.GetAccountByID(ctx, id)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "no rows") {
			writeError(c, http.StatusNotFound, "账号不存在")
			return
		}
		writeInternalError(c, err)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(row.GetCredential("upstream_type")), auth.UpstreamTraeCN) {
		writeError(c, http.StatusBadRequest, "仅 Trae CN 账号支持该设置")
		return
	}
	if req.Models == nil {
		// The current UI no longer exposes a hand-maintained model field. Keep
		// any existing allowlist when editing unrelated account settings; the
		// upstream catalog is refreshed separately by the sync action.
		if h.store != nil {
			if account := h.store.FindByID(id); account != nil {
				models = account.TraeCNConfiguredModelAllowlist()
			}
		}
		if models == nil {
			models = auth.NormalizeAccountModels(row.GetCredentialStringSlice(auth.TraeCNModelAllowlistCredentialKey))
			if len(models) == 0 && !row.GetCredentialBool(auth.TraeCNModelAllowlistSetCredentialKey) &&
				len(row.GetCredentialStringSlice(auth.TraeCNUpstreamModelsCredentialKey)) == 0 {
				// Pre-catalog rows stored the optional narrowing list in the
				// generic models field.
				models = auth.NormalizeAccountModels(row.GetCredentialStringSlice("models"))
			}
		}
	}
	groupIDs, err := h.resolveTraeCNGroupIDs(ctx, req.GroupIDs)
	if err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return
	}
	effectiveModels := models
	if account := h.store.FindByID(id); account != nil {
		effectiveModels = account.TraeCNModelsForAllowlist(models)
	}
	credentials := map[string]interface{}{
		"upstream_type": auth.UpstreamTraeCN,
		"traecn_host":   host,
		"plan_type":     "traecn",
		// Keep the generic projection for older clients, while the dedicated
		// field records that this list is an optional account-level narrowing.
		"models":                                  effectiveModels,
		auth.TraeCNModelAllowlistCredentialKey:    models,
		auth.TraeCNModelAllowlistSetCredentialKey: true,
	}
	// 空值保持原样，避免只想改名字的客户端把积分池设置清掉。
	if creditsPool != "" {
		credentials[auth.TraeCNCreditsPoolCredentialKey] = creditsPool
	}
	if schedulerPriority.Set {
		priority := int64(0)
		if schedulerPriority.Value.Valid {
			priority = schedulerPriority.Value.Int64
		}
		credentials["scheduler_priority"] = priority
	}
	if err := h.db.UpdateCredentials(ctx, id, credentials); err != nil {
		writeInternalError(c, err)
		return
	}
	if err := h.db.UpdateAccountProxyURL(ctx, id, proxyURL); err != nil {
		writeInternalError(c, err)
		return
	}
	if err := h.db.UpdateAccountName(ctx, id, name); err != nil {
		writeInternalError(c, err)
		return
	}
	if h.store != nil {
		h.store.ApplyTraeCNConfig(id, host, models, proxyURL)
		if schedulerPriority.Set {
			h.store.ApplyAccountSchedulerPriority(id, nullableInt64Pointer(schedulerPriority.Value))
		}
	}
	if err := h.bindImportedAccountGroups(ctx, []int64{id}, groupIDs); err != nil {
		writeError(c, http.StatusInternalServerError, "分组绑定失败: "+err.Error())
		return
	}
	h.db.InsertAccountEventAsync(id, "updated", "manual_traecn")
	writeMessage(c, http.StatusOK, "Trae CN 账号设置已更新")
}

// TriggerTraeCNCheckin 手动触发一次积分签到（供管理台按钮/排障使用）。
// 自动签到每天一次、时刻随机；手动触发同样把当天标记为已签到，避免与调度器重复领取。
func (h *Handler) TriggerTraeCNCheckin(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, http.StatusBadRequest, "无效的账号 ID")
		return
	}
	if h == nil || h.store == nil {
		writeError(c, http.StatusServiceUnavailable, "账号服务不可用")
		return
	}
	account := h.store.FindByID(id)
	if account == nil || !account.IsTraeCNAPI() {
		writeError(c, http.StatusNotFound, "Trae CN 账号不存在")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 60*time.Second)
	defer cancel()
	outcome, checkinErr := proxy.RunTraeCNCheckin(ctx, h.store, account, "")
	message := outcome.Message()
	snapshot := auth.TraeCNCheckinSnapshot{Date: time.Now().Format("2006-01-02"), At: time.Now(), Credits: outcome.Status.Credits, Result: message}
	if checkinErr != nil {
		snapshot.Result = fmt.Sprintf("签到失败（出口 %s）: %v", outcome.Egress, checkinErr)
		snapshot.Credits = 0
	}
	h.store.PersistTraeCNCheckin(id, snapshot)
	if h.db != nil {
		h.db.InsertAccountEventAsync(id, "traecn_checkin", snapshot.Result)
	}
	if checkinErr != nil {
		writeError(c, http.StatusBadGateway, snapshot.Result)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"message":    message,
		"checked_in": outcome.CheckedIn,
		"claimed":    outcome.Claimed,
		"skipped":    outcome.Skipped,
		"credits":    outcome.Status.Credits,
		"extra":      outcome.Status.Extra,
		"date":       snapshot.Date,
	})
}

// traeCNCheckinTask 是批量签到的一个工作单元：目标账号加上它的数据库 ID。
// DBID 与运行时 ID 一致，事件与去重记录都使用它，避免两个 ID 各写各的。
type traeCNCheckinTask struct {
	account *auth.Account
	dbID    int64
}

// traeCNCheckinProgress 把单账号结果汇成批量事件，供 SSE 进度与结果弹窗使用。
func (h *Handler) traeCNCheckinProgress(
	onProgress func(batchOperationEvent),
	task traeCNCheckinTask,
	current, total int,
	success, failed int64,
	status, message string,
) {
	if onProgress == nil {
		return
	}
	name, email := h.accountOperationIdentity(task.dbID)
	event := batchOperationEvent{
		Type:         "progress",
		Action:       "traecn_batch_checkin",
		Status:       status,
		Current:      current,
		Total:        total,
		Success:      success,
		Failed:       failed,
		AccountID:    task.dbID,
		AccountName:  name,
		AccountEmail: email,
		Message:      message,
	}
	if status == "failed" {
		event.Error = message
	}
	onProgress(event)
}

// runTraeCNBatchCheckin 对给定的账号并发签到，并发度固定为 3：足够快，
// 又不至于把签到接口或账号代理出口打热。失败只计入计数，不中断整批。
func (h *Handler) runTraeCNBatchCheckin(ctx context.Context, tasks []traeCNCheckinTask, onProgress func(batchOperationEvent)) (int64, int64) {
	total := len(tasks)
	var success, failed int64
	var completed int
	var progressMu sync.Mutex
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup

	for _, task := range tasks {
		wg.Add(1)
		go func(task traeCNCheckinTask) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			// 单账号签到上限 60 秒，超时或失败都不影响其它账号。
			attemptCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
			defer cancel()
			outcome, checkinErr := proxy.RunTraeCNCheckin(attemptCtx, h.store, task.account, "")
			message := outcome.Message()
			snapshot := auth.TraeCNCheckinSnapshot{
				Date:    time.Now().Format("2006-01-02"),
				At:      time.Now(),
				Credits: outcome.Status.Credits,
				Result:  message,
			}
			status := "success"
			if checkinErr != nil {
				status = "failed"
				snapshot.Result = fmt.Sprintf("签到失败（出口 %s）: %v", outcome.Egress, checkinErr)
				snapshot.Credits = 0
			}
			h.store.PersistTraeCNCheckin(task.dbID, snapshot)
			if h.db != nil {
				h.db.InsertAccountEventAsync(task.dbID, "traecn_checkin", snapshot.Result)
			}
			if checkinErr != nil {
				log.Printf("[traecn-checkin] 账号 %d 批量签到失败（出口 %s）: %v", task.dbID, outcome.Egress, checkinErr)
			}

			// 串行更新计数并发送进度，保证汇总一致且 SSE 写入不会交错。
			progressMu.Lock()
			if status == "success" {
				success++
			} else {
				failed++
			}
			completed++
			h.traeCNCheckinProgress(onProgress, task, completed, total, success, failed, status, snapshot.Result)
			progressMu.Unlock()
		}(task)
	}
	wg.Wait()
	return success, failed
}

// BatchCheckinTraeCNAccounts 批量触发积分签到，行为与单账号手动签到一致。
// POST /api/admin/accounts/traecn/batch-checkin（stream=true 时返回 SSE 进度）。
func (h *Handler) BatchCheckinTraeCNAccounts(c *gin.Context) {
	if h == nil || h.store == nil {
		writeError(c, http.StatusServiceUnavailable, "账号服务不可用")
		return
	}
	var req batchAccountIDsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, http.StatusBadRequest, "请求格式错误")
		return
	}
	if req.IDs != nil && req.Selector != nil {
		writeError(c, http.StatusBadRequest, "ids 与 selector 不能同时提供")
		return
	}
	var ids []int64
	if req.IDs != nil {
		ids = uniqueAccountIDs(*req.IDs)
	}
	if req.Selector != nil {
		// 选择器按渠道解析，TRAECN 页面传 channel=traecn，防止误签其它渠道账号。
		selectorCtx, selectorCancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
		resolvedIDs, err := h.resolveAccountOperationSelector(selectorCtx, req.Selector)
		selectorCancel()
		if err != nil {
			writeError(c, http.StatusBadRequest, err.Error())
			return
		}
		ids = resolvedIDs
	}
	if len(ids) == 0 {
		writeError(c, http.StatusBadRequest, "请提供要签到的账号 ID 列表")
		return
	}

	// 只保留 Trae CN 账号； selector 之外防御性过滤运行时不存在或渠道不符的 ID。
	tasks := make([]traeCNCheckinTask, 0, len(ids))
	for _, id := range ids {
		account := h.store.FindByID(id)
		if account == nil || !account.IsTraeCNAPI() {
			continue
		}
		tasks = append(tasks, traeCNCheckinTask{account: account, dbID: id})
	}
	if len(tasks) == 0 {
		writeError(c, http.StatusNotFound, "没有可签到的 Trae CN 账号")
		return
	}
	total := len(tasks)

	if strings.EqualFold(c.Query("stream"), "true") {
		setupSSE(c)
		sendSSEJSON(c, batchOperationEvent{Type: "start", Action: "traecn_batch_checkin", Total: total})
		success, failed := h.runTraeCNBatchCheckin(c.Request.Context(), tasks, func(event batchOperationEvent) {
			sendSSEJSON(c, event)
		})
		sendSSEJSON(c, batchOperationEvent{
			Type:    "complete",
			Action:  "traecn_batch_checkin",
			Current: total,
			Total:   total,
			Success: success,
			Failed:  failed,
		})
		return
	}

	success, failed := h.runTraeCNBatchCheckin(c.Request.Context(), tasks, nil)
	c.JSON(http.StatusOK, gin.H{
		"message": fmt.Sprintf("已签到 %d 个账号，失败 %d 个", success, failed),
		"success": success,
		"failed":  failed,
	})
}
