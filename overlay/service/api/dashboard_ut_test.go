package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDashboardURLChangedUT(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	const url = "https://github.com/10ta/sing-box-ut/archive/refs/heads/dashboard-pages.zip"
	if !dashboardURLChangedUT(ctx, dir, url) {
		t.Fatal("files without a recorded URL must count as changed")
	}
	if err := writeDashboardURLUT(ctx, dir, url); err != nil {
		t.Fatal(err)
	}
	if dashboardURLChangedUT(ctx, dir, url) {
		t.Fatal("same URL reported as changed")
	}
	if !dashboardURLChangedUT(ctx, dir, defaultDashboardURL) {
		t.Fatal("another URL not reported as changed")
	}
	if err := os.WriteFile(filepath.Join(dir, dashboardURLFileNameUT), []byte(url+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if dashboardURLChangedUT(ctx, dir, url) {
		t.Fatal("trailing newline must not count as a change")
	}
}

func TestDashboardLoadStateURLChangeUT(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	const oldURL = "https://example.com/old.zip"
	const newURL = "https://example.com/new.zip"
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, dashboardEtagFileName), []byte(`"etag-old"`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeDashboardURLUT(ctx, dir, oldURL); err != nil {
		t.Fatal(err)
	}

	same := &dashboard{ctx: ctx, path: dir, url: oldURL}
	if status := same.loadState(); status != dashboardManaged || same.lastEtag != `"etag-old"` || same.lastUpdated.IsZero() {
		t.Fatalf("same URL: status %v, etag %q, updated %v", status, same.lastEtag, same.lastUpdated)
	}

	changed := &dashboard{ctx: ctx, path: dir, url: newURL}
	if status := changed.loadState(); status != dashboardManaged || changed.lastEtag != "" || !changed.lastUpdated.IsZero() {
		t.Fatalf("changed URL: status %v, etag %q, updated %v (want an immediate update without If-None-Match)", status, changed.lastEtag, changed.lastUpdated)
	}
}
