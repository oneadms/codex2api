package proxy

import (
	"log"

	"github.com/codex2api/database"
	"github.com/codex2api/internal/purgeprompt"
	"github.com/gin-gonic/gin"
)

func (h *Handler) applyPurgePolicy(c *gin.Context, protocol string, body []byte) ([]byte, error) {
	if h.store == nil {
		return body, nil
	}
	apiKeyID := requestAPIKeyID(c)
	policy, found := h.store.ResolvePurgePolicy(apiKeyID)
	if !found || !policy.Active() {
		return body, nil
	}
	var result purgeprompt.Result
	err := policy.RenderError
	if err == nil {
		result, err = purgeprompt.Transform(protocol, body, policy.Instruction)
	}
	if policy.Mode == database.PurgePolicyModeShadow {
		// 只记决策元数据，不记录模板、客户正文或密钥内容。
		reason := result.Skipped
		if err != nil {
			reason = err.Error()
		}
		log.Printf("[prompt-injection] mode=shadow api_key_id=%d policy_key_id=%d protocol=%s version=%d would_apply=%t instruction_bytes=%d reason=%q",
			apiKeyID, policy.APIKeyID, protocol, policy.Version, result.Applied, len(policy.Instruction), reason)
		return body, nil
	}
	if err != nil {
		return body, err
	}
	if result.Applied {
		return result.Body, nil
	}
	return body, nil
}
