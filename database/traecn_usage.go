package database

import (
	"context"
	"database/sql"
	"sort"
	"strings"
)

// 金额沿用请求结算时的账号成本；积分样本只累计同一次请求的美元和扣分。
// 两组数据分开保存，未采到积分的历史请求也能计入账号总用量。
func (db *DB) migrateTraeCNUsage(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS traecn_model_usage (
		account_id BIGINT NOT NULL, model TEXT NOT NULL,
		requests BIGINT NOT NULL DEFAULT 0, account_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
		samples BIGINT NOT NULL DEFAULT 0, sample_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
		sample_credits DOUBLE PRECISION NOT NULL DEFAULT 0, PRIMARY KEY (account_id, model))`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO traecn_model_usage (account_id, model, requests, account_usd)
		SELECT account_id, LOWER(COALESCE(NULLIF(TRIM(effective_model), ''), NULLIF(TRIM(model), ''), 'unknown')),
			COUNT(*), COALESCE(SUM(account_billed), 0) FROM usage_logs
		WHERE channel = 'traecn' AND account_id > 0 AND status_code <> 499 AND TRIM(COALESCE(internal_reason,'')) = ''
		GROUP BY 1, 2`)
	return err
}

type TraeCNAccountUsage struct {
	Requests   int64   `json:"requests"`
	AccountUSD float64 `json:"account_usd"`
}

type TraeCNModelUsage struct {
	TraeCNAccountUsage
	Model         string   `json:"model"`
	Samples       int64    `json:"samples"`
	SampleUSD     float64  `json:"sample_usd"`
	SampleCredits float64  `json:"sample_credits"`
	USDPer100     *float64 `json:"usd_per_100_credits"`
}

func countsForTraeCNUsage(channel string, id int64, status int, internal string) bool {
	return channel == UpstreamChannelTraeCN && id > 0 && status != 499 && strings.TrimSpace(internal) == ""
}

func applyTraeCNUsage(ctx context.Context, tx *sql.Tx, batch []usageLogEntry) error {
	type key struct {
		id    int64
		model string
	}
	totals := make(map[key]TraeCNAccountUsage)
	var keys []key
	for _, e := range batch {
		if !countsForTraeCNUsage(e.Channel, e.AccountID, e.StatusCode, e.InternalReason) {
			continue
		}
		model := strings.TrimSpace(e.EffectiveModel)
		if model == "" {
			model = strings.TrimSpace(e.Model)
		}
		if model == "" {
			model = "unknown"
		}
		k := key{e.AccountID, strings.ToLower(model)}
		v, ok := totals[k]
		if !ok {
			keys = append(keys, k)
		}
		v.Requests++
		v.AccountUSD += e.AccountBilled
		totals[k] = v
	}
	// 并发刷盘时按相同顺序锁行。
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].id == keys[j].id {
			return keys[i].model < keys[j].model
		}
		return keys[i].id < keys[j].id
	})
	for _, k := range keys {
		v := totals[k]
		_, err := tx.ExecContext(ctx, `INSERT INTO traecn_model_usage (account_id, model, requests, account_usd)
			VALUES ($1,$2,$3,$4) ON CONFLICT(account_id,model) DO UPDATE SET
			requests = traecn_model_usage.requests + excluded.requests, account_usd = traecn_model_usage.account_usd + excluded.account_usd`,
			k.id, k.model, v.Requests, v.AccountUSD)
		if err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) RecordTraeCNCreditSample(ctx context.Context, id int64, model string, usd, credits float64) error {
	return db.withSQLiteWriteLock(ctx, func() error {
		_, err := db.conn.ExecContext(ctx, `INSERT INTO traecn_model_usage (account_id, model, samples, sample_usd, sample_credits)
		VALUES ($1,$2,1,$3,$4) ON CONFLICT(account_id,model) DO UPDATE SET samples = traecn_model_usage.samples + 1,
		sample_usd = traecn_model_usage.sample_usd + excluded.sample_usd, sample_credits = traecn_model_usage.sample_credits + excluded.sample_credits`,
			id, strings.ToLower(strings.TrimSpace(model)), usd, credits)
		return err
	})
}

func (db *DB) TraeCNUsageByAccount(ctx context.Context, ids []int64) (map[int64]TraeCNAccountUsage, error) {
	result := make(map[int64]TraeCNAccountUsage, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	var args []any
	filter := db.appendAccountIDFilter(&args, ids)
	rows, err := db.conn.QueryContext(ctx, `SELECT account_id, SUM(requests), SUM(account_usd) FROM traecn_model_usage
		WHERE `+filter+` GROUP BY account_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for _, id := range ids {
		result[id] = TraeCNAccountUsage{}
	}
	for rows.Next() {
		var id int64
		var v TraeCNAccountUsage
		if err := rows.Scan(&id, &v.Requests, &v.AccountUSD); err != nil {
			return nil, err
		}
		result[id] = v
	}
	return result, rows.Err()
}

func (db *DB) TraeCNUsageByModel(ctx context.Context) ([]TraeCNModelUsage, error) {
	rows, err := db.conn.QueryContext(ctx, `SELECT model, SUM(requests), SUM(account_usd), SUM(samples), SUM(sample_usd), SUM(sample_credits)
		FROM traecn_model_usage GROUP BY model ORDER BY SUM(account_usd) DESC, model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	models := []TraeCNModelUsage{}
	for rows.Next() {
		var m TraeCNModelUsage
		if err := rows.Scan(&m.Model, &m.Requests, &m.AccountUSD, &m.Samples, &m.SampleUSD, &m.SampleCredits); err != nil {
			return nil, err
		}
		if m.SampleCredits > 0 {
			rate := 100 * m.SampleUSD / m.SampleCredits
			m.USDPer100 = &rate
		}
		models = append(models, m)
	}
	return models, rows.Err()
}
