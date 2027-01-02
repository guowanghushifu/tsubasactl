package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var errNeedRootToStop = errors.New("需要 root/管理员权限停止当前代理")

func runningPID() int {
	b, err := os.ReadFile(pidFile())
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || !pidAlive(pid) {
		_ = os.Remove(pidFile())
		return 0
	}
	return pid
}

func tcpReachable(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func prepareConfig(st *State) (Node, error) {
	n, _ := st.activeNode()
	if n == nil {
		return Node{}, errors.New("还没有任何节点，请先添加 tsubasa:// 链接")
	}
	toml := RenderYamabikoTOML(*n, st.Settings)
	if err := writeFileAtomic(confFile(), []byte(toml), 0600); err != nil {
		return Node{}, fmt.Errorf("写配置失败：%v", err)
	}
	return *n, nil
}

func prepareFakeTCPStart(st *State, node Node, subCmd string) (delegated bool, err error) {
	if !node.NeedsFakeTCP() {
		return false, nil
	}
	if minVer := minFakeTCPCoreVersion(); minVer != "" {
		curVer := coreVersion()
		if curVer != "" && versionLess(curVer, minVer) {
			if isInteractiveTTY() {
				warn("当前 yamabiko 版本 %s 低于 %s Fake-TCP 最低要求 %s", curVer, runtime.GOOS, minVer)
				if confirm("是否现在自动更新官方 yamabiko 核心？", true) {
					if uerr := installCore(st, ""); uerr != nil {
						if node.Transport == "faketcp" {
							return false, fmt.Errorf("更新 yamabiko 失败：%v", uerr)
						}
						warn("更新 yamabiko 失败（%v），将继续以仅 UDP 模式启动", uerr)
						return false, nil
					}
					curVer = coreVersion()
				}
			}
			if curVer != "" && versionLess(curVer, minVer) {
				if node.Transport == "faketcp" {
					return false, fmt.Errorf("当前 yamabiko %s 低于 %s Fake-TCP 最低要求 %s，请先执行 tsb update", curVer, runtime.GOOS, minVer)
				}
				warn("当前 yamabiko %s 低于 %s Fake-TCP 最低要求 %s，将继续以仅 UDP 模式启动", curVer, runtime.GOOS, minVer)
				return false, nil
			}
		}
	}

	ready, canSudo, summary, guide := checkFakeTCPPlatform(coreBinPath())
	if ready {
		return false, nil
	}

	if node.Transport == "faketcp" {
		if canSudo && isInteractiveTTY() {
			warn("Fake-TCP 前置检查：%s", summary)
			if runtime.GOOS == "linux" {
				info("提示：也可一次性授权免 sudo：sudo setcap cap_net_raw,cap_net_admin+ep %s", strconv.Quote(coreBinPath()))
			}
			if confirm("是否现在使用 sudo 提权运行？", true) {
				return true, runWithSudo([]string{subCmd})
			}
			return false, errors.New("已取消提权；" + guide)
		}
		return false, errors.New(guide)
	}

	if canSudo && isInteractiveTTY() {
		warn("Fake-TCP 自动回退前置检查：%s", summary)
		if runtime.GOOS == "linux" {
			info("提示：也可一次性授权免 sudo：sudo setcap cap_net_raw,cap_net_admin+ep %s", strconv.Quote(coreBinPath()))
		}
		if confirm("是否使用 sudo 提权以启用 Fake-TCP 自动回退？（选 n 则仅用 UDP 启动）", true) {
			return true, runWithSudo([]string{subCmd})
		}
		info("将继续以仅 UDP 模式启动（Fake-TCP 回退未启用）")
		return false, nil
	}
	warn("Fake-TCP 未就绪（%s），将继续以仅 UDP 模式启动", summary)
	return false, nil
}

func stopExistingForRestart(subCmd, reason string) (delegated bool, err error) {
	pid := runningPID()
	if pid == 0 {
		return false, nil
	}
	info("%s（PID %d），先停止旧进程再继续", reason, pid)
	if err := stopPID(pid); err != nil {
		if errors.Is(err, errNeedRootToStop) && isInteractiveTTY() && confirm("已有代理正以 root 权限运行，是否使用 sudo 提权重启？", true) {
			return true, runWithSudo([]string{subCmd})
		}
		return false, err
	}
	_ = os.Remove(pidFile())
	return false, nil
}

// 后台启动 yamabiko 核心，并实时诊断握手、流模式和本机代理拦截
func startDaemon(st *State) error {
	active, _ := st.activeNode()
	if active == nil {
		return errors.New("还没有任何节点，请先添加 tsubasa:// 链接")
	}
	if err := ensureCore(st); err != nil {
		return err
	}
	if delegated, err := prepareFakeTCPStart(st, *active, "start"); err != nil || delegated {
		return err
	}
	if delegated, err := stopExistingForRestart("start", "代理已经在运行"); err != nil || delegated {
		return err
	}
	node, err := prepareConfig(st)
	if err != nil {
		return err
	}
	if tcpReachable(st.Settings.ListenAddr) {
		return fmt.Errorf("本地端口 %s 已被其他程序占用，请先在设置里换一个端口", st.Settings.ListenAddr)
	}

	if err := os.MkdirAll(dataDir(), 0700); err != nil {
		return err
	}
	chownToSudoUser(dataDir())
	lf, err := os.OpenFile(logFile(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	chownToSudoUser(logFile())

	cmd := exec.Command(coreBinPath(), "-v", "-config", confFile())
	cmd.Stdout = lf
	cmd.Stderr = lf
	detachCmd(cmd)
	if err := cmd.Start(); err != nil {
		lf.Close()
		return fmt.Errorf("启动 yamabiko 失败：%v", err)
	}
	pid := cmd.Process.Pid
	lf.Close()
	_ = writeFileAtomic(pidFile(), []byte(strconv.Itoa(pid)+"\n"), 0600)

	info("正在连接 %s（%s）...", node.Name, node.Server)
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if !pidAlive(pid) {
			_ = os.Remove(pidFile())
			return fmt.Errorf("yamabiko 启动后退出，请看下面日志：\n%s", tailLog(20))
		}
		if tcpReachable(st.Settings.ListenAddr) {
			logs := readLogText()
			tpLabel := ""
			switch node.EffectiveTransport() {
			case "faketcp":
				tpLabel = "，传输：Fake-TCP"
			case "faketcp-auto":
				tpLabel = "，传输：UDP + Fake-TCP 自动"
			}
			ok("代理已启动（PID %d），本地监听 %s（SOCKS5 + HTTP%s）", pid, st.Settings.ListenAddr, tpLabel)
			if strings.Contains(logs, "the exit takes streams") {
				ok("服务端已开启流模式（the exit takes streams），抗丢包加速生效")
			} else if strings.Contains(logs, "PACKET MODE, NOT STREAMS") {
				warn("服务端未开启 streams 模式，速度会大幅下降，请在服务端配置里加 streams = true")
			}
			return nil
		}
		if hint := diagnoseLog(readLogText(), node); hint != "" {
			_ = stopPID(pid)
			_ = os.Remove(pidFile())
			return errors.New(hint)
		}
		time.Sleep(300 * time.Millisecond)
	}

	// 超时还没监听起来，但不一定是进程死掉，可能是握手一直在重试
	logs := readLogText()
	if hint := diagnoseLog(logs, node); hint != "" {
		_ = stopPID(pid)
		_ = os.Remove(pidFile())
		return errors.New(hint)
	}
	_ = stopPID(pid)
	_ = os.Remove(pidFile())
	var netHint string
	switch node.EffectiveTransport() {
	case "faketcp":
		netHint = "服务器 %s 无响应，请检查 VPS 防火墙/云安全组 TCP 端口、服务端是否开启 Fake-TCP 以及密码/SNI"
	case "faketcp-auto":
		netHint = "服务器 %s 无响应，请检查 VPS 防火墙/云安全组 UDP/TCP 端口或密码"
	default:
		netHint = "服务器 %s 无响应，请检查 VPS 防火墙/云安全组 UDP 端口或密码"
	}
	return fmt.Errorf("12 秒内未能完成握手（"+netHint+"）：\n%s", node.Server, tailLog(12))
}

func stopDaemon() error {
	pid := runningPID()
	if pid == 0 {
		info("代理当前没有运行")
		return nil
	}
	if err := stopPID(pid); err != nil {
		if errors.Is(err, errNeedRootToStop) && isInteractiveTTY() && confirm("代理正以 root 权限运行，是否使用 sudo 提权停止？", true) {
			return runWithSudo([]string{"stop"})
		}
		return err
	}
	_ = os.Remove(pidFile())
	ok("已停止代理（PID %d）", pid)
	return nil
}

func runForeground(st *State) error {
	active, _ := st.activeNode()
	if active == nil {
		return errors.New("还没有任何节点，请先添加 tsubasa:// 链接")
	}
	if err := ensureCore(st); err != nil {
		return err
	}
	if delegated, err := prepareFakeTCPStart(st, *active, "run"); err != nil || delegated {
		return err
	}
	if delegated, err := stopExistingForRestart("run", "检测到后台已有代理在跑"); err != nil || delegated {
		return err
	}
	node, err := prepareConfig(st)
	if err != nil {
		return err
	}
	if tcpReachable(st.Settings.ListenAddr) {
		return fmt.Errorf("本地端口 %s 已被其他程序占用，请先换一个端口", st.Settings.ListenAddr)
	}
	info("前台启动：%s（%s）→ 本地代理 %s，按 Ctrl+C 停止", node.Name, node.Server, st.Settings.ListenAddr)
	cmd := exec.Command(coreBinPath(), "-v", "-config", confFile())
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Start(); err != nil {
		return err
	}
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)
	go func() {
		<-sigCh
		_ = stopPID(cmd.Process.Pid)
	}()
	return cmd.Wait()
}

func readLogText() string {
	b, err := os.ReadFile(logFile())
	if err != nil {
		return ""
	}
	return string(b)
}

func tailLog(n int) string {
	txt := strings.TrimSpace(readLogText())
	if txt == "" {
		return "（暂无日志）"
	}
	lines := strings.Split(txt, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// 根据 yamabiko 日志里的常见根因直接给人话排错建议
func diagnoseLog(logs string, node Node) string {
	low := strings.ToLower(logs)
	switch {
	case strings.Contains(low, "no route to host"):
		return fmt.Sprintf("发往 %s 的流量被本机网络或现有代理（如 Shadowrocket / Clash / v2rayN 的 TUN）拦截。请在现有代理规则里把 %s 设为直连（DIRECT），开 TUN 时还需把 %s/32 加进路由排除地址（route_exclude_address），或先关闭其他代理后再启动", node.Server, node.Host(), node.Host())
	case strings.Contains(low, "windivert") || strings.Contains(low, "needs an administrator"):
		return fmt.Sprintf("Fake-TCP 在 Windows 下需要管理员权限，且必须把 WinDivert.dll 与 WinDivert64.sys 放到核心目录 %s 后以管理员身份运行", filepath.Dir(coreBinPath()))
	case strings.Contains(low, "faketcp:") && (strings.Contains(low, "needs root") || strings.Contains(low, "cap_net_raw") || strings.Contains(low, "operation not permitted") || strings.Contains(low, "permission denied") || strings.Contains(low, "/dev/bpf")):
		if runtime.GOOS == "linux" {
			return fmt.Sprintf("Fake-TCP 需要 root 或 CAP_NET_RAW 权限，请执行 sudo setcap cap_net_raw,cap_net_admin+ep %s 或使用 sudo tsb start", strconv.Quote(coreBinPath()))
		}
		return "Fake-TCP 需要 root 权限（打开 raw socket / BPF 设备），请使用 sudo tsb start 启动"
	case strings.Contains(low, "faketcp") && (strings.Contains(low, "unsupported") || strings.Contains(low, "not supported") || strings.Contains(low, "invalid transport")):
		return "当前安装的 yamabiko 核心版本不支持此平台上的 Fake-TCP，请先执行 tsb update 升级核心"
	case strings.Contains(low, "invalid config:"):
		return "配置校验未通过，请看日志：\n" + tailLog(8)
	case strings.Contains(low, "no protocol version in common"):
		return "客户端与服务端协议版本不匹配，请用菜单「更新 yamabiko 核心」把两端升到同一代版本"
	case strings.Contains(low, "address already in use"):
		return "本地代理端口被占用，请换一个本地端口"
	default:
		return ""
	}
}

// ── 纯标准库 SOCKS5 测活与快捷测速（零外部 curl 依赖，三端通用） ──
func dialSocks5(ctx context.Context, proxyAddr, targetAddr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(targetAddr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("无效目标端口 %q", portStr)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	// 方法协商：无认证
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		conn.Close()
		return nil, err
	}
	var rep [2]byte
	if _, err := io.ReadFull(conn, rep[:]); err != nil {
		conn.Close()
		return nil, err
	}
	if rep[0] != 0x05 || rep[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("SOCKS5 握手失败：%x", rep)
	}
	// CONNECT 请求：域名类型 0x03，走远端 DNS 解析
	if len(host) > 255 {
		conn.Close()
		return nil, errors.New("目标域名过长")
	}
	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00, 0x03, byte(len(host)))
	req = append(req, host...)
	req = binary.BigEndian.AppendUint16(req, uint16(port))
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		conn.Close()
		return nil, err
	}
	if hdr[0] != 0x05 || hdr[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("SOCKS5 连接目标失败（错误码 0x%02x）", hdr[1])
	}
	// 跳过绑定地址与端口
	switch hdr[3] {
	case 0x01:
		_, err = io.CopyN(io.Discard, conn, 4+2)
	case 0x04:
		_, err = io.CopyN(io.Discard, conn, 16+2)
	case 0x03:
		var l [1]byte
		if _, err = io.ReadFull(conn, l[:]); err == nil {
			_, err = io.CopyN(io.Discard, conn, int64(l[0])+2)
		}
	default:
		err = errors.New("未知 SOCKS5 地址类型")
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func socksHTTPClient(proxyAddr string, timeout time.Duration) *http.Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return dialSocks5(ctx, proxyAddr, addr)
		},
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

const cloudflareSpeedTestURL = "https://speed.cloudflare.com/__down?bytes=%d"

type httpStatusError struct {
	StatusCode int
	Status     string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("测速服务返回异常状态：%s", e.Status)
}

func shouldFallbackSpeedTest(err error) bool {
	var stErr *httpStatusError
	if !errors.As(err, &stErr) {
		return false
	}
	return stErr.StatusCode == http.StatusForbidden ||
		stErr.StatusCode == http.StatusTooManyRequests ||
		stErr.StatusCode >= 500
}

// speedTestSpec 描述单线程下载测速计划。
// Cloudflare speed.cloudflare.com/__down 对单次 >= 100 MB 的直接请求会返回 403，
// 因此 100 MB 测速在同一 keep-alive 连接上顺序下载 2 个 50 MB 分片。
type speedTestSpec struct {
	Label    string
	URL      string
	Chunks   int
	Range    string // 可选 HTTP Range，例如 "bytes=0-9999999"
	MaxBytes int64  // 可选读取字节上限（用于 Range 回退 200 场景）
	Timeout  time.Duration
}

func speedTestParams(sizeMB int) (speedTestSpec, error) {
	switch sizeMB {
	case 10:
		return speedTestSpec{
			Label:   "Cloudflare",
			URL:     fmt.Sprintf(cloudflareSpeedTestURL, 10*1_000_000),
			Chunks:  1,
			Timeout: 40 * time.Second,
		}, nil
	case 100:
		return speedTestSpec{
			Label:   "Cloudflare",
			URL:     fmt.Sprintf(cloudflareSpeedTestURL, 50*1_000_000),
			Chunks:  2,
			Timeout: 120 * time.Second,
		}, nil
	default:
		return speedTestSpec{}, fmt.Errorf("不支持的测速大小：%d MB（仅支持 10 或 100）", sizeMB)
	}
}

func vultrFallbackSpec(sizeMB int, loc, colo string) speedTestSpec {
	loc = strings.ToUpper(strings.TrimSpace(loc))
	colo = strings.ToUpper(strings.TrimSpace(colo))

	label := "Vultr 洛杉矶"
	rawURL := "https://lax-ca-us-ping.vultr.com/vultr.com.100MB.bin"

	switch loc {
	case "US", "CA":
		switch colo {
		case "SJC", "SFO", "SMF":
			label = "Vultr 硅谷"
			rawURL = "https://sjo-ca-us-ping.vultr.com/vultr.com.100MB.bin"
		case "EWR", "JFK", "LGA", "IAD", "DCA", "BOS", "PHL", "ATL", "MIA", "ORD", "DTW",
			"YYZ", "YUL", "CLT", "RDU", "BNA", "IND", "CMH", "PIT", "DFW", "IAH", "MSP", "MCI", "STL":
			label = "Vultr 新泽西"
			rawURL = "https://nj-us-ping.vultr.com/vultr.com.100MB.bin"
		default:
			label = "Vultr 洛杉矶"
			rawURL = "https://lax-ca-us-ping.vultr.com/vultr.com.100MB.bin"
		}
	case "JP", "TW", "HK", "MO":
		label = "Vultr 东京"
		rawURL = "https://hnd-jp-ping.vultr.com/vultr.com.100MB.bin"
	case "KR":
		label = "Vultr 首尔"
		rawURL = "https://sel-kor-ping.vultr.com/vultr.com.100MB.bin"
	case "SG", "MY", "TH", "VN", "ID", "PH", "IN":
		label = "Vultr 新加坡"
		rawURL = "https://sgp-ping.vultr.com/vultr.com.100MB.bin"
	case "AU", "NZ":
		label = "Vultr 悉尼"
		rawURL = "https://syd-au-ping.vultr.com/vultr.com.100MB.bin"
	case "GB", "IE":
		label = "Vultr 伦敦"
		rawURL = "https://lon-gb-ping.vultr.com/vultr.com.100MB.bin"
	case "NL", "BE", "LU":
		label = "Vultr 阿姆斯特丹"
		rawURL = "https://ams-nl-ping.vultr.com/vultr.com.100MB.bin"
	case "DE", "FR", "CH", "AT", "IT", "ES", "PT", "PL", "CZ", "SE", "NO", "FI", "DK",
		"RU", "UA", "RO", "BG", "HU", "GR", "TR", "IL", "AE", "ZA":
		label = "Vultr 法兰克福"
		rawURL = "https://fra-de-ping.vultr.com/vultr.com.100MB.bin"
	case "MX", "BR", "AR", "CL", "CO", "PE":
		label = "Vultr 新泽西"
		rawURL = "https://nj-us-ping.vultr.com/vultr.com.100MB.bin"
	}

	spec := speedTestSpec{
		Label:   label,
		URL:     rawURL,
		Chunks:  1,
		Timeout: 120 * time.Second,
	}
	if sizeMB <= 10 {
		spec.Range = "bytes=0-9999999"
		spec.MaxBytes = 10_000_000
		spec.Timeout = 40 * time.Second
	}
	return spec
}

func runSpeedDownload(ctx context.Context, client *http.Client, spec speedTestSpec) (int64, time.Duration, error) {
	st0 := time.Now()
	var total int64
	chunks := spec.Chunks
	if chunks <= 0 {
		chunks = 1
	}
	for i := 0; i < chunks; i++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.URL, nil)
		if err != nil {
			return total, time.Since(st0), fmt.Errorf("构造测速请求失败：%v", err)
		}
		if spec.Range != "" {
			req.Header.Set("Range", spec.Range)
		}
		sresp, err := client.Do(req)
		if err != nil {
			return total, time.Since(st0), fmt.Errorf("测速请求失败：%v", err)
		}
		statusOK := sresp.StatusCode == http.StatusOK || (spec.Range != "" && sresp.StatusCode == http.StatusPartialContent)
		if !statusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(sresp.Body, 4096))
			sresp.Body.Close()
			return total, time.Since(st0), &httpStatusError{StatusCode: sresp.StatusCode, Status: sresp.Status}
		}
		var body io.Reader = sresp.Body
		if spec.MaxBytes > 0 {
			body = io.LimitReader(sresp.Body, spec.MaxBytes)
		}
		n, copyErr := io.Copy(io.Discard, body)
		sresp.Body.Close()
		total += n
		if copyErr != nil {
			return total, time.Since(st0), fmt.Errorf("测速中断：%v", copyErr)
		}
	}
	return total, time.Since(st0), nil
}

func runSpeedWithFallback(client *http.Client, primary, fallback speedTestSpec) (int64, time.Duration, string, error) {
	ctx1, cancel1 := context.WithTimeout(context.Background(), primary.Timeout)
	n, dur, err := runSpeedDownload(ctx1, client, primary)
	cancel1()
	if err == nil {
		return n, dur, primary.Label, nil
	}
	if fallback.URL != "" && shouldFallbackSpeedTest(err) {
		warn("%s 测速受限（%v），自动切换至 %s 重试...", primary.Label, err, fallback.Label)
		ctx2, cancel2 := context.WithTimeout(context.Background(), fallback.Timeout)
		n2, dur2, err2 := runSpeedDownload(ctx2, client, fallback)
		cancel2()
		return n2, dur2, fallback.Label, err2
	}
	return n, dur, primary.Label, err
}

func testProxy(st *State, speedMB int) error {
	if !tcpReachable(st.Settings.ListenAddr) {
		return fmt.Errorf("本地代理 %s 未监听，请先启动代理", st.Settings.ListenAddr)
	}
	client := socksHTTPClient(st.Settings.ListenAddr, 12*time.Second)
	t0 := time.Now()
	resp, err := client.Get("https://1.1.1.1/cdn-cgi/trace")
	if err != nil {
		return fmt.Errorf("连通测试失败：%v", err)
	}
	defer resp.Body.Close()
	ttfb := time.Since(t0)
	kv := map[string]string{}
	sc := bufio.NewScanner(io.LimitReader(resp.Body, 8192))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			kv[k] = v
		}
	}
	ok("代理连通正常！出口 IP：%s   地区：%s (%s)   首包耗时：%d ms",
		kv["ip"], kv["loc"], kv["colo"], ttfb.Milliseconds())

	if speedMB <= 0 {
		return nil
	}
	primary, err := speedTestParams(speedMB)
	if err != nil {
		return err
	}
	fallback := vultrFallbackSpec(speedMB, kv["loc"], kv["colo"])
	if primary.Chunks > 1 {
		info("正在从 Cloudflare 下载 %d MB 测速文件（%d×%d MB 顺序分片）...", speedMB, primary.Chunks, speedMB/primary.Chunks)
	} else {
		info("正在从 Cloudflare 下载 %d MB 测速文件...", speedMB)
	}
	sclient := socksHTTPClient(st.Settings.ListenAddr, 0)
	defer sclient.CloseIdleConnections()
	n, dur, usedLabel, err := runSpeedWithFallback(sclient, primary, fallback)
	if err != nil && n == 0 {
		return err
	}
	if err != nil {
		warn("测速未完整下载（%v），以下按已下载数据计算", err)
	}
	sec := dur.Seconds()
	if sec <= 0 {
		sec = 1e-6
	}
	mbps := float64(n) * 8 / sec / 1e6
	ok("单线程测速（%s）：%.1f Mbps（下载 %.1f MB，耗时 %.1f 秒）", usedLabel, mbps, float64(n)/1e6, dur.Seconds())
	return nil
}

// isUnsafeRemoveDir 防止用户把 TSUBASA_CLI_HOME 设成根目录或主目录导致误删
func isUnsafeRemoveDir(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return true
	}
	abs = filepath.Clean(abs)
	if abs == filepath.Dir(abs) {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if homeAbs, err := filepath.Abs(home); err == nil && abs == filepath.Clean(homeAbs) {
			return true
		}
	}
	return false
}

func currentExePaths() (raw, resolved string) {
	p, err := os.Executable()
	if err != nil {
		return "", ""
	}
	raw = filepath.Clean(p)
	// 只在程序文件本身是符号链接时记录目标，避免 macOS /var -> /private/var 父目录软链重复展示
	if fi, err := os.Lstat(raw); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if realP, err := filepath.EvalSymlinks(raw); err == nil {
			resolved = filepath.Clean(realP)
		}
	}
	return raw, resolved
}

func uninstallClient(yes bool) (bool, error) {
	dir := dataDir()
	rawExe, realExe := currentExePaths()

	hr()
	info("将停止后台 yamabiko 代理并删除以下内容：")
	info("  数据与核心目录：%s", dir)
	if rawExe != "" {
		info("  客户端程序：%s", rawExe)
		if realExe != "" && realExe != rawExe {
			info("  符号链接目标：%s", realExe)
		}
	}
	if !yes && !confirm("确定彻底卸载 tsb？", false) {
		info("已取消卸载")
		return false, nil
	}

	if pid := runningPID(); pid > 0 {
		if err := stopPID(pid); err != nil {
			if errors.Is(err, errNeedRootToStop) {
				return false, fmt.Errorf("代理正以 root 权限运行（PID %d），请使用 sudo tsb uninstall 卸载", pid)
			}
			return false, fmt.Errorf("停止后台代理失败：%v", err)
		}
		_ = os.Remove(pidFile())
		ok("已停止代理（PID %d）", pid)
	}

	if _, err := os.Stat(dir); err == nil {
		if isUnsafeRemoveDir(dir) {
			return false, fmt.Errorf("拒绝删除高危目录 %s，请检查 TSUBASA_CLI_HOME 设置", dir)
		}
		if err := os.RemoveAll(dir); err != nil {
			return false, fmt.Errorf("删除数据目录失败：%v", err)
		}
		ok("已删除数据与核心目录：%s", dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("检查数据目录失败：%v", err)
	}

	if rawExe != "" {
		if err := removeSelfBinary(rawExe); err != nil && !errors.Is(err, os.ErrNotExist) {
			warn("未能删除 %s：%v", rawExe, err)
			if runtime.GOOS == "windows" {
				info("请手动删除：%s", rawExe)
			} else {
				info("如需删除请手动执行：sudo rm -f %s", strconv.Quote(rawExe))
			}
		} else {
			ok("已删除客户端程序：%s", rawExe)
		}
		if realExe != "" && realExe != rawExe {
			if err := removeSelfBinary(realExe); err != nil && !errors.Is(err, os.ErrNotExist) {
				warn("未能删除 %s：%v", realExe, err)
			} else {
				ok("已删除程序本体：%s", realExe)
			}
		}
	}

	ok("tsb 卸载完成")
	return true, nil
}
