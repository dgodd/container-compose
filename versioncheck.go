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
	containerReleasesPage = "https://github.com/apple/container/releases"
	versionCheckTTL       = 24 * time.Hour
)

// Seams for tests.
var (
	versionCheckAPIURL   = "https://api.github.com/repos/apple/container/releases/latest"
	versionCheckHTTP     = &http.Client{Timeout: 2 * time.Second}
	versionCheckNow      = time.Now
	versionCheckCacheDir = os.UserCacheDir
)

// versionCheck runs after a command. It is a variable so tests can disable it.
var versionCheck = func(r Runner) string { return containerVersionNotice(r) }

type releaseInfo struct {
	TagName   string    `json:"tag_name"`
	HTMLURL   string    `json:"html_url"`
	CheckedAt time.Time `json:"checked_at"`
}

// containerVersionNotice compares the local container CLI version with the
// latest apple/container GitHub release. It returns "" when they match or the
// check cannot be performed.
func containerVersionNotice(r Runner) string {
	if versionCheckDisabled() {
		return ""
	}
	local, err := localContainerVersion(r)
	if err != nil || local == "" {
		return ""
	}
	latest, err := latestContainerRelease()
	if err != nil || latest.TagName == "" {
		return ""
	}
	if normalizeVersion(local) == normalizeVersion(latest.TagName) {
		return ""
	}
	link := latest.HTMLURL
	if link == "" {
		link = containerReleasesPage
	}
	return fmt.Sprintf("container CLI %s differs from the latest apple/container release %s: %s",
		local, normalizeVersion(latest.TagName), link)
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

func latestContainerRelease() (releaseInfo, error) {
	if cached, ok := readVersionCache(); ok {
		return cached, nil
	}

	req, err := http.NewRequest(http.MethodGet, versionCheckAPIURL, nil)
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
	writeVersionCache(info)
	return info, nil
}

func versionCachePath() (string, error) {
	dir, err := versionCheckCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "container-compose", "version-check.json"), nil
}

func readVersionCache() (releaseInfo, bool) {
	path, err := versionCachePath()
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

func writeVersionCache(info releaseInfo) {
	path, err := versionCachePath()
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
