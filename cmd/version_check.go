package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/astropods/astro-cli/internal/auth"
	"github.com/astropods/astro-cli/internal/buildinfo"
	"github.com/fatih/color"
)

const versionCheckInterval = 24 * time.Hour
const versionCheckTimeout = 2 * time.Second

// overrides for testing
var (
	versionCacheDir         string // if non-empty, used instead of auth.ConfigDir
	versionCheckDownloadURL string // if non-empty, used instead of downloadBaseURL
)

type versionCache struct {
	LastChecked   time.Time `json:"last_checked"`
	LatestVersion string    `json:"latest_version"`
}

func versionCacheFilePath() (string, error) {
	dir := versionCacheDir
	if dir == "" {
		var err error
		dir, err = auth.ConfigDir(buildinfo.BinaryName)
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(dir, "version-check.json"), nil
}

func loadVersionCache() *versionCache {
	path, err := versionCacheFilePath()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(path) //nolint:gosec
	if err != nil {
		return nil
	}
	var cache versionCache
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil
	}
	return &cache
}

func saveVersionCache(cache *versionCache) {
	path, err := versionCacheFilePath()
	if err != nil {
		return
	}
	data, err := json.Marshal(cache)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0o600)
}

func fetchLatestVersion() (string, error) {
	base := versionCheckDownloadURL
	if base == "" {
		base = buildinfo.DownloadBaseURL
	}
	if base == "" {
		return "", fmt.Errorf("download URL not configured")
	}
	url := strings.TrimRight(base, "/") + "/VERSION"

	client := &http.Client{Timeout: versionCheckTimeout}
	resp, err := client.Get(url) //nolint:gosec
	if err != nil {
		return "", err
	}
	defer resp.Body.Close() //nolint:errcheck

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("server returned %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// isNewerVersion reports whether latest is a strictly higher semver than
// current. Falls back to string inequality when either version cannot be
// parsed.
func isNewerVersion(latest, current string) bool {
	lv, err := semver.NewVersion(latest)
	if err != nil {
		return latest != current
	}
	cv, err := semver.NewVersion(current)
	if err != nil {
		return latest != current
	}
	return lv.GreaterThan(cv)
}

// versionDim prints the verbose version-check lines.
var versionDim = color.New(color.Faint)

// latestVersion returns the newest released CLI version, read from a cache that
// is refreshed at most once per versionCheckInterval. With fetch false it never
// makes a request and uses the cache at any age. It returns "" when no version
// is known.
func latestVersion(verbose, fetch bool) string {
	dim := versionDim
	cache := loadVersionCache()
	if !fetch {
		if cache == nil {
			return ""
		}
		return cache.LatestVersion
	}
	if cache != nil && time.Since(cache.LastChecked) <= versionCheckInterval {
		if verbose {
			dim.Fprintf(os.Stderr, "  version check: using cache (checked %s ago)\n", time.Since(cache.LastChecked).Truncate(time.Second)) //nolint:errcheck,gosec
		}
		return cache.LatestVersion
	}
	if verbose {
		dim.Fprintln(os.Stderr, "  version check: fetching latest version...") //nolint:errcheck,gosec
	}
	latest, err := fetchLatestVersion()
	if err != nil || latest == "" {
		if verbose {
			dim.Fprintf(os.Stderr, "  version check: fetch failed: %v\n", err) //nolint:errcheck,gosec
		}
		if cache == nil {
			return ""
		}
		return cache.LatestVersion
	}
	saveVersionCache(&versionCache{LastChecked: time.Now(), LatestVersion: latest})
	if verbose {
		dim.Fprintf(os.Stderr, "  version check: latest=%s (cached)\n", latest) //nolint:errcheck,gosec
	}
	return latest
}

// newerRelease returns the newest released version when it is newer than this
// CLI, else "". Dev builds have no release, so it is always "" for them. fetch
// is passed to latestVersion.
func newerRelease(verbose, fetch bool) string {
	if buildinfo.BuildType == buildinfo.BuildTypeDev {
		return ""
	}
	latest := latestVersion(verbose, fetch)
	if latest == "" || !isNewerVersion(latest, buildinfo.Version) {
		if verbose {
			versionDim.Fprintf(os.Stderr, "  version check: up to date (%s)\n", buildinfo.Version) //nolint:errcheck,gosec
		}
		return ""
	}
	return latest
}

// notifyIfUpdateAvailable prints an update notice when a newer CLI version is
// available. It is a no-op for dev builds and when the CLI must not prompt.
func notifyIfUpdateAvailable() {
	if nonInteractive() {
		return
	}
	verbose, _ := rootCmd.PersistentFlags().GetBool("verbose")
	latest := newerRelease(verbose, true)
	if latest == "" {
		return
	}

	fmt.Fprintln(os.Stderr)
	_, _ = color.New(color.FgYellow).Fprintf(os.Stderr, "  Update available: %s → %s\n", buildinfo.Version, latest)
	_, _ = color.New(color.Faint).Fprintf(os.Stderr, "  Run `%s upgrade` to update.\n\n", buildinfo.BinaryName)
}
