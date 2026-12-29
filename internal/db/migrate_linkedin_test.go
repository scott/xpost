package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// 0014 adds network columns in place (foreign keys stay on) and backfills
// blog rows. Existing X drafts stay on network x.
func TestLinkedInMigrationKeepsRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "xpost.db")
	raw, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	raw.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL)`)
	for _, m := range ms {
		if m.Version >= 14 {
			break
		}
		if _, err := raw.Exec(m.SQL); err != nil {
			t.Fatal(m.Name, err)
		}
		if m.Version == 1 {
			oldSeed(t, raw)
		}
		raw.Exec(`INSERT INTO schema_migrations VALUES (?, ?, ?)`, m.Version, m.Name, time.Now().Unix())
	}
	if _, err := raw.Exec(`INSERT INTO accounts(handle, initials, color, position, kind) VALUES ('blog:1', 'BL', 'sm', 9, 'blog')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO drafts(id, account, kind, status, proposed_at, scheduled_at, source, created_at, updated_at) VALUES (5, 'sample_writer', 'x', 'approved', 100, 100, 'sample-agent', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO drafts(id, account, kind, status, proposed_at, scheduled_at, source, created_at, updated_at) VALUES (6, 'blog:1', 'blog', 'pending', 100, 100, 'sample-agent', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	d, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var net, kind string
	var gap int
	if err := d.QueryRow(`SELECT network, min_spacing_minutes FROM accounts WHERE handle = 'sample_writer'`).Scan(&net, &gap); err != nil || net != "x" || gap != 15 {
		t.Fatalf("x account: %q gap %d %v", net, gap, err)
	}
	if err := d.QueryRow(`SELECT network FROM accounts WHERE handle = 'blog:1'`).Scan(&net); err != nil || net != "blog" {
		t.Fatalf("blog account network: %q %v", net, err)
	}
	if err := d.QueryRow(`SELECT network, kind FROM drafts WHERE id = 5`).Scan(&net, &kind); err != nil || net != "x" || kind != "x" {
		t.Fatalf("x draft: %q %q %v", net, kind, err)
	}
	if err := d.QueryRow(`SELECT network FROM drafts WHERE id = 6`).Scan(&net); err != nil || net != "blog" {
		t.Fatalf("blog draft network: %q %v", net, err)
	}
	if _, err := d.Exec(`UPDATE accounts SET network = 'mastodon' WHERE handle = 'sample_writer'`); err == nil {
		t.Fatal("network accepted a value outside x, linkedin, blog")
	}
	if _, err := d.Exec(`UPDATE accounts SET min_spacing_minutes = -1 WHERE handle = 'sample_writer'`); err == nil {
		t.Fatal("negative spacing accepted")
	}
	var provider string
	if err := d.QueryRow(`SELECT provider FROM oauth_states LIMIT 1`).Scan(&provider); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS li_probe(x INT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`SELECT account FROM li_connections LIMIT 1`); err != nil {
		t.Fatal("li_connections", err)
	}
	if _, err := d.Exec(`SELECT draft_id FROM li_posts LIMIT 1`); err != nil {
		t.Fatal("li_posts", err)
	}
}
