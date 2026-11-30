package database

import (
	"context"
	"os"
	"testing"
)

// The policy table is created by the same startup path that creates the NewAPI
// binding table, so a fresh database must already accept a write. This guards
// the schema hook, not the handler: if ensurePurgePoliciesTable is dropped from
// database.New the first admin save would fail in production and nowhere else.
func TestPurgePolicyRoundTrip(t *testing.T) {
	db, err := New("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("New(sqlite) 返回错误: %v", err)
	}
	defer db.Close()
	testPurgePolicyRoundTrip(t, db)
}

func TestPurgePolicyRoundTripPostgres(t *testing.T) {
	dsn := os.Getenv("CODEX2API_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("requires an isolated PostgreSQL database")
	}
	db, err := New("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	testPurgePolicyRoundTrip(t, db)
}

func testPurgePolicyRoundTrip(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	keyID, err := db.InsertAPIKey(ctx, "purge policy test", "sk-purge-round-trip-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.DeleteAPIKey(ctx, keyID) }()

	policy := &PurgePolicy{
		APIKeyID: keyID,
		Enabled:  true,
		Mode:     PurgePolicyModeEnforce,
		Target:   PurgePolicyTargetSystem,
		Marker:   "[test-marker]",
		Prefix:   "",
		Template: "Answer in Simplified Chinese.",
	}
	if err := db.UpsertPurgePolicy(ctx, policy); err != nil {
		t.Fatalf("UpsertPurgePolicy: %v", err)
	}

	loaded, err := db.GetPurgePolicy(ctx, keyID)
	if err != nil {
		t.Fatalf("GetPurgePolicy: %v", err)
	}
	if loaded.Mode != PurgePolicyModeEnforce || loaded.Template != policy.Template {
		t.Fatalf("loaded = %+v", loaded)
	}
	if loaded.Version != 1 || policy.Version != 1 || policy.UpdatedAt.IsZero() {
		t.Fatalf("stored version %d, saved version %d, timestamp %v", loaded.Version, policy.Version, policy.UpdatedAt)
	}

	// A second write bumps the version so cache keys and audit lines can tell
	// two revisions apart.
	policy.Template = "请用中文回答。"
	if err := db.UpsertPurgePolicy(ctx, policy); err != nil {
		t.Fatalf("second UpsertPurgePolicy: %v", err)
	}
	loaded, err = db.GetPurgePolicy(ctx, keyID)
	if err != nil {
		t.Fatalf("second GetPurgePolicy: %v", err)
	}
	if loaded.Version != 2 {
		t.Fatalf("version = %d, want 2", loaded.Version)
	}

	summaries, err := db.ListPurgePolicies(ctx)
	if err != nil {
		t.Fatalf("ListPurgePolicies: %v", err)
	}
	if len(summaries) != 1 {
		t.Fatalf("summaries = %d, want 1", len(summaries))
	}
	if summaries[0].TemplateBytes != len(policy.Template) {
		t.Fatalf("template bytes = %d, want %d", summaries[0].TemplateBytes, len(policy.Template))
	}

	full, err := db.ListPurgePoliciesWithTemplates(ctx)
	if err != nil {
		t.Fatalf("ListPurgePoliciesWithTemplates: %v", err)
	}
	if len(full) != 1 || full[0].Template != policy.Template {
		t.Fatalf("full = %+v", full)
	}

	if err := db.DeleteAPIKey(ctx, keyID); err != nil {
		t.Fatalf("DeleteAPIKey: %v", err)
	}
	if _, err := db.GetPurgePolicy(ctx, keyID); !PurgePolicyMissing(err) {
		t.Fatalf("expected PurgePolicyMissing, got %v", err)
	}
}

func TestPurgePolicyRejectsUnknownMode(t *testing.T) {
	db, err := New("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("New(sqlite) 返回错误: %v", err)
	}
	defer db.Close()

	err = db.UpsertPurgePolicy(context.Background(), &PurgePolicy{
		APIKeyID: 1,
		Enabled:  true,
		Mode:     "sometimes",
		Template: "x",
	})
	if err == nil {
		t.Fatal("expected an error for an unknown mode")
	}
}
