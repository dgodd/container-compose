package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	appleContainerReleasesPage = "https://github.com/apple/container/releases"
	selfReleasesPage           = "https://github.com/dgodd/container-compose/releases"
	versionCheckTTL            = 24 * time.Hour
)

// Seams for tests.
var (
	versionCheckAPIURL     = "https://api.github.com/repos/apple/container/releases/latest"
	selfVersionCheckAPIURL = "https://api.github.com/repos/dgodd/container-compose/releases/latest"
	versionCheckHTTP       = &http.Client{Timeout: 2 * time.Second}
	versionCheckNow        = time.Now
	versionCheckCacheDir   = os.UserCacheDir
)

// versionCheck runs after a command. It is a variable so tests can disable it.
var versionCheck = func(r Runner) string { return versionNotices(r) }

type releaseInfo struct {
	TagName   string    `json:"tag_name"`
	HTMLURL   string    `json:"html_url"`
	CheckedAt time.Time `json:"checked_at"`
}

// versionNotices compares the local container CLI and this tool's own version
// with their latest GitHub releases. It returns "" when they match or when the
// checks cannot be performed.
func versionNotices(r Runner) string {
	if versionCheckDisabled() {
		return ""
	}

	var notices []string

	// Local container CLI vs the latest apple/container release.
	if local, err := localContainerVersion(r); err == nil && local != "" {
		if latest, err := latestRelease(versionCheckAPIURL, "apple-container"); err == nil && latest.TagName != "" {
			if normalizeVersion(local) != normalizeVersion(latest.TagName) {
				notices = append(notices, fmt.Sprintf(
					"container CLI %s differs from the latest apple/container release %s: %s",
					local, normalizeVersion(latest.TagName), releaseLink(latest, appleContainerReleasesPage)))
			}
		}
	}

	// This tool vs the latest container-compose release. Dev builds have no
	// meaningful version to compare.
	if self := normalizeVersion(Version); self != "" && self != "dev" {
		if latest, err := latestRelease(selfVersionCheckAPIURL, "container-compose"); err == nil && latest.TagName != "" {
			if self != normalizeVersion(latest.TagName) {
				notices = append(notices, fmt.Sprintf(
					"container-compose %s differs from the latest container-compose release %s: %s",
					self, normalizeVersion(latest.TagName), releaseLink(latest, selfReleasesPage)))
			}
		}
	}

	return strings.Join(notices, "\n")
}

func releaseLink(info releaseInfo, fallback string) string {
	if info.HTMLURL != "" {
		return info.HTMLURL
	}
	return fallback
}

func versionCheckDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CONTAINER_COMPOSE_DISABLE_VERSION_CHECK"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// localContainerVersion parses `container --version`, e.g.
// "container CLI version 1.7.1 (build: release, commit: ...)".
func localContainerVersion(r Runner) (string, error) {
	out, err := r.Output("--version")
	if err != nil {
		return "", err
	}
	return parseVersionOutput(string(out)), nil
}

func parseVersionOutput(output string) string {
	for _, field := range strings.Fields(output) {
		candidate := strings.Trim(field, "vV,()")
		if looksLikeVersion(candidate) {
			return candidate
		}
	}
	return strings.TrimSpace(output)
}

func looksLikeVersion(s string) bool {
	if s == "" {
		return false
	}
	digits := 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r == '.':
			// allowed
		default:
			return false
		}
	}
	return digits > 0
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "v")
	v = strings.TrimPrefix(v, "V")
	return v
}

func latestRelease(apiURL, cacheKey string) (releaseInfo, error) {
	if cached, ok := readVersionCache(cacheKey); ok {
		return cached, nil
	}

	req, err := http.NewRequest(http.MethodGet, apiURL, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "container-compose")

	resp, err := versionCheckHTTP.Do(req)
	if err != nil {
		return releaseInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return releaseInfo{}, fmt.Errorf("github releases API returned %s", resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return releaseInfo{}, err
	}
	var info releaseInfo
	if err := json.Unmarshal(body, &info); err != nil {
		return releaseInfo{}, err
	}
	info.CheckedAt = versionCheckNow()
	writeVersionCache(cacheKey, info)
	return info, nil
}

func versionCachePath(key string) (string, error) {
	dir, err := versionCheckCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "container-compose", "version-"+key+".json"), nil
}

func readVersionCache(key string) (releaseInfo, bool) {
	path, err := versionCachePath(key)
	if err != nil {
		return releaseInfo{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return releaseInfo{}, false
	}
	var info releaseInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return releaseInfo{}, false
	}
	if info.TagName == "" || versionCheckNow().Sub(info.CheckedAt) > versionCheckTTL {
		return releaseInfo{}, false
	}
	return info, true
}

func writeVersionCache(key string, info releaseInfo) {
	path, err := versionCachePath(key)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, err := json.Marshal(info)
	if err != nil {
		return
	}
	_ = os.WriteFile(path, data, 0o644)
}
