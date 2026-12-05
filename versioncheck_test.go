package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func setupVersionCheck(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	oldURL := versionCheckAPIURL
	oldSelfURL := selfVersionCheckAPIURL
	oldClient := versionCheckHTTP
	oldCacheDir := versionCheckCacheDir
	oldNow := versionCheckNow

	server := httptest.NewServer(handler)
	t.Cleanup(func() {
		server.Close()
		versionCheckAPIURL = oldURL
		selfVersionCheckAPIURL = oldSelfURL
		versionCheckHTTP = oldClient
		versionCheckCacheDir = oldCacheDir
		versionCheckNow = oldNow
	})

	versionCheckAPIURL = server.URL + "/apple"
	selfVersionCheckAPIURL = server.URL + "/self"
	versionCheckHTTP = server.Client()
	versionCheckCacheDir = func() (string, error) { return dir, nil }
	versionCheckNow = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	t.Setenv("CONTAINER_COMPOSE_DISABLE_VERSION_CHECK", "")
	return server
}

func versionRunner(local string) *fakeRunner {
	return &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		if len(args) == 1 && args[0] == "--version" {
			return []byte("container CLI version " + local + " (build: release, commit: abc)"), nil
		}
		return nil, errors.New("unexpected output call")
	}}
}

func TestParseVersionOutput(t *testing.T) {
	cases := map[string]string{
		"container CLI version 1.7.1 (build: release, commit: a15b460)": "1.7.1",
		"1.2.3":                    "1.2.3",
		"v1.2.3":                   "1.2.3",
		"container version v1.2.3": "1.2.3",
	}
	for input, want := range cases {
		if got := parseVersionOutput(input); got != want {
			t.Errorf("parseVersionOutput(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestNormalizeVersion(t *testing.T) {
	cases := map[string]string{
		"v1.7.1":  "1.7.1",
		" 1.7.1 ": "1.7.1",
		"1.7.1":   "1.7.1",
	}
	for input, want := range cases {
		if got := normalizeVersion(input); got != want {
			t.Errorf("normalizeVersion(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestContainerVersionNoticeDiffers(t *testing.T) {
	setupVersionCheck(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("expected a User-Agent header")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"tag_name":"1.7.2","html_url":"https://example.test/1.7.2"}`)
	}))

	notice := versionNotices(versionRunner("1.7.1"))
	for _, want := range []string{"1.7.1", "1.7.2", "https://example.test/1.7.2"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice %q missing %q", notice, want)
		}
	}
}

func TestContainerVersionNoticeMatches(t *testing.T) {
	setupVersionCheck(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"tag_name":"1.7.1","html_url":"https://example.test/1.7.1"}`)
	}))
	if notice := versionNotices(versionRunner("1.7.1")); notice != "" {
		t.Fatalf("expected no notice for matching versions, got %q", notice)
	}
}

func TestContainerVersionNoticeUsesCache(t *testing.T) {
	hits := 0
	setupVersionCheck(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		io.WriteString(w, `{"tag_name":"1.7.2","html_url":"https://example.test/1.7.2"}`)
	}))
	r := versionRunner("1.7.1")
	if notice := versionNotices(r); notice == "" {
		t.Fatal("expected a notice")
	}
	if notice := versionNotices(r); notice == "" {
		t.Fatal("expected a notice from cache")
	}
	if hits != 1 {
		t.Fatalf("expected 1 API call, got %d", hits)
	}
}

func TestContainerVersionNoticeDisabled(t *testing.T) {
	setupVersionCheck(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("API should not be called when the check is disabled")
	}))
	t.Setenv("CONTAINER_COMPOSE_DISABLE_VERSION_CHECK", "1")
	if notice := versionNotices(versionRunner("1.0.0")); notice != "" {
		t.Fatalf("expected no notice, got %q", notice)
	}
}

func TestContainerVersionNoticeAPIError(t *testing.T) {
	setupVersionCheck(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rate limited", http.StatusForbidden)
	}))
	if notice := versionNotices(versionRunner("1.0.0")); notice != "" {
		t.Fatalf("expected no notice on API error, got %q", notice)
	}
}

func TestSelfVersionNotice(t *testing.T) {
	oldVersion := Version
	Version = "0.10.0"
	t.Cleanup(func() { Version = oldVersion })

	setupVersionCheck(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"tag_name":"0.11.0","html_url":"https://example.test/self"}`)
	}))

	// The local container CLI matches the (same) tag, so only the self notice
	// should be produced.
	notice := versionNotices(versionRunner("0.11.0"))
	for _, want := range []string{"container-compose 0.10.0", "0.11.0", "https://example.test/self"} {
		if !strings.Contains(notice, want) {
			t.Errorf("notice %q missing %q", notice, want)
		}
	}
	if strings.Contains(notice, "apple/container") {
		t.Errorf("unexpected container CLI notice: %q", notice)
	}
}

func TestSelfVersionCheckSkippedForDev(t *testing.T) {
	oldVersion := Version
	Version = "dev"
	t.Cleanup(func() { Version = oldVersion })

	setupVersionCheck(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/self") {
			t.Error("self API should not be called for dev builds")
			return
		}
		io.WriteString(w, `{"tag_name":"1.7.1","html_url":"https://example.test/apple"}`)
	}))

	if notice := versionNotices(versionRunner("1.7.1")); notice != "" {
		t.Fatalf("expected no notice, got %q", notice)
	}
}
