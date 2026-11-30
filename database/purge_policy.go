package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	PurgePolicyModeOff     = "off"
	PurgePolicyModeShadow  = "shadow"
	PurgePolicyModeEnforce = "enforce"

	PurgePolicyTargetSystem = "system"
)

// PurgePolicy 按 API Key 存储；ID 为 0 时是未绑定 Key 的全局默认。
type PurgePolicy struct {
	APIKeyID  int64     `json:"api_key_id"`
	Enabled   bool      `json:"enabled"`
	Mode      string    `json:"mode"`
	Target    string    `json:"target"`
	Marker    string    `json:"marker"`
	Prefix    string    `json:"prefix"`
	Template  string    `json:"template"`
	Version   int64     `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
}

type PurgePolicySummary struct {
	APIKeyID      int64     `json:"api_key_id"`
	APIKeyName    string    `json:"api_key_name,omitempty"`
	Enabled       bool      `json:"enabled"`
	Mode          string    `json:"mode"`
	Target        string    `json:"target"`
	Marker        string    `json:"marker"`
	TemplateBytes int       `json:"template_bytes"`
	Version       int64     `json:"version"`
	UpdatedAt     time.Time `json:"updated_at"`
}

const sqlitePurgePolicyDDL = `CREATE TABLE IF NOT EXISTS purge_policies (
    api_key_id INTEGER PRIMARY KEY,
    enabled INTEGER NOT NULL DEFAULT 0,
    mode TEXT NOT NULL DEFAULT 'off',
    target TEXT NOT NULL DEFAULT 'system',
    marker TEXT NOT NULL DEFAULT '',
    prefix TEXT NOT NULL DEFAULT '',
    template TEXT NOT NULL DEFAULT '',
    version INTEGER NOT NULL DEFAULT 1,
    updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
)`

const postgresPurgePolicyDDL = `CREATE TABLE IF NOT EXISTS purge_policies (
    api_key_id BIGINT PRIMARY KEY,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    mode VARCHAR(16) NOT NULL DEFAULT 'off',
    target VARCHAR(16) NOT NULL DEFAULT 'system',
    marker TEXT NOT NULL DEFAULT '',
    prefix TEXT NOT NULL DEFAULT '',
    template TEXT NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 1,
    updated_at TIMESTAMPTZ DEFAULT NOW()
)`

func (db *DB) ensurePurgePoliciesTable(ctx context.Context) error {
	ddl := postgresPurgePolicyDDL
	if db.isSQLite() {
		ddl = sqlitePurgePolicyDDL
	}
	if _, err := db.conn.ExecContext(ctx, ddl); err != nil {
		return err
	}
	return nil
}

func NormalizePurgePolicyMode(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", PurgePolicyModeOff:
		return PurgePolicyModeOff, true
	case PurgePolicyModeShadow:
		return PurgePolicyModeShadow, true
	case PurgePolicyModeEnforce:
		return PurgePolicyModeEnforce, true
	default:
		return "", false
	}
}

func NormalizePurgePolicyTarget(value string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", PurgePolicyTargetSystem:
		return PurgePolicyTargetSystem, true
	default:
		return "", false
	}
}

func (db *DB) ListPurgePolicies(ctx context.Context) ([]*PurgePolicySummary, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT p.api_key_id, COALESCE(k.name,''), p.enabled, p.mode, p.target, p.marker,
        OCTET_LENGTH(p.template), p.version, p.updated_at
        FROM purge_policies p LEFT JOIN api_keys k ON k.id = p.api_key_id
        ORDER BY p.api_key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*PurgePolicySummary, 0)
	for rows.Next() {
		item := &PurgePolicySummary{}
		var updatedAt interface{}
		if err := rows.Scan(&item.APIKeyID, &item.APIKeyName, &item.Enabled, &item.Mode, &item.Target,
			&item.Marker, &item.TemplateBytes, &item.Version, &updatedAt); err != nil {
			return nil, err
		}
		if parsed, parseErr := parseDBTimeValue(updatedAt); parseErr == nil {
			item.UpdatedAt = parsed
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (db *DB) GetPurgePolicy(ctx context.Context, apiKeyID int64) (*PurgePolicy, error) {
	row := db.conn.QueryRowContext(ctx, `SELECT api_key_id, enabled, mode, target, marker, prefix, template, version, updated_at
        FROM purge_policies WHERE api_key_id=$1`, apiKeyID)
	policy := &PurgePolicy{}
	var updatedAt interface{}
	if err := row.Scan(&policy.APIKeyID, &policy.Enabled, &policy.Mode, &policy.Target, &policy.Marker,
		&policy.Prefix, &policy.Template, &policy.Version, &updatedAt); err != nil {
		return nil, err
	}
	if parsed, parseErr := parseDBTimeValue(updatedAt); parseErr == nil {
		policy.UpdatedAt = parsed
	}
	return policy, nil
}

func (db *DB) ListPurgePoliciesWithTemplates(ctx context.Context) ([]*PurgePolicy, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT api_key_id, enabled, mode, target, marker, prefix, template, version, updated_at
        FROM purge_policies ORDER BY api_key_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*PurgePolicy, 0)
	for rows.Next() {
		policy := &PurgePolicy{}
		var updatedAt interface{}
		if err := rows.Scan(&policy.APIKeyID, &policy.Enabled, &policy.Mode, &policy.Target, &policy.Marker,
			&policy.Prefix, &policy.Template, &policy.Version, &updatedAt); err != nil {
			return nil, err
		}
		if parsed, parseErr := parseDBTimeValue(updatedAt); parseErr == nil {
			policy.UpdatedAt = parsed
		}
		out = append(out, policy)
	}
	return out, rows.Err()
}

// UpsertPurgePolicy 直接返回本次写入的版本，供运行时发布，无需提交后重新查询。
func (db *DB) UpsertPurgePolicy(ctx context.Context, policy *PurgePolicy) error {
	if policy == nil {
		return errors.New("policy is nil")
	}
	mode, ok := NormalizePurgePolicyMode(policy.Mode)
	if !ok {
		return fmt.Errorf("mode must be off, shadow or enforce")
	}
	target, ok := NormalizePurgePolicyTarget(policy.Target)
	if !ok {
		return fmt.Errorf("target must be system")
	}
	policy.Mode = mode
	policy.Target = target
	return db.withSQLiteWriteLock(ctx, func() error {
		var version int64
		var updatedAt any
		err := db.conn.QueryRowContext(ctx, `INSERT INTO purge_policies
            (api_key_id, enabled, mode, target, marker, prefix, template, version, updated_at)
            VALUES ($1,$2,$3,$4,$5,$6,$7,1,CURRENT_TIMESTAMP)
            ON CONFLICT (api_key_id) DO UPDATE SET
                enabled=EXCLUDED.enabled, mode=EXCLUDED.mode, target=EXCLUDED.target,
                marker=EXCLUDED.marker, prefix=EXCLUDED.prefix, template=EXCLUDED.template,
                version=purge_policies.version+1, updated_at=CURRENT_TIMESTAMP
            RETURNING version, updated_at`,
			policy.APIKeyID, policy.Enabled, policy.Mode, policy.Target, policy.Marker,
			policy.Prefix, policy.Template).Scan(&version, &updatedAt)
		if err != nil {
			return err
		}
		policy.Version = version
		policy.UpdatedAt, _ = parseDBTimeValue(updatedAt)
		return nil
	})
}

func (db *DB) DeletePurgePolicy(ctx context.Context, apiKeyID int64) error {
	return db.withSQLiteWriteLock(ctx, func() error {
		_, err := db.conn.ExecContext(ctx, `DELETE FROM purge_policies WHERE api_key_id=$1`, apiKeyID)
		return err
	})
}

func PurgePolicyMissing(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}
