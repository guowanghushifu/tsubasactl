package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	tsbRepo     = "guowanghushifu/tsubasactl"
	ghProxyBase = "https://v4.gh-proxy.org"
)

func parseEnvBool(raw string) (val bool, set bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on", ghProxyBase, ghProxyBase + "/":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func effectiveGitHubProxy(st *State) bool {
	if val, set := parseEnvBool(os.Getenv("TSUBASA_GH_PROXY")); set {
		return val
	}
	return st != nil && st.Settings.GitHubProxy
}

func isGitHubURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "github.com", "api.github.com", "raw.githubusercontent.com",
		"release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return true
	default:
		return false
	}
}

func ghProxyURL(rawURL, proxyBase string) string {
	base := strings.TrimRight(strings.TrimSpace(proxyBase), "/")
	if base == "" || !isGitHubURL(rawURL) || strings.HasPrefix(rawURL, base+"/") {
		return rawURL
	}
	return base + "/" + rawURL
}

// ghFetcher 访问 GitHub Releases，可选开启加速节点并在失败时自动回退直连或本地 SOCKS5
type ghFetcher struct {
	proxyAddr   string
	useProxy    bool
	ghProxy     bool
	ghProxyBase string            // 默认为 ghProxyBase 常量，单测可注入 mock 地址
	transport   http.RoundTripper // 可选，供单测注入自定义 RoundTripper
	loggedAccel bool              // 每个 fetcher 仅打印一次启用提示
}

func newGHFetcher(st *State) *ghFetcher {
	f := &ghFetcher{
		ghProxy:     effectiveGitHubProxy(st),
		ghProxyBase: ghProxyBase,
	}
	if st != nil {
		f.proxyAddr = strings.TrimSpace(st.Settings.ListenAddr)
	}
	return f
}

func (f *ghFetcher) directClient(timeout time.Duration, noRedirect bool) *http.Client {
	var tr http.RoundTripper
	if f != nil && f.transport != nil {
		tr = f.transport
	} else {
		tr = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
		}
	}
	c := &http.Client{Transport: tr, Timeout: timeout}
	if noRedirect {
		c.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return c
}

func (f *ghFetcher) proxyClient(timeout time.Duration, noRedirect bool) *http.Client {
	c := socksHTTPClient(f.proxyAddr, timeout)
	if noRedirect {
		c.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return c
}

func doGet(client *http.Client, rawURL, accept string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tsb/"+version)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	return client.Do(req)
}

func (f *ghFetcher) activeGHProxyBase() string {
	if f == nil || !f.ghProxy {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(f.ghProxyBase), "/")
	if base == "" {
		base = ghProxyBase
	}
	return base
}

func (f *ghFetcher) logAccelOnce(base string) {
	if f == nil || f.loggedAccel {
		return
	}
	f.loggedAccel = true
	info("已开启 GitHub 下载加速：%s", base)
}

func (f *ghFetcher) getDirectOrSocks(rawURL string, timeout time.Duration, noRedirect bool) (*http.Response, error) {
	if f != nil && f.useProxy && f.proxyAddr != "" && tcpReachable(f.proxyAddr) {
		return doGet(f.proxyClient(timeout, noRedirect), rawURL, "")
	}
	resp, err := doGet(f.directClient(timeout, noRedirect), rawURL, "")
	if err == nil {
		return resp, nil
	}
	if f != nil && f.proxyAddr != "" && tcpReachable(f.proxyAddr) {
		info("直连 GitHub 失败，尝试通过本地代理 %s 访问...", f.proxyAddr)
		f.useProxy = true
		return doGet(f.proxyClient(timeout, noRedirect), rawURL, "")
	}
	return nil, err
}

func (f *ghFetcher) get(rawURL string, timeout time.Duration, noRedirect bool) (*http.Response, error) {
	if base := f.activeGHProxyBase(); base != "" && isGitHubURL(rawURL) {
		f.logAccelOnce(base)
		accelURL := ghProxyURL(rawURL, base)
		resp, err := doGet(f.directClient(timeout, noRedirect), accelURL, "")
		if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return resp, nil
		}
		if err != nil {
			warn("GitHub 加速节点访问失败（%v），回退至原始 GitHub 地址...", err)
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			warn("GitHub 加速节点返回 HTTP %d，回退至原始 GitHub 地址...", resp.StatusCode)
		}
		return f.getDirectOrSocks(rawURL, timeout, noRedirect)
	}
	return f.getDirectOrSocks(rawURL, timeout, noRedirect)
}

func (f *ghFetcher) latestTagViaProxyAPI(repo, base string) string {
	f.logAccelOnce(base)
	apiURL := ghProxyURL("https://api.github.com/repos/"+repo+"/releases/latest", base)
	resp, err := doGet(f.directClient(20*time.Second, false), apiURL, "application/vnd.github+json")
	if err != nil {
		warn("通过 GitHub 加速查询 %s 版本失败（%v），回退至原始 GitHub 地址...", repo, err)
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		warn("通过 GitHub 加速查询 %s 版本失败（HTTP %d），回退至原始 GitHub 地址...", repo, resp.StatusCode)
		return ""
	}
	var payload struct {
		TagName string `json:"tag_name"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
		warn("解析 GitHub 加速返回的版本信息失败（%v），回退至原始 GitHub 地址...", err)
		return ""
	}
	tag := strings.TrimPrefix(strings.TrimSpace(payload.TagName), "v")
	tag = strings.TrimPrefix(tag, "V")
	if tag == "" {
		warn("通过 GitHub 加速未获取到 %s 版本号，回退至原始 GitHub 地址...", repo)
		return ""
	}
	return tag
}

func (f *ghFetcher) latestTagDirect(repo string) string {
	resp, err := f.getDirectOrSocks("https://github.com/"+repo+"/releases/latest", 20*time.Second, true)
	if err != nil {
		return ""
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if i := strings.LastIndex(loc, "/tag/"); i >= 0 {
		return strings.TrimPrefix(loc[i+5:], "v")
	}
	return ""
}

func (f *ghFetcher) latestTag(repo string) string {
	if base := f.activeGHProxyBase(); base != "" {
		if tag := f.latestTagViaProxyAPI(repo, base); tag != "" {
			return tag
		}
	}
	return f.latestTagDirect(repo)
}

func parseSemver(v string) ([3]int, bool) {
	var out [3]int
	s := strings.TrimSpace(v)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return out, false
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return out, false
	}
	for i, p := range parts {
		if p == "" {
			return out, false
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func compareSemver(a, b string) (int, bool) {
	va, ok1 := parseSemver(a)
	vb, ok2 := parseSemver(b)
	if !ok1 || !ok2 {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if va[i] < vb[i] {
			return -1, true
		}
		if va[i] > vb[i] {
			return 1, true
		}
	}
	return 0, true
}

func tsbAssetNameFor(goos, goarch string) (string, error) {
	switch goos {
	case "darwin", "linux":
		if goarch != "arm64" && goarch != "amd64" {
			return "", fmt.Errorf("暂不支持当前平台自动更新：%s/%s", goos, goarch)
		}
		return fmt.Sprintf("tsb-%s-%s", goos, goarch), nil
	case "windows":
		if goarch != "amd64" {
			return "", fmt.Errorf("暂不支持当前平台自动更新：%s/%s", goos, goarch)
		}
		return "tsb-windows-amd64.exe", nil
	default:
		return "", fmt.Errorf("暂不支持当前平台自动更新：%s/%s", goos, goarch)
	}
}

func tsbReleaseBaseURL(ver string) string {
	v := strings.TrimPrefix(strings.TrimSpace(ver), "v")
	return fmt.Sprintf("https://github.com/%s/releases/download/v%s", tsbRepo, v)
}

func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func parseSHA256Sums(content, filename string) (string, error) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || !isHexSHA256(fields[0]) {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		name = strings.ReplaceAll(name, "\\", "/")
		if name == filename || path.Base(name) == filename {
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("sha256sums.txt 中未找到 %s 的校验值", filename)
}

func resolveSelfUpdateTarget() (string, error) {
	p, err := os.Executable()
	if err != nil || strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("无法定位当前 tsb 程序路径：%v", err)
	}
	p = filepath.Clean(strings.TrimSuffix(p, " (deleted)"))
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		realP, err := filepath.EvalSymlinks(p)
		if err != nil {
			return "", fmt.Errorf("解析符号链接失败：%v", err)
		}
		p = filepath.Clean(realP)
	}
	return p, nil
}

func canWriteDir(dir string) bool {
	f, err := os.CreateTemp(dir, ".tsb-perm-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func smokeTestTSBBinary(binPath, wantVer string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binPath, "version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("新版 tsb 自检运行失败：%v（%s）", err, strings.TrimSpace(string(out)))
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	want := strings.TrimPrefix(strings.TrimSpace(wantVer), "v")
	if len(fields) < 2 || fields[0] != "tsb" || strings.TrimPrefix(fields[1], "v") != want {
		return fmt.Errorf("新版 tsb 版本校验不匹配：期望 %s，实际输出 %q", want, strings.TrimSpace(string(out)))
	}
	return nil
}

type selfUpdateOptions struct {
	TargetPath    string
	CurrentVer    string
	Force         bool
	Interactive   bool
	Fetcher       *ghFetcher
	AssetName     string
	ReleaseBaseFn func(ver string) string
	LatestVerFn   func() string
	SmokeTestFn   func(binPath, wantVer string) error
	ReplaceFn     func(tmpPath, dstPath string) error
	ConfirmFn     func(prompt string, def bool) bool
	CheckWriteFn  func(dir string) bool
	SudoUpdateFn  func(dir string, interactive bool, latest string) (bool, string, error)
}

func defaultSudoUpdate(dir string, _ bool, latest string) (bool, string, error) {
	if runtime.GOOS == "windows" {
		return false, "", fmt.Errorf("没有权限写入 %s，请以管理员身份运行 PowerShell 后执行 tsb update self", dir)
	}
	if os.Geteuid() != 0 && isInteractiveTTY() {
		if _, err := exec.LookPath("sudo"); err == nil {
			warn("目标目录 %s 需要管理员权限写入", dir)
			if confirm("是否使用 sudo 提权更新 tsb？", true) {
				if err := runWithSudo([]string{"update", "self", "--force"}); err != nil {
					return false, "", err
				}
				return true, latest, nil
			}
		}
	}
	return false, "", fmt.Errorf("没有权限写入 %s，请使用 sudo tsb update self 更新", dir)
}

func performSelfUpdate(opts selfUpdateOptions) (bool, string, error) {
	if opts.Fetcher == nil {
		opts.Fetcher = newGHFetcher(nil)
	}
	if opts.CurrentVer == "" {
		opts.CurrentVer = version
	}
	if opts.AssetName == "" {
		name, err := tsbAssetNameFor(runtime.GOOS, runtime.GOARCH)
		if err != nil {
			return false, "", err
		}
		opts.AssetName = name
	}
	if opts.TargetPath == "" {
		p, err := resolveSelfUpdateTarget()
		if err != nil {
			return false, "", err
		}
		opts.TargetPath = p
	}
	if opts.ReleaseBaseFn == nil {
		opts.ReleaseBaseFn = tsbReleaseBaseURL
	}
	if opts.LatestVerFn == nil {
		opts.LatestVerFn = func() string { return opts.Fetcher.latestTag(tsbRepo) }
	}
	if opts.SmokeTestFn == nil {
		opts.SmokeTestFn = smokeTestTSBBinary
	}
	if opts.ReplaceFn == nil {
		opts.ReplaceFn = replaceSelfBinary
	}
	if opts.ConfirmFn == nil {
		opts.ConfirmFn = confirm
	}
	if opts.CheckWriteFn == nil {
		opts.CheckWriteFn = canWriteDir
	}
	if opts.SudoUpdateFn == nil {
		opts.SudoUpdateFn = defaultSudoUpdate
	}

	info("正在查询 tsb 最新版本...")
	latest := strings.TrimPrefix(strings.TrimSpace(opts.LatestVerFn()), "v")
	if latest == "" {
		return false, "", errors.New("拿不到 tsb 最新版本号，请检查网络")
	}

	cur := strings.TrimPrefix(strings.TrimSpace(opts.CurrentVer), "v")
	if cmp, okVer := compareSemver(cur, latest); okVer && cmp >= 0 {
		if !opts.Force {
			if opts.Interactive {
				if !opts.ConfirmFn(fmt.Sprintf("tsb 已经是最新 %s（最新正式版 %s），还要重装？", cur, latest), false) {
					return false, latest, nil
				}
			} else {
				ok("tsb 已经是最新版本：%s", cur)
				return false, latest, nil
			}
		}
	} else if !okVer && !opts.Force {
		if opts.Interactive {
			if !opts.ConfirmFn(fmt.Sprintf("当前为开发/自编译版本（%s），是否替换为最新正式版 %s？", opts.CurrentVer, latest), true) {
				return false, latest, nil
			}
		} else {
			info("当前为开发/自编译版本（%s），将更新为正式版 %s", opts.CurrentVer, latest)
		}
	}

	targetDir := filepath.Dir(opts.TargetPath)
	if !opts.CheckWriteFn(targetDir) {
		return opts.SudoUpdateFn(targetDir, opts.Interactive, latest)
	}

	baseURL := strings.TrimRight(opts.ReleaseBaseFn(latest), "/")
	sumURL := baseURL + "/sha256sums.txt"
	sumResp, err := opts.Fetcher.get(sumURL, 30*time.Second, false)
	if err != nil {
		return false, "", fmt.Errorf("下载校验文件失败：%v", err)
	}
	sumBody, readErr := io.ReadAll(io.LimitReader(sumResp.Body, 1<<20))
	sumResp.Body.Close()
	if sumResp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("下载校验文件失败（HTTP %d）：%s", sumResp.StatusCode, sumURL)
	}
	if readErr != nil {
		return false, "", fmt.Errorf("读取校验文件失败：%v", readErr)
	}
	expectedHash, err := parseSHA256Sums(string(sumBody), opts.AssetName)
	if err != nil {
		return false, "", err
	}

	assetURL := baseURL + "/" + opts.AssetName
	info("正在下载 tsb %s (%s)...", latest, opts.AssetName)
	dlResp, err := opts.Fetcher.get(assetURL, 5*time.Minute, false)
	if err != nil {
		return false, "", fmt.Errorf("下载 tsb 失败：%v", err)
	}
	defer dlResp.Body.Close()
	if dlResp.StatusCode != http.StatusOK {
		return false, "", fmt.Errorf("下载 tsb 失败（HTTP %d）：%s", dlResp.StatusCode, assetURL)
	}

	tmpFile, err := os.CreateTemp(targetDir, ".tsb-update-*")
	if err != nil {
		return false, "", fmt.Errorf("创建临时文件失败：%v", err)
	}
	tmpPath := tmpFile.Name()
	keepTmp := false
	defer func() {
		if !keepTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(tmpFile, hasher), dlResp.Body)
	closeErr := tmpFile.Close()
	if copyErr != nil {
		return false, "", fmt.Errorf("下载 tsb 不完整：%v", copyErr)
	}
	if closeErr != nil {
		return false, "", fmt.Errorf("写入临时文件失败：%v", closeErr)
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actualHash, expectedHash) {
		return false, "", fmt.Errorf("SHA-256 校验失败：期望 %s，实际 %s", expectedHash, actualHash)
	}

	mode := os.FileMode(0755)
	if fi, err := os.Stat(opts.TargetPath); err == nil {
		mode = fi.Mode().Perm() | 0111
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		return false, "", fmt.Errorf("设置执行权限失败：%v", err)
	}
	if runtime.GOOS == "darwin" {
		_ = exec.Command("xattr", "-d", "com.apple.quarantine", tmpPath).Run()
	}

	if err := opts.SmokeTestFn(tmpPath, latest); err != nil {
		return false, "", err
	}
	if err := opts.ReplaceFn(tmpPath, opts.TargetPath); err != nil {
		return false, "", fmt.Errorf("替换 tsb 失败：%v", err)
	}
	keepTmp = true

	ok("tsb 客户端已更新：%s → %s（%s）", opts.CurrentVer, latest, opts.TargetPath)
	return true, latest, nil
}

func updateSelf(_ *State, f *ghFetcher, interactive, force bool) (bool, error) {
	updated, _, err := performSelfUpdate(selfUpdateOptions{
		Fetcher:     f,
		Interactive: interactive,
		Force:       force,
	})
	return updated, err
}
