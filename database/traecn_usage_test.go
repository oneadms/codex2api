package database

import (
	"math"
	"path/filepath"
	"testing"
)

func TestTraeCNUsageBackfillAndLifetimeBilling(t *testing.T) {
	ctx := t.Context()
	db, err := New("sqlite", filepath.Join(t.TempDir(), "usage.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// 模拟升级前的库：包括别名、空 effective_model 和不属于用户流量的行。
	_, err = db.conn.Exec(`DELETE FROM data_migrations WHERE version='20261128_traecn_model_usage_v1'; DROP TABLE traecn_model_usage;
		INSERT INTO usage_logs (account_id,channel,model,effective_model,status_code,account_billed,user_billed,internal_reason) VALUES
		(1,'traecn','alias','GLM',200,2,8,''),(2,'traecn','glm','',200,4,10,''),(2,'traecn','Kimi','',200,1,7,''),
		(1,'codex','glm','',200,9,9,''),(1,'traecn','glm','',499,9,9,''),(1,'traecn','glm','',200,9,9,'probe')`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.runDataMigrations(ctx); err != nil {
			t.Fatal(err)
		}
	}
	accounts, err := db.TraeCNUsageByAccount(ctx, []int64{1, 2, 3})
	if err != nil || len(accounts) != 3 || accounts[1].AccountUSD != 2 || accounts[2].AccountUSD != 5 || accounts[3].Requests != 0 {
		t.Fatalf("accounts=%+v err=%v", accounts, err)
	}
	for _, v := range []struct {
		id          int64
		usd, points float64
	}{{1, 1, 2}, {2, 0.5, 8}} {
		if err := db.RecordTraeCNCreditSample(ctx, v.id, "GLM", v.usd, v.points); err != nil {
			t.Fatal(err)
		}
	}
	models, err := db.TraeCNUsageByModel(ctx)
	if err != nil || len(models) != 2 {
		t.Fatalf("models=%+v err=%v", models, err)
	}
	g := models[0]
	if g.Model != "glm" || g.Requests != 2 || g.AccountUSD != 6 || g.Samples != 2 || g.USDPer100 == nil || *g.USDPer100 != 15 || models[1].USDPer100 != nil {
		t.Fatalf("models=%+v", models)
	}
	// 清理审计日志、关闭明细后仍按请求当时的定价累计一次。
	if err := db.ClearUsageLogs(ctx); err != nil {
		t.Fatal(err)
	}
	db.SetUsageLogConfig(UsageLogModeOff, 100, 60)
	input := &UsageLogInput{AccountID: 1, Channel: UpstreamChannelTraeCN, Model: "alias", EffectiveModel: "GLM", StatusCode: 200, InputTokens: 1000000, OutputTokens: 200}
	want := 2 + UsageLogBilledCost(input)
	if err := db.InsertUsageLog(ctx, input); err != nil {
		t.Fatal(err)
	}
	db.FlushUsageLogs()
	accounts, err = db.TraeCNUsageByAccount(ctx, []int64{1})
	if err != nil || len(accounts) != 1 || accounts[1].Requests != 2 || math.Abs(accounts[1].AccountUSD-want) > 1e-9 {
		t.Fatalf("after flush=%+v want %v err=%v", accounts, want, err)
	}
}
