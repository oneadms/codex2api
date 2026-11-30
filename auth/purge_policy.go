package auth

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/codex2api/database"
	"github.com/codex2api/internal/purgeprompt"
)

var ErrInvalidPurgePolicy = errors.New("提示词注入策略无效")

type PublishedPurgePolicy struct {
	APIKeyID    int64
	Enabled     bool
	Mode        string
	Version     int64
	Instruction string
	RenderError error
}

func (policy PublishedPurgePolicy) Active() bool {
	return policy.Enabled && (policy.Mode == database.PurgePolicyModeShadow || policy.Mode == database.PurgePolicyModeEnforce)
}

func buildPurgePolicyEntry(row *database.PurgePolicy) PublishedPurgePolicy {
	mode, _ := database.NormalizePurgePolicyMode(row.Mode)
	entry := PublishedPurgePolicy{APIKeyID: row.APIKeyID, Enabled: row.Enabled, Mode: mode, Version: row.Version}
	if entry.Active() {
		entry.Instruction, entry.RenderError = purgeprompt.Render(row.Template, row.Prefix, row.Marker)
	}
	return entry
}

func (s *Store) LoadPurgePolicies(ctx context.Context) error {
	if s.db == nil {
		return nil
	}
	s.purgePoliciesMu.Lock()
	defer s.purgePoliciesMu.Unlock()
	rows, err := s.db.ListPurgePoliciesWithTemplates(ctx)
	if err != nil {
		return err
	}
	snapshot := make(map[int64]PublishedPurgePolicy, len(rows))
	for _, row := range rows {
		snapshot[row.APIKeyID] = buildPurgePolicyEntry(row)
	}
	s.purgePolicies.Store(snapshot)
	return nil
}

// ResolvePurgePolicy 优先返回 Key 自己的配置，即使它已关闭；只有没绑定的 Key 才继承全局默认。
func (s *Store) ResolvePurgePolicy(apiKeyID int64) (PublishedPurgePolicy, bool) {
	snapshot, _ := s.purgePolicies.Load().(map[int64]PublishedPurgePolicy)
	if entry, found := snapshot[apiKeyID]; found {
		return entry, true
	}
	entry, found := snapshot[0]
	return entry, found
}

func (s *Store) PurgePolicyStatus() (keyCount int, hasGlobal bool) {
	snapshot, _ := s.purgePolicies.Load().(map[int64]PublishedPurgePolicy)
	_, hasGlobal = snapshot[0]
	keyCount = len(snapshot)
	if hasGlobal {
		keyCount--
	}
	return keyCount, hasGlobal
}

func (s *Store) SavePurgePolicy(ctx context.Context, row *database.PurgePolicy) error {
	mode, ok := database.NormalizePurgePolicyMode(row.Mode)
	if !ok {
		return fmt.Errorf("%w: mode 仅支持 off、shadow 或 enforce", ErrInvalidPurgePolicy)
	}
	target, ok := database.NormalizePurgePolicyTarget(row.Target)
	if !ok {
		return fmt.Errorf("%w: target 仅支持 system", ErrInvalidPurgePolicy)
	}
	row.Mode = mode
	row.Target = target
	row.Marker = strings.TrimSpace(row.Marker)
	if row.Marker == "" {
		row.Marker = purgeprompt.DefaultMarker
	}
	row.Template = purgeprompt.NormalizeText(row.Template)
	row.Prefix = purgeprompt.NormalizeText(row.Prefix)
	if len(row.Template)+len(row.Prefix) > purgeprompt.MaxTemplateBytes {
		return fmt.Errorf("%w: 模板和前缀不能超过 %d 字节", ErrInvalidPurgePolicy, purgeprompt.MaxTemplateBytes)
	}
	entry := buildPurgePolicyEntry(row)
	if entry.RenderError != nil {
		return fmt.Errorf("%w: %v", ErrInvalidPurgePolicy, entry.RenderError)
	}

	// 落库和发布用同一把写锁，不能让慢请求把已发布的版本覆盖回去。
	s.purgePoliciesMu.Lock()
	defer s.purgePoliciesMu.Unlock()
	if row.APIKeyID != 0 {
		if _, err := s.db.GetAPIKeyByID(ctx, row.APIKeyID); err != nil {
			return err
		}
	}
	if err := s.db.UpsertPurgePolicy(ctx, row); err != nil {
		return err
	}
	entry.Version = row.Version
	s.publishPurgePolicy(row.APIKeyID, &entry)
	return nil
}

func (s *Store) DeletePurgePolicy(ctx context.Context, apiKeyID int64) error {
	s.purgePoliciesMu.Lock()
	defer s.purgePoliciesMu.Unlock()
	if err := s.db.DeletePurgePolicy(ctx, apiKeyID); err != nil {
		return err
	}
	s.publishPurgePolicy(apiKeyID, nil)
	return nil
}

func (s *Store) DeleteAPIKey(ctx context.Context, apiKeyID int64) error {
	s.purgePoliciesMu.Lock()
	defer s.purgePoliciesMu.Unlock()
	if err := s.db.DeleteAPIKey(ctx, apiKeyID); err != nil {
		return err
	}
	if apiKeyID > 0 {
		s.publishPurgePolicy(apiKeyID, nil)
	}
	return nil
}

func (s *Store) publishPurgePolicy(apiKeyID int64, entry *PublishedPurgePolicy) {
	current, _ := s.purgePolicies.Load().(map[int64]PublishedPurgePolicy)
	next := maps.Clone(current)
	if entry == nil {
		delete(next, apiKeyID)
	} else {
		if next == nil {
			next = make(map[int64]PublishedPurgePolicy)
		}
		next[apiKeyID] = *entry
	}
	s.purgePolicies.Store(next)
}

func (s *Store) PublishPurgePolicyForTest(apiKeyID int64, policy database.PurgePolicy) {
	policy.APIKeyID = apiKeyID
	entry := buildPurgePolicyEntry(&policy)
	s.purgePoliciesMu.Lock()
	defer s.purgePoliciesMu.Unlock()
	s.publishPurgePolicy(apiKeyID, &entry)
}
