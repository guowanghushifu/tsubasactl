package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAndCompareSemver(t *testing.T) {
	cases := []struct {
		a, b   string
		want   int
		wantOK bool
	}{
		{"1.2.6", "1.2.6", 0, true},
		{"v1.2.6", "1.2.7", -1, true},
		{"1.2.10", "1.2.9", 1, true},
		{"1.3.0", "1.2.99", 1, true},
		{"v1.2", "1.2.0", 0, true},
		{"1.2.6-rc1+build", "1.2.6", 0, true},
		{"dev", "1.2.6", 0, false},
		{"", "1.2.6", 0, false},
		{"1", "1.2.6", 0, false},
		{"1.2.3.4", "1.2.6", 0, false},
		{"1.-2.3", "1.2.6", 0, false},
		{"1..2", "1.2.6", 0, false},
	}
	for _, tc := range cases {
		got, ok := compareSemver(tc.a, tc.b)
		if ok != tc.wantOK || (ok && got != tc.want) {
			t.Errorf("compareSemver(%q, %q) = (%d, %v), want (%d, %v)", tc.a, tc.b, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestTSBAssetNameFor(t *testing.T) {
	valid := []struct {
		goos, goarch, want string
	}{
		{"darwin", "arm64", "tsb-darwin-arm64"},
		{"darwin", "amd64", "tsb-darwin-amd64"},
		{"linux", "amd64", "tsb-linux-amd64"},
		{"linux", "arm64", "tsb-linux-arm64"},
		{"windows", "amd64", "tsb-windows-amd64.exe"},
	}
	for _, tc := range valid {
		got, err := tsbAssetNameFor(tc.goos, tc.goarch)
		if err != nil || got != tc.want {
			t.Errorf("tsbAssetNameFor(%q, %q) = (%q, %v), want (%q, nil)", tc.goos, tc.goarch, got, err, tc.want)
		}
	}
	for _, bad := range [][2]string{{"windows", "arm64"}, {"linux", "386"}, {"freebsd", "amd64"}} {
		if _, err := tsbAssetNameFor(bad[0], bad[1]); err == nil {
			t.Errorf("tsbAssetNameFor(%q, %q) expected error", bad[0], bad[1])
		}
	}
}

func TestParseSHA256Sums(t *testing.T) {
	h1 := strings.Repeat("a", 64)
	h2 := strings.Repeat("B", 64)
	body := fmt.Sprintf("# comment\n%s  tsb-darwin-arm64\n%s *./tsb-windows-amd64.exe\n", h1, h2)

	got1, err := parseSHA256Sums(body, "tsb-darwin-arm64")
	if err != nil || got1 != h1 {
		t.Fatalf("parseSHA256Sums darwin = (%q, %v)", got1, err)
	}
	got2, err := parseSHA256Sums(body, "tsb-windows-amd64.exe")
	if err != nil || got2 != strings.ToLower(h2) {
		t.Fatalf("parseSHA256Sums windows = (%q, %v)", got2, err)
	}
	if _, err := parseSHA256Sums(body, "tsb-linux-amd64"); err == nil {
		t.Fatalf("expected error for missing file")
	}
	if _, err := parseSHA256Sums("short  tsb-linux-amd64\n", "tsb-linux-amd64"); err == nil {
		t.Fatalf("expected error for invalid hash length")
	}
}

func TestParseUpdateArgs(t *testing.T) {
	cases := []struct {
		args       []string
		wantTarget string
		wantForce  bool
	}{
		{nil, "all", false},
		{[]string{}, "all", false},
		{[]string{"--force"}, "all", true},
		{[]string{"-f", "self"}, "self", true},
		{[]string{"tsb"}, "self", false},
		{[]string{"client"}, "self", false},
		{[]string{"core", "-f"}, "core", true},
		{[]string{"yamabiko"}, "core", false},
		{[]string{"all"}, "all", false},
	}
	for _, tc := range cases {
		target, force, err := parseUpdateArgs(tc.args)
		if err != nil || target != tc.wantTarget || force != tc.wantForce {
			t.Errorf("parseUpdateArgs(%v) = (%q, %v, %v), want (%q, %v, nil)",
				tc.args, target, force, err, tc.wantTarget, tc.wantForce)
		}
	}

	for _, bad := range [][]string{{"unknown"}, {"self", "core"}, {"all", "self"}} {
		if _, _, err := parseUpdateArgs(bad); err == nil {
			t.Errorf("parseUpdateArgs(%v) expected error", bad)
		}
	}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestPerformSelfUpdateSuccessAndSymlink(t *testing.T) {
	dir := t.TempDir()
	realBin := filepath.Join(dir, "real-tsb")
	if err := os.WriteFile(realBin, []byte("old-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "tsb-link")
	if err := os.Symlink(realBin, linkPath); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(linkPath)
	if err != nil {
		t.Fatal(err)
	}

	newPayload := []byte("#!/bin/sh\necho new-tsb\n")
	assetName := "tsb-test-bin"
	sums := fmt.Sprintf("%s  %s\n", sha256Hex(newPayload), assetName)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sha256sums.txt":
			_, _ = w.Write([]byte(sums))
		case "/" + assetName:
			_, _ = w.Write(newPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var smokeVer string
	updated, newVer, err := performSelfUpdate(selfUpdateOptions{
		TargetPath:    resolved,
		CurrentVer:    "1.2.6",
		AssetName:     assetName,
		ReleaseBaseFn: func(string) string { return srv.URL },
		LatestVerFn:   func() string { return "1.2.7" },
		SmokeTestFn: func(binPath, wantVer string) error {
			smokeVer = wantVer
			b, err := os.ReadFile(binPath)
			if err != nil || string(b) != string(newPayload) {
				return fmt.Errorf("unexpected temp payload")
			}
			return nil
		},
		ReplaceFn: func(tmpPath, dstPath string) error {
			return os.Rename(tmpPath, dstPath)
		},
	})
	if err != nil || !updated || newVer != "1.2.7" || smokeVer != "1.2.7" {
		t.Fatalf("performSelfUpdate = (%v, %q, %v), smokeVer=%q", updated, newVer, err, smokeVer)
	}

	gotBytes, err := os.ReadFile(realBin)
	if err != nil || string(gotBytes) != string(newPayload) {
		t.Fatalf("realBin content mismatch: %q err=%v", gotBytes, err)
	}
	fi, err := os.Lstat(linkPath)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink should remain a symlink, got mode=%v err=%v", fi.Mode(), err)
	}
}

func TestPerformSelfUpdateAlreadyLatest(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tsb")
	if err := os.WriteFile(bin, []byte("current"), 0755); err != nil {
		t.Fatal(err)
	}

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/sha256sums.txt":
			_, _ = w.Write([]byte(sha256Hex([]byte("forced")) + "  tsb-test\n"))
		case "/tsb-test":
			_, _ = w.Write([]byte("forced"))
		}
	}))
	defer srv.Close()

	updated, newVer, err := performSelfUpdate(selfUpdateOptions{
		TargetPath:    bin,
		CurrentVer:    "1.2.6",
		AssetName:     "tsb-test",
		ReleaseBaseFn: func(string) string { return srv.URL },
		LatestVerFn:   func() string { return "1.2.6" },
	})
	if err != nil || updated || newVer != "1.2.6" || hits != 0 {
		t.Fatalf("expected skip when equal, got (%v, %q, %v, hits=%d)", updated, newVer, err, hits)
	}

	updated, _, err = performSelfUpdate(selfUpdateOptions{
		TargetPath:    bin,
		CurrentVer:    "1.2.6",
		Force:         true,
		AssetName:     "tsb-test",
		ReleaseBaseFn: func(string) string { return srv.URL },
		LatestVerFn:   func() string { return "1.2.6" },
		SmokeTestFn:   func(string, string) error { return nil },
		ReplaceFn:     os.Rename,
	})
	if err != nil || !updated || hits != 2 {
		t.Fatalf("expected forced reinstall, got (%v, %v, hits=%d)", updated, err, hits)
	}
}

func TestPerformSelfUpdateChecksumMismatch(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tsb")
	if err := os.WriteFile(bin, []byte("original"), 0755); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sha256sums.txt":
			_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  tsb-test\n"))
		case "/tsb-test":
			_, _ = w.Write([]byte("corrupted-download"))
		}
	}))
	defer srv.Close()

	updated, _, err := performSelfUpdate(selfUpdateOptions{
		TargetPath:    bin,
		CurrentVer:    "1.2.5",
		AssetName:     "tsb-test",
		ReleaseBaseFn: func(string) string { return srv.URL },
		LatestVerFn:   func() string { return "1.2.6" },
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256") || updated {
		t.Fatalf("expected SHA-256 error, got updated=%v err=%v", updated, err)
	}
	got, _ := os.ReadFile(bin)
	if string(got) != "original" {
		t.Fatalf("original binary modified on checksum mismatch: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("expected temp files cleaned up, entries=%d", len(entries))
	}
}

func TestPerformSelfUpdateSmokeTestFailure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tsb")
	if err := os.WriteFile(bin, []byte("original"), 0755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("bad-binary")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sha256sums.txt":
			_, _ = w.Write([]byte(sha256Hex(payload) + "  tsb-test\n"))
		case "/tsb-test":
			_, _ = w.Write(payload)
		}
	}))
	defer srv.Close()

	updated, _, err := performSelfUpdate(selfUpdateOptions{
		TargetPath:    bin,
		CurrentVer:    "1.2.5",
		AssetName:     "tsb-test",
		ReleaseBaseFn: func(string) string { return srv.URL },
		LatestVerFn:   func() string { return "1.2.6" },
		SmokeTestFn:   func(string, string) error { return errors.New("smoke failed") },
	})
	if err == nil || !strings.Contains(err.Error(), "smoke failed") || updated {
		t.Fatalf("expected smoke test failure, got updated=%v err=%v", updated, err)
	}
	got, _ := os.ReadFile(bin)
	if string(got) != "original" {
		t.Fatalf("original binary modified on smoke failure: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("expected temp files cleaned up, entries=%d", len(entries))
	}
}

func TestPerformSelfUpdatePermissionDelegation(t *testing.T) {
	delegated := false
	updated, newVer, err := performSelfUpdate(selfUpdateOptions{
		TargetPath:   "/usr/local/bin/tsb",
		CurrentVer:   "1.2.5",
		AssetName:    "tsb-test",
		LatestVerFn:  func() string { return "1.2.6" },
		CheckWriteFn: func(string) bool { return false },
		SudoUpdateFn: func(dir string, interactive bool, latest string) (bool, string, error) {
			delegated = true
			if dir != "/usr/local/bin" || !interactive || latest != "1.2.6" {
				return false, "", fmt.Errorf("unexpected sudo args: %q %v %q", dir, interactive, latest)
			}
			return true, latest, nil
		},
		Interactive: true,
	})
	if err != nil || !updated || !delegated || newVer != "1.2.6" {
		t.Fatalf("delegation failed: updated=%v delegated=%v newVer=%q err=%v", updated, delegated, newVer, err)
	}
}

func TestGHProxyURLHelpers(t *testing.T) {
	yesURLs := []string{
		"https://github.com/guowanghushifu/tsubasactl/releases/download/v1.2.8/tsb-darwin-arm64",
		"https://api.github.com/repos/AFK-in-RL/yamabiko/releases/latest",
		"https://raw.githubusercontent.com/guowanghushifu/tsubasactl/main/install.sh",
		"https://release-assets.githubusercontent.com/asset/1",
		"https://objects.githubusercontent.com/obj/1",
	}
	for _, u := range yesURLs {
		if !isGitHubURL(u) {
			t.Errorf("isGitHubURL(%q) = false, want true", u)
		}
	}
	noURLs := []string{
		"http://127.0.0.1:8080/sha256sums.txt",
		"https://v4.gh-proxy.org/https://github.com/guowanghushifu/tsubasactl/releases/download/v1.2.8/tsb-darwin-arm64",
		"ftp://github.com/a/b",
		"://bad-url",
	}
	for _, u := range noURLs {
		if isGitHubURL(u) {
			t.Errorf("isGitHubURL(%q) = true, want false", u)
		}
	}

	raw := "https://github.com/guowanghushifu/tsubasactl/releases/download/v1.2.8/tsb-darwin-arm64"
	want := "https://v4.gh-proxy.org/" + raw
	if got := ghProxyURL(raw, ghProxyBase); got != want {
		t.Errorf("ghProxyURL = %q, want %q", got, want)
	}
	if got := ghProxyURL(raw, ghProxyBase+"/"); got != want {
		t.Errorf("ghProxyURL with trailing slash = %q, want %q", got, want)
	}
	if got := ghProxyURL(want, ghProxyBase); got != want {
		t.Errorf("ghProxyURL double wrap = %q, want %q", got, want)
	}
	if got := ghProxyURL("http://127.0.0.1:8080/a", ghProxyBase); got != "http://127.0.0.1:8080/a" {
		t.Errorf("ghProxyURL loopback = %q", got)
	}
	if got := ghProxyURL(raw, ""); got != raw {
		t.Errorf("ghProxyURL empty base = %q, want %q", got, raw)
	}

	boolCases := []struct {
		raw     string
		wantVal bool
		wantSet bool
	}{
		{"1", true, true},
		{"true", true, true},
		{"YES", true, true},
		{" on ", true, true},
		{"https://v4.gh-proxy.org", true, true},
		{"https://v4.gh-proxy.org/", true, true},
		{"0", false, true},
		{"false", false, true},
		{"NO", false, true},
		{"off", false, true},
		{"", false, false},
		{"   ", false, false},
		{"unknown", false, false},
	}
	for _, tc := range boolCases {
		v, s := parseEnvBool(tc.raw)
		if v != tc.wantVal || s != tc.wantSet {
			t.Errorf("parseEnvBool(%q) = (%v, %v), want (%v, %v)", tc.raw, v, s, tc.wantVal, tc.wantSet)
		}
	}

	t.Setenv("TSUBASA_GH_PROXY", "")
	if effectiveGitHubProxy(&State{Settings: Settings{GitHubProxy: false}}) {
		t.Errorf("expected false when both env and state are disabled")
	}
	if !effectiveGitHubProxy(&State{Settings: Settings{GitHubProxy: true}}) {
		t.Errorf("expected true when state enables GitHubProxy")
	}
	t.Setenv("TSUBASA_GH_PROXY", "1")
	if !effectiveGitHubProxy(&State{Settings: Settings{GitHubProxy: false}}) {
		t.Errorf("expected env=1 to override state=false")
	}
	t.Setenv("TSUBASA_GH_PROXY", "0")
	if effectiveGitHubProxy(&State{Settings: Settings{GitHubProxy: true}}) {
		t.Errorf("expected env=0 to override state=true")
	}
}

func TestGHFetcherAcceleratedDownloadAndAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/https://github.com/guowanghushifu/tsubasactl/releases/download/v1.2.8/tsb-darwin-arm64":
			_, _ = w.Write([]byte("binary-ok"))
		case "/https://api.github.com/repos/guowanghushifu/tsubasactl/releases/latest":
			if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
				t.Errorf("unexpected Accept header: %q", got)
			}
			_, _ = w.Write([]byte(`{"tag_name":"v1.2.8"}`))
		case "/https://api.github.com/repos/AFK-in-RL/yamabiko/releases/latest":
			_, _ = w.Write([]byte(`{"tag_name":"v314.75"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := &ghFetcher{ghProxy: true, ghProxyBase: srv.URL}

	resp, err := f.get("https://github.com/guowanghushifu/tsubasactl/releases/download/v1.2.8/tsb-darwin-arm64", 10*time.Second, false)
	if err != nil {
		t.Fatalf("f.get accelerated error: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "binary-ok" {
		t.Fatalf("f.get accelerated = (%d, %q)", resp.StatusCode, string(body))
	}

	if tag := f.latestTag("guowanghushifu/tsubasactl"); tag != "1.2.8" {
		t.Errorf("latestTag(tsubasactl) = %q, want %q", tag, "1.2.8")
	}
	if tag := f.latestTag("AFK-in-RL/yamabiko"); tag != "314.75" {
		t.Errorf("latestTag(yamabiko) = %q, want %q", tag, "314.75")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func testHTTPResponse(status int, body string, headers map[string]string) *http.Response {
	hdr := make(http.Header)
	for k, v := range headers {
		hdr.Set(k, v)
	}
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     hdr,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestGHFetcherAcceleratedFallback(t *testing.T) {
	assetURL := "https://github.com/guowanghushifu/tsubasactl/releases/download/v1.2.8/tsb-darwin-arm64"
	accelAssetURL := ghProxyBase + "/" + assetURL

	// 1. 加速节点返回 HTTP 502 时回退原始 GitHub URL
	var seen1 []string
	f1 := &ghFetcher{
		ghProxy:     true,
		ghProxyBase: ghProxyBase,
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			seen1 = append(seen1, u)
			if u == accelAssetURL {
				return testHTTPResponse(http.StatusBadGateway, "bad gateway", nil), nil
			}
			if u == assetURL {
				return testHTTPResponse(http.StatusOK, "direct-ok", nil), nil
			}
			return testHTTPResponse(http.StatusNotFound, "", nil), nil
		}),
	}
	resp1, err := f1.get(assetURL, 10*time.Second, false)
	if err != nil {
		t.Fatalf("fallback on 502 error: %v", err)
	}
	b1, _ := io.ReadAll(resp1.Body)
	resp1.Body.Close()
	if string(b1) != "direct-ok" || len(seen1) != 2 || seen1[0] != accelAssetURL || seen1[1] != assetURL {
		t.Fatalf("unexpected 502 fallback: body=%q seen=%v", string(b1), seen1)
	}

	// 2. 加速节点网络报错时回退原始 GitHub URL
	var seen2 []string
	f2 := &ghFetcher{
		ghProxy:     true,
		ghProxyBase: ghProxyBase,
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			seen2 = append(seen2, u)
			if u == accelAssetURL {
				return nil, errors.New("dial timeout")
			}
			if u == assetURL {
				return testHTTPResponse(http.StatusOK, "direct-after-err", nil), nil
			}
			return testHTTPResponse(http.StatusNotFound, "", nil), nil
		}),
	}
	resp2, err := f2.get(assetURL, 10*time.Second, false)
	if err != nil {
		t.Fatalf("fallback on network error: %v", err)
	}
	b2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if string(b2) != "direct-after-err" || len(seen2) != 2 || seen2[0] != accelAssetURL || seen2[1] != assetURL {
		t.Fatalf("unexpected network fallback: body=%q seen=%v", string(b2), seen2)
	}

	// 3. API 查版本返回 429 时回退直连 /releases/latest（不带代理前缀）
	apiTSB := ghProxyBase + "/https://api.github.com/repos/guowanghushifu/tsubasactl/releases/latest"
	directTSB := "https://github.com/guowanghushifu/tsubasactl/releases/latest"
	var seen3 []string
	f3 := &ghFetcher{
		ghProxy:     true,
		ghProxyBase: ghProxyBase,
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			seen3 = append(seen3, u)
			if u == apiTSB {
				return testHTTPResponse(http.StatusTooManyRequests, "rate limited", nil), nil
			}
			if u == directTSB {
				return testHTTPResponse(http.StatusFound, "", map[string]string{
					"Location": "https://github.com/guowanghushifu/tsubasactl/releases/tag/v1.2.9",
				}), nil
			}
			return testHTTPResponse(http.StatusNotFound, "", nil), nil
		}),
	}
	if tag := f3.latestTag("guowanghushifu/tsubasactl"); tag != "1.2.9" || len(seen3) != 2 || seen3[0] != apiTSB || seen3[1] != directTSB {
		t.Fatalf("unexpected latestTag 429 fallback: tag=%q seen=%v", tag, seen3)
	}

	// 4. API 查版本网络报错时回退直连 /releases/latest
	apiYama := ghProxyBase + "/https://api.github.com/repos/AFK-in-RL/yamabiko/releases/latest"
	directYama := "https://github.com/AFK-in-RL/yamabiko/releases/latest"
	var seen4 []string
	f4 := &ghFetcher{
		ghProxy:     true,
		ghProxyBase: ghProxyBase,
		transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			seen4 = append(seen4, u)
			if u == apiYama {
				return nil, errors.New("connection reset")
			}
			if u == directYama {
				return testHTTPResponse(http.StatusFound, "", map[string]string{
					"Location": "https://github.com/AFK-in-RL/yamabiko/releases/tag/v314.75",
				}), nil
			}
			return testHTTPResponse(http.StatusNotFound, "", nil), nil
		}),
	}
	if tag := f4.latestTag("AFK-in-RL/yamabiko"); tag != "314.75" || len(seen4) != 2 || seen4[0] != apiYama || seen4[1] != directYama {
		t.Fatalf("unexpected latestTag error fallback: tag=%q seen=%v", tag, seen4)
	}
}

func TestStateSaveLoadGitHubProxy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TSUBASA_CLI_HOME", dir)

	st := loadState()
	if st.Settings.GitHubProxy {
		t.Fatalf("default GitHubProxy should be false")
	}

	st.Settings.GitHubProxy = true
	if err := st.save(); err != nil {
		t.Fatalf("save state failed: %v", err)
	}
	reloaded := loadState()
	if !reloaded.Settings.GitHubProxy {
		t.Fatalf("expected reloaded GitHubProxy to be true")
	}

	legacy := `{"active":"","settings":{"listen_addr":"127.0.0.1:1080","paths":1,"hop":"10m","fec":true}}`
	if err := os.WriteFile(stateFile(), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	fromLegacy := loadState()
	if fromLegacy.Settings.GitHubProxy {
		t.Fatalf("legacy state without github_proxy should default to false")
	}
}
