package admin

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/codex2api/auth"
	"github.com/codex2api/database"
	"github.com/codex2api/internal/purgeprompt"
	"github.com/gin-gonic/gin"
)

type purgePolicyListResponse struct {
	Policies  []*database.PurgePolicySummary `json:"policies"`
	KeyCount  int                            `json:"key_count"`
	HasGlobal bool                           `json:"has_global"`
}

type purgePolicyWriteRequest struct {
	Enabled  bool   `json:"enabled"`
	Mode     string `json:"mode"`
	Target   string `json:"target"`
	Marker   string `json:"marker"`
	Prefix   string `json:"prefix"`
	Template string `json:"template"`
}

func (h *Handler) ListPurgePolicies(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	policies, err := h.db.ListPurgePolicies(ctx)
	if err != nil {
		writeInternalError(c, err)
		return
	}
	keyCount, hasGlobal := h.store.PurgePolicyStatus()
	c.JSON(http.StatusOK, purgePolicyListResponse{
		Policies:  policies,
		KeyCount:  keyCount,
		HasGlobal: hasGlobal,
	})
}

func (h *Handler) GetPurgePolicy(c *gin.Context) {
	apiKeyID, ok := purgePolicyParam(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	policy, err := h.db.GetPurgePolicy(ctx, apiKeyID)
	if err != nil {
		if database.PurgePolicyMissing(err) {
			c.JSON(http.StatusOK, gin.H{"policy": nil, "api_key_id": apiKeyID})
			return
		}
		writeInternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"policy": policy})
}

func (h *Handler) SavePurgePolicy(c *gin.Context) {
	apiKeyID, ok := purgePolicyParam(c)
	if !ok {
		return
	}
	var request purgePolicyWriteRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		writeError(c, http.StatusBadRequest, "请求体无效")
		return
	}
	policy := &database.PurgePolicy{
		APIKeyID: apiKeyID,
		Enabled:  request.Enabled,
		Mode:     request.Mode,
		Target:   request.Target,
		Marker:   request.Marker,
		Prefix:   request.Prefix,
		Template: request.Template,
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	if err := h.store.SavePurgePolicy(ctx, policy); err != nil {
		switch {
		case errors.Is(err, auth.ErrInvalidPurgePolicy):
			writeError(c, http.StatusBadRequest, err.Error())
		case database.PurgePolicyMissing(err):
			writeError(c, http.StatusNotFound, "API Key 不存在")
		default:
			writeInternalError(c, err)
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"policy": policy})
}

func (h *Handler) DeletePurgePolicy(c *gin.Context) {
	apiKeyID, ok := purgePolicyParam(c)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	if err := h.store.DeletePurgePolicy(ctx, apiKeyID); err != nil {
		writeInternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": apiKeyID})
}

func (h *Handler) PreviewPurgePolicy(c *gin.Context) {
	var request purgePolicyWriteRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		writeError(c, http.StatusBadRequest, "请求体无效")
		return
	}
	if _, ok := database.NormalizePurgePolicyTarget(request.Target); !ok {
		writeError(c, http.StatusBadRequest, "target 仅支持 system")
		return
	}
	rendered, err := purgeprompt.Render(request.Template, request.Prefix, request.Marker)
	if err != nil {
		writeError(c, http.StatusBadRequest, err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"instruction": rendered,
		"bytes":       len(rendered),
	})
}

func purgePolicyParam(c *gin.Context) (int64, bool) {
	raw := strings.TrimSpace(c.Param("api_key_id"))
	if raw == "" {
		writeError(c, http.StatusBadRequest, "api_key_id 不能为空")
		return 0, false
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		writeError(c, http.StatusBadRequest, "api_key_id 无效")
		return 0, false
	}
	return value, true
}
