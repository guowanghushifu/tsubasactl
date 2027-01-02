package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseURIAndRenderTOML(t *testing.T) {
	// 1. look=quic 偷站节点
	n, err := ParseURI("tsubasa://secret123@23.238.13.36:26800?look=quic&sni=www.bing.com#dedirock-Tsubasa")
	if err != nil {
		t.Fatalf("解析 quic 节点失败：%v", err)
	}
	if n.Name != "dedirock-Tsubasa" || n.Server != "23.238.13.36:26800" || n.Look != "quic" || n.SNI != "www.bing.com" || n.Obfs {
		t.Fatalf("解析字段不对：%+v", n)
	}
	toml := RenderYamabikoTOML(n, defaultSettings())
	for _, want := range []string{
		`password     = "secret123"`,
		`exits        = ["dedirock-Tsubasa=23.238.13.36:26800"]`,
		`socks-listen = "127.0.0.1:5678"`,
		`paths        = 4`,
		`hop          = "10m"`,
		`look         = "quic"`,
		`look-name    = "www.bing.com"`,
		"enabled = true",
	} {
		if !strings.Contains(toml, want) {
			t.Errorf("quic 配置缺少 %s:\n%s", want, toml)
		}
	}
	if strings.Contains(toml, "[obfs]") {
		t.Errorf("quic 模式不应含 [obfs]:\n%s", toml)
	}

	// 2. obfs=tls 节点
	n2, err := ParseURI("tsubasa://pw456@[2001:db8::1]:15300?obfs=tls#中文节点 1")
	if err != nil {
		t.Fatalf("解析 obfs IPv6 节点失败：%v", err)
	}
	toml2 := RenderYamabikoTOML(n2, defaultSettings())
	if !strings.Contains(toml2, "[obfs]") || !strings.Contains(toml2, `prefix  = "tls"`) {
		t.Errorf("obfs 配置不对:\n%s", toml2)
	}
	if !strings.Contains(toml2, `exits        = ["1=[2001:db8::1]:15300"]`) {
		t.Errorf("中文标签清理不对:\n%s", toml2)
	}

	// 3. TCP 回退节点不应写 paths/hop
	n3, err := ParseURI("tsubasa://pw789@1.2.3.4:443?transport=tcp&look=tls&sni=www.bing.com#tcp-backup")
	if err != nil {
		t.Fatalf("解析 TCP 节点失败：%v", err)
	}
	toml3 := RenderYamabikoTOML(n3, defaultSettings())
	if strings.Contains(toml3, "paths") || strings.Contains(toml3, "hop") {
		t.Errorf("TCP 节点不应写 paths/hop:\n%s", toml3)
	}
	if !strings.Contains(toml3, `transport    = "tcp"`) || !strings.Contains(toml3, `look         = "tls"`) {
		t.Errorf("TCP 节点缺少 transport/look:\n%s", toml3)
	}

	// 4. 冲突参数应拒绝
	for _, bad := range []string{
		"http://example.com",
		"tsubasa://1.2.3.4:15300",
		"tsubasa://pw@1.2.3.4:15300?look=quic&obfs=tls&sni=www.bing.com",
		"tsubasa://pw@1.2.3.4:15300?transport=tcp&look=quic&sni=www.bing.com",
		"tsubasa://pw@1.2.3.4:15300?via=chainpw",
	} {
		if _, err := ParseURI(bad); err == nil {
			t.Errorf("非法链接未拒绝：%s", bad)
		}
	}
}

func TestParseLinksBase64(t *testing.T) {
	raw := "vless://ignored@1.1.1.1:443#v\ntsubasa://pw1@1.2.3.4:25000?obfs=tls#n1\ntsubasa://pw2@5.6.7.8:26000?look=quic&sni=www.bing.com#n2\n"
	enc := base64.StdEncoding.EncodeToString([]byte(raw))
	nodes, err := ParseLinks(enc)
	if err != nil {
		t.Fatalf("解析 base64 订阅失败：%v", err)
	}
	if len(nodes) != 2 || nodes[0].Name != "n1" || nodes[1].Name != "n2" {
		t.Fatalf("解析结果不对：%+v", nodes)
	}
}

func TestDiagnoseLog(t *testing.T) {
	n := Node{Name: "dd", Server: "23.238.13.36:26800"}
	if got := diagnoseLog("read udp 198.18.0.1:53446->23.238.13.36:26800: read: no route to host", n); !strings.Contains(got, "23.238.13.36") || !strings.Contains(got, "DIRECT") {
		t.Fatalf("未识别代理拦截报错：%q", got)
	}
	if got := diagnoseLog("crypto: no protocol version in common", n); !strings.Contains(got, "版本不匹配") {
		t.Fatalf("未识别版本不匹配：%q", got)
	}
}

func TestParseYamabikoVersion(t *testing.T) {
	if got := parseYamabikoVersion("yamabiko 310.30 (wire protocol 2; go1.27.3 darwin/arm64; fec amx)\n"); got != "310.30" {
		t.Fatalf("版本解析失败：%q", got)
	}
}

func TestParseURIAndRenderFakeTCP(t *testing.T) {
	// 1. Fake-TCP + look=tls + sni + hello=browser
	raw := "tsubasa://some_password@23.82.99.2:15301?transport=faketcp&look=tls&sni=www.fastly.com&hello=browser#HDZ-SFO2-FakeTCP"
	n, err := ParseURI(raw)
	if err != nil {
		t.Fatalf("解析 Fake-TCP 节点失败：%v", err)
	}
	if n.Name != "HDZ-SFO2-FakeTCP" || n.Server != "23.82.99.2:15301" || n.Password != "some_password" ||
		n.Transport != "faketcp" || n.Look != "tls" || n.SNI != "www.fastly.com" || n.Hello != "browser" ||
		n.Obfs || !n.NeedsFakeTCP() {
		t.Fatalf("Fake-TCP 解析字段不对：%+v", n)
	}
	if sum := n.Summary(); !strings.Contains(sum, "faketcp") || !strings.Contains(sum, "tls 偷站 (www.fastly.com)") {
		t.Fatalf("Fake-TCP 摘要不对：%q", sum)
	}
	toml := RenderYamabikoTOML(n, defaultSettings())
	for _, want := range []string{
		`password     = "some_password"`,
		`exits        = ["HDZ-SFO2-FakeTCP=23.82.99.2:15301"]`,
		`socks-listen = "127.0.0.1:5678"`,
		`transport    = "faketcp"`,
		`paths        = 4`,
		`look         = "tls"`,
		`look-name    = "www.fastly.com"`,
		"enabled = true",
	} {
		if !strings.Contains(toml, want) {
			t.Errorf("Fake-TCP 配置缺少 %s:\n%s", want, toml)
		}
	}
	if strings.Contains(toml, "hop") || strings.Contains(toml, "[obfs]") {
		t.Errorf("Fake-TCP 配置不应含 hop 或 [obfs]:\n%s", toml)
	}

	// 2. faketcp-auto + look=quic + hello=browser
	nAuto, err := ParseURI("tsubasa://pw@1.2.3.4:15300?transport=faketcp-auto&look=quic&sni=www.fastly.com&hello=browser#auto-node")
	if err != nil {
		t.Fatalf("解析 faketcp-auto 节点失败：%v", err)
	}
	if !nAuto.NeedsFakeTCP() || nAuto.Hello != "browser" {
		t.Fatalf("faketcp-auto 解析字段不对：%+v", nAuto)
	}
	tomlAuto := RenderYamabikoTOML(nAuto, defaultSettings())
	for _, want := range []string{
		`transport    = "faketcp-auto"`,
		`paths        = 4`,
		`look         = "quic"`,
		`look-name    = "www.fastly.com"`,
	} {
		if !strings.Contains(tomlAuto, want) {
			t.Errorf("faketcp-auto 配置缺少 %s:\n%s", want, tomlAuto)
		}
	}
	if strings.Contains(tomlAuto, "hop") {
		t.Errorf("faketcp-auto 配置不应含 hop:\n%s", tomlAuto)
	}

	// 3. 313.33+ 无 sni 的 look=tls 与 look=quic 节点（自动选站且不输出空 look-name）
	nNoSNIFT, err := ParseURI("tsubasa://pw@1.2.3.4:15301?transport=faketcp&look=tls&hello=unknown#no-sni-ft")
	if err != nil {
		t.Fatalf("解析无 sni Fake-TCP 节点失败：%v", err)
	}
	if nNoSNIFT.Hello != "" || !strings.Contains(nNoSNIFT.Summary(), "tls 偷站 (自动选站)") {
		t.Fatalf("无 sni Fake-TCP 节点状态异常：%+v summary=%q", nNoSNIFT, nNoSNIFT.Summary())
	}
	tomlNoSNIFT := RenderYamabikoTOML(nNoSNIFT, defaultSettings())
	if !strings.Contains(tomlNoSNIFT, `look         = "tls"`) || strings.Contains(tomlNoSNIFT, "look-name") {
		t.Errorf("无 sni Fake-TCP 配置不应包含 look-name:\n%s", tomlNoSNIFT)
	}

	nNoSNIQUIC, err := ParseURI("tsubasa://pw@1.2.3.4:15300?look=quic#no-sni-quic")
	if err != nil {
		t.Fatalf("解析无 sni QUIC 节点失败：%v", err)
	}
	if !strings.Contains(nNoSNIQUIC.Summary(), "quic 偷站 (自动选站)") {
		t.Fatalf("无 sni QUIC 摘要不对：%q", nNoSNIQUIC.Summary())
	}
	tomlNoSNIQUIC := RenderYamabikoTOML(nNoSNIQUIC, defaultSettings())
	if !strings.Contains(tomlNoSNIQUIC, `look         = "quic"`) || strings.Contains(tomlNoSNIQUIC, "look-name") {
		t.Errorf("无 sni QUIC 配置不应包含 look-name:\n%s", tomlNoSNIQUIC)
	}

	// 4. Fake-TCP 冲突参数仍应拒绝
	for _, bad := range []string{
		"tsubasa://pw@1.2.3.4:15301?transport=faketcp&look=quic&sni=www.fastly.com",
		"tsubasa://pw@1.2.3.4:15301?transport=udp&look=tls&sni=www.fastly.com",
		"tsubasa://pw@1.2.3.4:15301?transport=faketcp&look=tls&obfs=tls&sni=www.fastly.com",
	} {
		if _, err := ParseURI(bad); err == nil {
			t.Errorf("非法 Fake-TCP 链接未拒绝：%s", bad)
		}
	}
}

func TestVersionLess(t *testing.T) {
	cases := []struct {
		cur, min string
		want     bool
	}{
		{"310.30", "313.70", true},
		{"313.70", "313.70", false},
		{"313.90", "313.70", false},
		{"313.90-yamabiko", "313.70", false},
		{"312.9", "312.25", true},
		{"v312.24", "312.25", true},
		{"", "313.70", false},
		{"bad", "313.70", false},
	}
	for _, tc := range cases {
		if got := versionLess(tc.cur, tc.min); got != tc.want {
			t.Errorf("versionLess(%q, %q) = %v, want %v", tc.cur, tc.min, got, tc.want)
		}
	}
	if minFakeTCPCoreVersionForOS("darwin") != "313.70" {
		t.Errorf("darwin min version mismatch")
	}
	if minFakeTCPCoreVersionForOS("linux") != "312.25" {
		t.Errorf("linux min version mismatch")
	}
	if minFakeTCPCoreVersionForOS("windows") != "312.25" {
		t.Errorf("windows min version mismatch")
	}
}

func TestDiagnoseLogFakeTCP(t *testing.T) {
	n := Node{Name: "ft", Server: "23.82.99.2:15301", Transport: "faketcp"}
	if got := diagnoseLog("faketcp: /dev/bpf (needs root): permission denied", n); !strings.Contains(got, "root") {
		t.Fatalf("未识别 macOS /dev/bpf 权限报错：%q", got)
	}
	if got := diagnoseLog("faketcp: socket (need CAP_NET_RAW/root): operation not permitted", n); !strings.Contains(got, "root") {
		t.Fatalf("未识别 CAP_NET_RAW 权限报错：%q", got)
	}
	for _, msg := range []string{
		"faketcp: fake TCP on Windows needs WinDivert.dll and WinDivert64.sys beside the executable",
		"faketcp: WinDivert64.sys is not beside WinDivert.dll",
		"faketcp: fake TCP on Windows needs an administrator",
	} {
		if got := diagnoseLog(msg, n); !strings.Contains(got, "WinDivert") {
			t.Fatalf("未识别 Windows WinDivert/管理员报错 (%s)：%q", msg, got)
		}
	}
	if got := diagnoseLog("faketcp: unsupported on this platform", n); !strings.Contains(got, "tsb update") {
		t.Fatalf("未识别 unsupported 报错：%q", got)
	}
}

func TestIsUnsafeRemoveDir(t *testing.T) {
	if !isUnsafeRemoveDir("/") {
		t.Errorf("根目录应被判定为高危")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if !isUnsafeRemoveDir(home) {
			t.Errorf("主目录 %s 应被判定为高危", home)
		}
		if isUnsafeRemoveDir(filepath.Join(home, ".tsubasa-cli")) {
			t.Errorf("正常数据目录不应被误判为高危")
		}
	}
	if isUnsafeRemoveDir(t.TempDir()) {
		t.Errorf("临时目录不应被误判为高危")
	}
}

func TestSpeedTestParams(t *testing.T) {
	s10, err := speedTestParams(10)
	if err != nil {
		t.Fatalf("speedTestParams(10) error: %v", err)
	}
	if s10.Label != "Cloudflare" || s10.URL != "https://speed.cloudflare.com/__down?bytes=10000000" || s10.Chunks != 1 || s10.Timeout != 40*time.Second {
		t.Fatalf("speedTestParams(10) = %+v", s10)
	}

	s100, err := speedTestParams(100)
	if err != nil {
		t.Fatalf("speedTestParams(100) error: %v", err)
	}
	if s100.Label != "Cloudflare" || s100.URL != "https://speed.cloudflare.com/__down?bytes=50000000" || s100.Chunks != 2 || s100.Timeout != 120*time.Second {
		t.Fatalf("speedTestParams(100) = %+v", s100)
	}

	for _, invalid := range []int{0, -1, 50} {
		if _, err := speedTestParams(invalid); err == nil {
			t.Errorf("speedTestParams(%d) expected error, got nil", invalid)
		}
	}
}

func TestSelectVultrFallback(t *testing.T) {
	cases := []struct {
		loc, colo, wantLabel, wantSub string
	}{
		{"JP", "NRT", "Vultr 东京", "hnd-jp-ping.vultr.com"},
		{"TW", "TPE", "Vultr 东京", "hnd-jp-ping.vultr.com"},
		{"HK", "HKG", "Vultr 东京", "hnd-jp-ping.vultr.com"},
		{"KR", "ICN", "Vultr 首尔", "sel-kor-ping.vultr.com"},
		{"SG", "SIN", "Vultr 新加坡", "sgp-ping.vultr.com"},
		{"AU", "SYD", "Vultr 悉尼", "syd-au-ping.vultr.com"},
		{"GB", "LHR", "Vultr 伦敦", "lon-gb-ping.vultr.com"},
		{"NL", "AMS", "Vultr 阿姆斯特丹", "ams-nl-ping.vultr.com"},
		{"DE", "FRA", "Vultr 法兰克福", "fra-de-ping.vultr.com"},
		{"US", "SJC", "Vultr 硅谷", "sjo-ca-us-ping.vultr.com"},
		{"US", "LAX", "Vultr 洛杉矶", "lax-ca-us-ping.vultr.com"},
		{"US", "EWR", "Vultr 新泽西", "nj-us-ping.vultr.com"},
		{"US", "", "Vultr 洛杉矶", "lax-ca-us-ping.vultr.com"},
		{"BR", "GRU", "Vultr 新泽西", "nj-us-ping.vultr.com"},
		{"", "", "Vultr 洛杉矶", "lax-ca-us-ping.vultr.com"},
	}
	for _, tc := range cases {
		s10 := vultrFallbackSpec(10, tc.loc, tc.colo)
		if s10.Label != tc.wantLabel || !strings.Contains(s10.URL, tc.wantSub) ||
			s10.Range != "bytes=0-9999999" || s10.MaxBytes != 10_000_000 || s10.Timeout != 40*time.Second {
			t.Errorf("vultrFallbackSpec(10, %q, %q) = %+v", tc.loc, tc.colo, s10)
		}
		s100 := vultrFallbackSpec(100, tc.loc, tc.colo)
		if s100.Label != tc.wantLabel || !strings.Contains(s100.URL, tc.wantSub) ||
			s100.Range != "" || s100.MaxBytes != 0 || s100.Timeout != 120*time.Second {
			t.Errorf("vultrFallbackSpec(100, %q, %q) = %+v", tc.loc, tc.colo, s100)
		}
	}
}

func TestRunSpeedDownloadRange(t *testing.T) {
	// 1. Range request returning 206 Partial Content
	var gotRange string
	srv206 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange = r.Header.Get("Range")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(bytes.Repeat([]byte("r"), 1024))
	}))
	defer srv206.Close()

	n, _, err := runSpeedDownload(context.Background(), srv206.Client(), speedTestSpec{
		URL:      srv206.URL,
		Chunks:   1,
		Range:    "bytes=0-1023",
		MaxBytes: 1024,
		Timeout:  10 * time.Second,
	})
	if err != nil || gotRange != "bytes=0-1023" || n != 1024 {
		t.Fatalf("206 range got n=%d range=%q err=%v", n, gotRange, err)
	}

	// 2. Range request falling back to 200 OK capped by MaxBytes
	srv200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte("f"), 4096))
	}))
	defer srv200.Close()

	n2, _, err := runSpeedDownload(context.Background(), srv200.Client(), speedTestSpec{
		URL:      srv200.URL,
		Chunks:   1,
		Range:    "bytes=0-511",
		MaxBytes: 512,
		Timeout:  10 * time.Second,
	})
	if err != nil || n2 != 512 {
		t.Fatalf("200 capped range got n=%d err=%v", n2, err)
	}
}

func TestRunSpeedWithFallback(t *testing.T) {
	fbPayload := bytes.Repeat([]byte("v"), 64*1024)
	fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(fbPayload)
	}))
	defer fbSrv.Close()
	fbSpec := speedTestSpec{Label: "Vultr 东京", URL: fbSrv.URL, Chunks: 1, Timeout: 10 * time.Second}

	// 1. 403 triggers fallback
	p403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer p403.Close()
	n, _, lbl, err := runSpeedWithFallback(fbSrv.Client(), speedTestSpec{Label: "Cloudflare", URL: p403.URL, Chunks: 1, Timeout: 10 * time.Second}, fbSpec)
	if err != nil || lbl != "Vultr 东京" || n != int64(len(fbPayload)) {
		t.Fatalf("403 fallback got (%d, %q, %v)", n, lbl, err)
	}

	// 2. 429 triggers fallback
	p429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer p429.Close()
	n, _, lbl, err = runSpeedWithFallback(fbSrv.Client(), speedTestSpec{Label: "Cloudflare", URL: p429.URL, Chunks: 1, Timeout: 10 * time.Second}, fbSpec)
	if err != nil || lbl != "Vultr 东京" || n != int64(len(fbPayload)) {
		t.Fatalf("429 fallback got (%d, %q, %v)", n, lbl, err)
	}

	// 3. 200 on chunk 1 then 403 on chunk 2 triggers fallback
	var hits atomic.Int32
	pPart := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("c"), 1024))
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer pPart.Close()
	n, _, lbl, err = runSpeedWithFallback(fbSrv.Client(), speedTestSpec{Label: "Cloudflare", URL: pPart.URL, Chunks: 2, Timeout: 10 * time.Second}, fbSpec)
	if err != nil || lbl != "Vultr 东京" || n != int64(len(fbPayload)) {
		t.Fatalf("chunk2-403 fallback got (%d, %q, %v)", n, lbl, err)
	}

	// 4. 404 does NOT trigger fallback
	p404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer p404.Close()
	n, _, lbl, err = runSpeedWithFallback(fbSrv.Client(), speedTestSpec{Label: "Cloudflare", URL: p404.URL, Chunks: 1, Timeout: 10 * time.Second}, fbSpec)
	if err == nil || lbl != "Cloudflare" || n != 0 {
		t.Fatalf("404 should not fallback, got (%d, %q, %v)", n, lbl, err)
	}
}

func TestRunSpeedDownload(t *testing.T) {
	// 1. 2-chunk success
	chunkPayload := bytes.Repeat([]byte("a"), 64*1024)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(chunkPayload)
	}))
	defer srv.Close()

	n, _, err := runSpeedDownload(context.Background(), srv.Client(), speedTestSpec{
		URL:     srv.URL,
		Chunks:  2,
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("2-chunk download failed: %v", err)
	}
	if n != int64(2*len(chunkPayload)) || hits.Load() != 2 {
		t.Fatalf("2-chunk got n=%d hits=%d", n, hits.Load())
	}

	// 2. 403 on chunk 1
	srv403 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv403.Close()

	n403, _, err := runSpeedDownload(context.Background(), srv403.Client(), speedTestSpec{
		URL:     srv403.URL,
		Chunks:  2,
		Timeout: 10 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "403 Forbidden") || n403 != 0 {
		t.Fatalf("expected 403 error with n=0, got n=%d err=%v", n403, err)
	}

	// 3. Partial download (403 on chunk 2)
	partPayload := bytes.Repeat([]byte("b"), 32*1024)
	var partHits atomic.Int32
	srvPart := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if partHits.Add(1) == 1 {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(partPayload)
			return
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srvPart.Close()

	nPart, _, err := runSpeedDownload(context.Background(), srvPart.Client(), speedTestSpec{
		URL:     srvPart.URL,
		Chunks:  2,
		Timeout: 10 * time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "403 Forbidden") || nPart != int64(len(partPayload)) {
		t.Fatalf("expected partial 403 error with n=%d, got n=%d err=%v", len(partPayload), nPart, err)
	}
}

func TestParseTestSpeedArgs(t *testing.T) {
	valid := []struct {
		args []string
		want int
	}{
		{nil, 0},
		{[]string{}, 0},
		{[]string{"--speed"}, 10},
		{[]string{"-s"}, 10},
		{[]string{"--speed", "10"}, 10},
		{[]string{"--speed=10"}, 10},
		{[]string{"--speed", "10MB"}, 10},
		{[]string{"-s", "10m"}, 10},
		{[]string{"-s=10mb"}, 10},
		{[]string{"--speed", "100"}, 100},
		{[]string{"--speed=100"}, 100},
		{[]string{"--speed", "100MB"}, 100},
		{[]string{"-s", "100m"}, 100},
		{[]string{"-s=100mb"}, 100},
	}
	for _, tc := range valid {
		got, err := parseTestSpeedArgs(tc.args)
		if err != nil {
			t.Errorf("parseTestSpeedArgs(%v) unexpected error: %v", tc.args, err)
			continue
		}
		if got != tc.want {
			t.Errorf("parseTestSpeedArgs(%v) = %d, want %d", tc.args, got, tc.want)
		}
	}

	invalid := [][]string{
		{"--speed", "50"},
		{"--speed="},
		{"-s="},
		{"--speed", "100mmb"},
		{"--other"},
		{"--speed", "10", "extra"},
		{"--speed=10", "extra"},
	}
	for _, args := range invalid {
		if got, err := parseTestSpeedArgs(args); err == nil {
			t.Errorf("parseTestSpeedArgs(%v) expected error, got %d", args, got)
		}
	}
}

func TestDefaultSettingsAndLoadState(t *testing.T) {
	def := defaultSettings()
	if def.ListenAddr != "127.0.0.1:5678" || def.Paths != 4 {
		t.Fatalf("defaultSettings() = %+v, want ListenAddr=127.0.0.1:5678 Paths=4", def)
	}

	dir := t.TempDir()
	t.Setenv("TSUBASA_CLI_HOME", dir)

	// 1. 配置文件不存在时使用默认值
	missing := loadState()
	if missing.Settings.ListenAddr != "127.0.0.1:5678" || missing.Settings.Paths != 4 {
		t.Fatalf("loadState() missing file = %+v", missing.Settings)
	}

	// 2. 空 listen_addr 或 paths <= 0 回退到默认值
	fallbackJSON := `{"settings":{"listen_addr":"","paths":0,"hop":"10m","fec":true}}`
	if err := os.WriteFile(stateFile(), []byte(fallbackJSON), 0600); err != nil {
		t.Fatal(err)
	}
	fallback := loadState()
	if fallback.Settings.ListenAddr != "127.0.0.1:5678" || fallback.Settings.Paths != 4 {
		t.Fatalf("loadState() fallback = %+v", fallback.Settings)
	}

	// 3. 保留用户显式保存的配置
	customJSON := `{"settings":{"listen_addr":"127.0.0.1:1080","paths":1,"hop":"10m","fec":true}}`
	if err := os.WriteFile(stateFile(), []byte(customJSON), 0600); err != nil {
		t.Fatal(err)
	}
	custom := loadState()
	if custom.Settings.ListenAddr != "127.0.0.1:1080" || custom.Settings.Paths != 1 {
		t.Fatalf("loadState() custom = %+v, want ListenAddr=127.0.0.1:1080 Paths=1", custom.Settings)
	}
}
