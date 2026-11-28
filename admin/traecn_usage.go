package admin

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

func (h *Handler) GetTraeCNAccountUsage(c *gin.Context) {
	ids, err := parseAccountListIDs(c.Query("ids"))
	if err != nil || len(ids) > accountListPageMax {
		writeError(c, http.StatusBadRequest, "ids 必须是当前页的账号 ID，最多 500 个")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	accounts, err := h.db.TraeCNUsageByAccount(ctx, ids)
	if err != nil {
		writeInternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"accounts": accounts})
}

func (h *Handler) GetTraeCNModelUsage(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	models, err := h.db.TraeCNUsageByModel(ctx)
	if err != nil {
		writeInternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"models": models})
}
