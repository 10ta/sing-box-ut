package api

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/sagernet/sing/service/filemanager"
)

// The download_url the dashboard files were extracted from, next to .etag.
// Upstream keeps files from an old URL until update_interval has passed
// since their download (the .etag file's time), so a changed download_url
// showed the old dashboard for up to a day.
const dashboardURLFileNameUT = ".download-url"

// dashboardURLChangedUT reports whether the files at path did not come from
// url. Files written before this record existed count as changed: one
// download, once.
func dashboardURLChangedUT(ctx context.Context, path string, url string) bool {
	content, err := filemanager.ReadFile(ctx, filepath.Join(path, dashboardURLFileNameUT))
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(content)) != url
}

func writeDashboardURLUT(ctx context.Context, path string, url string) error {
	return filemanager.WriteFile(ctx, filepath.Join(path, dashboardURLFileNameUT), []byte(url), 0o644)
}
