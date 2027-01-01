package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
