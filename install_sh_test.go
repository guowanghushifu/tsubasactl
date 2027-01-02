//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runInstallSHTest(t *testing.T, ghProxyEnv string, failFirst bool) (urls []string, outText string, installedBin string) {
	t.Helper()
	raw, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatalf("读取 install.sh 失败：%v", err)
	}
	const origPick = "for d in /opt/homebrew/bin /usr/local/bin;"
	if !strings.Contains(string(raw), origPick) {
		t.Fatalf("install.sh 中未找到 %q，无法安全隔离安装目录", origPick)
	}
	patched := strings.Replace(string(raw), origPick, "for d in;", 1)

	tmp := t.TempDir()
	scriptPath := filepath.Join(tmp, "install.sh")
	if err := os.WriteFile(scriptPath, []byte(patched), 0700); err != nil {
		t.Fatal(err)
	}

	fakeHome := filepath.Join(tmp, "home")
	if err := os.MkdirAll(fakeHome, 0755); err != nil {
		t.Fatal(err)
	}
	stubBin := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(stubBin, 0755); err != nil {
		t.Fatal(err)
	}
	urlLog := filepath.Join(tmp, "urls.log")
	failMarker := filepath.Join(tmp, "failed-once")

	stubCurl := `#!/bin/sh
set -e
out=""
url=""
while [ "$#" -gt 0 ]; do
    case "$1" in
        -o)
            out="$2"
            shift 2
            ;;
        -*)
            shift
            ;;
        *)
            url="$1"
            shift
            ;;
    esac
done
printf '%s\n' "$url" >> "$STUB_URL_LOG"
if [ "${STUB_FAIL_FIRST:-0}" = "1" ] && [ ! -f "$STUB_FAIL_MARKER" ]; then
    : > "$STUB_FAIL_MARKER"
    exit 22
fi
cat > "$out" <<'EOF'
#!/bin/sh
exit 0
EOF
`
	if err := os.WriteFile(filepath.Join(stubBin, "curl"), []byte(stubCurl), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("/bin/sh", scriptPath)
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "HOME=") ||
			strings.HasPrefix(kv, "PATH=") ||
			strings.HasPrefix(kv, "TSUBASA_GH_PROXY=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"HOME="+fakeHome,
		"PATH="+stubBin+":"+os.Getenv("PATH"),
		"STUB_URL_LOG="+urlLog,
		"STUB_FAIL_MARKER="+failMarker,
	)
	if ghProxyEnv != "" {
		env = append(env, "TSUBASA_GH_PROXY="+ghProxyEnv)
	}
	if failFirst {
		env = append(env, "STUB_FAIL_FIRST=1")
	}
	cmd.Env = env

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install.sh 执行失败：%v\n输出：\n%s", err, string(out))
	}

	logBytes, err := os.ReadFile(urlLog)
	if err != nil {
		t.Fatalf("读取 url 日志失败：%v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(logBytes)), "\n") {
		if line != "" {
			urls = append(urls, line)
		}
	}
	installedBin = filepath.Join(fakeHome, ".local", "bin", "tsb")
	if _, err := os.Stat(installedBin); err != nil {
		t.Fatalf("未在隔离目录生成 tsb：%v", err)
	}
	return urls, string(out), installedBin
}

func TestInstallSHGitHubProxy(t *testing.T) {
	// 1. 默认不开启加速：直连原始 GitHub URL
	urls, _, _ := runInstallSHTest(t, "", false)
	if len(urls) != 1 || !strings.HasPrefix(urls[0], "https://github.com/guowanghushifu/tsubasactl/releases/latest/download/tsb-") {
		t.Fatalf("默认应请求原始 GitHub URL，实际：%v", urls)
	}

	// 2. TSUBASA_GH_PROXY=1：优先使用加速域名
	urls2, out2, _ := runInstallSHTest(t, "1", false)
	if len(urls2) != 1 || !strings.HasPrefix(urls2[0], "https://v4.gh-proxy.org/https://github.com/guowanghushifu/tsubasactl/releases/latest/download/tsb-") {
		t.Fatalf("开启加速后应请求加速 URL，实际：%v", urls2)
	}
	if !strings.Contains(out2, "https://v4.gh-proxy.org") {
		t.Fatalf("开启加速后输出缺少提示：%s", out2)
	}

	// 3. 加速下载失败时自动回退直连
	urls3, out3, _ := runInstallSHTest(t, "1", true)
	if len(urls3) != 2 ||
		!strings.HasPrefix(urls3[0], "https://v4.gh-proxy.org/https://github.com/guowanghushifu/tsubasactl/releases/latest/download/tsb-") ||
		!strings.HasPrefix(urls3[1], "https://github.com/guowanghushifu/tsubasactl/releases/latest/download/tsb-") {
		t.Fatalf("加速失败后应回退原始 URL，实际：%v", urls3)
	}
	if !strings.Contains(out3, "回退至原始 GitHub 地址") {
		t.Fatalf("缺少回退日志提示：%s", out3)
	}
}
