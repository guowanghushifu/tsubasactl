package main

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/byJoey/tsubasactl/srvroute"
)

var version = "dev"

func usage() {
	fmt.Printf(`tsb %s：小白友好的 Tsubasa 跨平台命令行客户端（调用官方 yamabiko 核心）
用法：
  tsb                          打开交互管理菜单
  tsb add <链接或订阅URL>       添加 tsubasa:// 节点或导入订阅
  tsb list                     查看已保存的节点
  tsb use <节点名>              切换默认节点
  tsb rm <节点名>               删除节点
  tsb start [节点名]            后台启动代理并检查握手与流模式
  tsb run [节点名]              前台运行并实时看日志（Ctrl+C 停止）
  tsb stop                     停止后台代理
  tsb restart                  重启后台代理
  tsb status                   查看当前状态
  tsb test [--speed [10|100]]  测出口 IP 与延迟（--speed 测速，403 自动切换就近节点）
  tsb setup                    一键配置第三方客户端（sing-box / Clash / v2rayN）
  tsb setup <客户端> new [路径]     路径 1：零配置生成完整可用配置
  tsb setup <客户端> patch [路径]   路径 2：备份并无损修改已有配置
  tsb guide                    打印 v2rayN / Clash Verge 分流与防回环配置
  tsb log                      查看最近运行日志
  tsb update [all|self|core]   检查并更新 tsb 客户端与 yamabiko 核心（默认 all，加 -f 强制重装）
  tsb uninstall [-y]           彻底卸载客户端、核心与配置
  tsb version                  显示版本

环境变量：
  TSUBASA_CLI_HOME             自定义数据与核心存放目录（默认 ~/.tsubasa-cli）
  TSUBASA_GH_PROXY             设为 1 开启 GitHub 下载加速（https://v4.gh-proxy.org）
`, version)
}

func ghProxyStatusText(st *State) string {
	if envVal, set := parseEnvBool(os.Getenv("TSUBASA_GH_PROXY")); set {
		if envVal {
			return fmt.Sprintf("开（%s，由环境变量启用）", ghProxyBase)
		}
		return "关（由环境变量禁用）"
	}
	if st != nil && st.Settings.GitHubProxy {
		return fmt.Sprintf("开（%s）", ghProxyBase)
	}
	return "关"
}

func statusLine(st *State) {
	ver := coreVersion()
	if ver == "" {
		ver = "未下载（启动时自动下载）"
	}
	pid := runningPID()
	stateStr := "未运行"
	if pid > 0 {
		if tcpReachable(st.Settings.ListenAddr) {
			stateStr = fmt.Sprintf("运行中 (PID %d，监听 %s)", pid, st.Settings.ListenAddr)
		} else {
			stateStr = fmt.Sprintf("连接中 (PID %d)", pid)
		}
	}
	fmt.Printf("  yamabiko 核心: %s\n", ver)
	fmt.Printf("  运行状态: %s\n", stateStr)
	n, _ := st.activeNode()
	if n != nil {
		fmt.Printf("  当前节点: %s  (%s)\n", n.Name, n.Summary())
	} else {
		fmt.Printf("  当前节点: 未添加\n")
	}
	fecStr := "开"
	if !st.Settings.FEC {
		fecStr = "关"
	}
	hopStr := st.Settings.Hop
	if hopStr == "" {
		hopStr = "关"
	} else if n != nil && n.EffectiveTransport() == "faketcp" {
		hopStr = "仅 UDP 生效"
	}
	fmt.Printf("  代理端口: %s   并发路径: %d   定时换端口: %s   FEC: %s\n",
		st.Settings.ListenAddr, st.Settings.Paths, hopStr, fecStr)
	fmt.Printf("  GitHub 加速: %s\n", ghProxyStatusText(st))
	if n != nil && n.NeedsFakeTCP() {
		printFakeTCPStatus(ver)
	}
}

func printFakeTCPStatus(ver string) {
	if minVer := minFakeTCPCoreVersion(); minVer != "" && ver != "" && versionLess(ver, minVer) {
		fmt.Printf("  Fake-TCP 环境: ! yamabiko %s 过旧（%s 需 >= %s，请执行 tsb update）\n", ver, runtime.GOOS, minVer)
		return
	}
	ready, _, summary, _ := checkFakeTCPPlatform(coreBinPath())
	if ready {
		fmt.Printf("  Fake-TCP 环境: ✓ %s\n", summary)
	} else {
		fmt.Printf("  Fake-TCP 环境: ! %s\n", summary)
	}
}

func warnLinuxSetcapIfNeeded(st *State) {
	if runtime.GOOS != "linux" || os.Geteuid() == 0 {
		return
	}
	for _, n := range st.Nodes {
		if n.NeedsFakeTCP() {
			warn("已替换 yamabiko 二进制，Linux 若之前配置过免 sudo 的 setcap 权限，请重新执行：")
			info("  sudo setcap cap_net_raw,cap_net_admin+ep %s", strconv.Quote(coreBinPath()))
			return
		}
	}
}

func addInput(st *State, raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("输入为空")
	}
	var nodes []Node
	var err error
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		info("正在拉取订阅...")
		nodes, err = FetchSubscription(raw)
	} else {
		nodes, err = ParseLinks(raw)
	}
	if err != nil {
		return err
	}
	for _, n := range nodes {
		st.upsertNode(n)
		ok("已保存节点：%s  %s", n.Name, n.Summary())
	}
	if len(nodes) == 1 {
		st.Active = nodes[0].Name
	}
	return st.save()
}

func menuAddNode(st *State) {
	hr()
	info("直接粘贴 tsubasa:// 分享链接，或者 https:// 订阅地址（回车取消）")
	raw := ask("链接或订阅", "")
	if raw == "" {
		return
	}
	wasEmpty := len(st.Nodes) == 0
	if err := addInput(st, raw); err != nil {
		fail("添加失败：%v", err)
		return
	}
	if wasEmpty || confirm("现在就启动或重启代理使用这个节点？", true) {
		if err := startDaemon(st); err != nil {
			fail("%v", err)
		} else {
			printGuide(st)
		}
	}
}

func menuManageNodes(st *State) {
	if len(st.Nodes) == 0 {
		warn("还没有节点，先选 1 添加一个")
		return
	}
	hr()
	var items []string
	for _, n := range st.Nodes {
		mark := "  "
		if n.Name == st.Active {
			mark = "* "
		}
		items = append(items, fmt.Sprintf("%s%s  (%s)", mark, n.Name, n.Summary()))
	}
	idx := choose(items, 1)
	if idx < 0 {
		return
	}
	chosen := st.Nodes[idx]
	act := choose([]string{"切换到这个节点", "删除这个节点"}, 1)
	switch act {
	case 0:
		st.Active = chosen.Name
		if err := st.save(); err != nil {
			fail("保存失败：%v", err)
			return
		}
		ok("已切换默认节点为：%s", chosen.Name)
		if runningPID() > 0 {
			if err := startDaemon(st); err != nil {
				fail("%v", err)
			}
		}
	case 1:
		if !confirm("确定删除节点 "+chosen.Name+"？", false) {
			return
		}
		st.Nodes = append(st.Nodes[:idx], st.Nodes[idx+1:]...)
		if st.Active == chosen.Name {
			st.Active = ""
			if len(st.Nodes) > 0 {
				st.Active = st.Nodes[0].Name
			}
		}
		_ = st.save()
		ok("已删除节点：%s", chosen.Name)
		if len(st.Nodes) == 0 && runningPID() > 0 {
			if err := stopDaemon(); err != nil {
				fail("%v", err)
			}
		}
	}
}

func menuSettings(st *State) {
	for {
		hr()
		ghStr := "关"
		if st.Settings.GitHubProxy {
			ghStr = "开"
		}
		info("当前设置：监听 %s  |  paths=%d  |  hop=%s  |  FEC=%v  |  GitHub加速=%s",
			st.Settings.ListenAddr, st.Settings.Paths, st.Settings.Hop, st.Settings.FEC, ghStr)
		i := choose([]string{
			fmt.Sprintf("修改本地代理端口（默认 %s）", defaultListenAddr),
			fmt.Sprintf("修改并发路径数 paths（默认 %d，省流量可改为 1-2，范围 1-16）", defaultPaths),
			"修改定期换源端口间隔 hop（默认 10m，填 0 关闭）",
			"开关 FEC 前向纠错（默认开）",
			fmt.Sprintf("开关 GitHub 下载加速（%s，默认关）", ghProxyBase),
		}, 1)
		needsRestart := true
		switch i {
		case -1:
			return
		case 0:
			_, oldPortStr, _ := net.SplitHostPort(st.Settings.ListenAddr)
			oldPort, _ := strconv.Atoi(oldPortStr)
			if oldPort <= 0 {
				oldPort = defaultListenPort
			}
			p := askInt("本地代理监听端口", oldPort, 1, 65535)
			lan := confirm("允许局域网其他设备连接（0.0.0.0）？默认仅本机", false)
			host := "127.0.0.1"
			if lan {
				host = "0.0.0.0"
			}
			st.Settings.ListenAddr = net.JoinHostPort(host, strconv.Itoa(p))
		case 1:
			st.Settings.Paths = askInt("并发路径数 paths", st.Settings.Paths, 1, 16)
		case 2:
			if n, _ := st.activeNode(); n != nil && n.EffectiveTransport() == "faketcp" {
				info("提示：当前节点使用 Fake-TCP，定时换端口 hop 仅对 UDP 节点生效")
			}
			v := ask("定期换源端口间隔（例如 10m、30m，填 0 关闭）", st.Settings.Hop)
			if v == "0" || strings.EqualFold(v, "off") {
				st.Settings.Hop = ""
			} else {
				st.Settings.Hop = v
			}
		case 3:
			st.Settings.FEC = !st.Settings.FEC
		case 4:
			st.Settings.GitHubProxy = !st.Settings.GitHubProxy
			needsRestart = false
		}
		if err := st.save(); err != nil {
			fail("保存失败：%v", err)
			continue
		}
		ok("设置已保存")
		if i == 4 {
			if _, set := parseEnvBool(os.Getenv("TSUBASA_GH_PROXY")); set {
				warn("注意：当前环境变量 TSUBASA_GH_PROXY 已设置，会优先覆盖本地开关")
			}
		}
		if needsRestart && runningPID() > 0 && confirm("现在重启代理让新设置生效？", true) {
			if err := startDaemon(st); err != nil {
				fail("%v", err)
			}
		}
	}
}

func printGuide(st *State) {
	host, port, err := net.SplitHostPort(st.Settings.ListenAddr)
	if err != nil {
		host, port = "127.0.0.1", strconv.Itoa(defaultListenPort)
	}
	if host == "0.0.0.0" || host == "" {
		host = "127.0.0.1"
	}
	srvIP := "<你的Tsubasa服务器IP>"
	nodeLabel := "Tsubasa"
	if n, _ := st.activeNode(); n != nil {
		srvIP = n.Host()
		nodeLabel = n.Name
	}
	hr()
	fmt.Printf(`接进 v2rayN（推荐做分流；跑满速优先用系统代理）：
  1. 顶部「设置 → 路由设置」里编辑当前规则集，新增一条并拖到最顶部：
     出站标签选 direct，IP 填 %s   （防止回环）
  2. 如果开启了「启用 Tun」，务必在「设置 → Tun 模式设置」里补两项，否则高频 UDP / Fake-TCP 流量会绕进虚拟网卡，把速度卡在 300M 左右并拉高 CPU 和丢包：
     - 路由排除地址（route_exclude_address）添加：%s/32
     - 协议栈（stack）选 system，不要用 gvisor
  3. 顶部「服务器 → 添加 Socks 服务器」：
     别名：%s    地址：%s    端口：%s    用户名密码留空
  4. 选中该节点，路由保持「绕过大陆」或规则模式，启用系统代理或 Tun。

接进 Clash Verge / mihomo（配置片段）：
  tun:
    enable: true
    stack: system
    route-exclude-address:
      - %s/32
  proxies:
    - name: %s
      type: socks5
      server: %s
      port: %s
      udp: true
  rules:
    - IP-CIDR,%s/32,DIRECT,no-resolve

客户端数据目录：%s
`, srvIP, srvIP, nodeLabel, host, port, srvIP, strconv.Quote(nodeLabel), host, port, srvIP, dataDir())
	hr()
}

func menuChooseSpeedMB() int {
	i := choose([]string{
		"仅测出口 IP 与首包延迟（不测速）",
		"顺带 10 MB 单线程下载测速（Cloudflare / 403 自动切换）",
		"顺带 100 MB 单线程下载测速（Cloudflare / 403 自动切换）",
	}, 1)
	switch i {
	case 0:
		return 0
	case 1:
		return 10
	case 2:
		return 100
	default:
		return -1
	}
}

func menu(st *State) {
	for {
		fmt.Println()
		fmt.Printf("═══════════════ tsb %s ═══════════════\n", version)
		statusLine(st)
		fmt.Print(`────────────────────────────────────────────
  1. 添加节点（粘贴 tsubasa:// 链接或订阅）
  2. 切换 / 删除节点
  3. 启动代理（后台运行）
  4. 停止 / 重启代理
  5. 测出口与下载测速
  6. 一键配置第三方客户端（sing-box / Clash / v2rayN）
  7. 查看接入文字指引
  8. 修改设置（端口 / 路径数 / hop / FEC / GitHub 加速）
  9. 查看运行日志
 10. 更新（tsb 客户端 / yamabiko 核心）
 11. 卸载客户端（清理核心与配置）
  0. 退出
`)
		switch ask("请选择", "") {
		case "1":
			menuAddNode(st)
		case "2":
			menuManageNodes(st)
		case "3":
			if err := startDaemon(st); err != nil {
				fail("%v", err)
			}
		case "4":
			i := choose([]string{"重启代理", "停止代理", "前台运行（实时看日志，Ctrl+C 停止）"}, 1)
			switch i {
			case 0:
				if err := startDaemon(st); err != nil {
					fail("%v", err)
				}
			case 1:
				if err := stopDaemon(); err != nil {
					fail("%v", err)
				}
			case 2:
				if err := runForeground(st); err != nil {
					warn("前台运行结束：%v", err)
				}
			}
		case "5":
			speedMB := menuChooseSpeedMB()
			if speedMB < 0 {
				continue
			}
			if err := testProxy(st, speedMB); err != nil {
				fail("%v", err)
			}
		case "6":
			menuSetupThirdParty(st)
		case "7":
			printGuide(st)
		case "8":
			menuSettings(st)
			continue
		case "9":
			hr()
			fmt.Println(tailLog(40))
			hr()
		case "10":
			exeBefore, _ := resolveSelfUpdateTarget()
			updatedSelf := false
			var updateErr error
			backToMain := false
			for {
				curCore := coreVersion()
				if curCore == "" {
					curCore = "未安装"
				}
				ghState := "关"
				if effectiveGitHubProxy(st) {
					ghState = "开"
				}
				i := choose([]string{
					"全部检查并更新（tsb + yamabiko）",
					fmt.Sprintf("仅更新 tsb 客户端（当前 %s）", version),
					fmt.Sprintf("仅更新官方 yamabiko 核心（当前 %s）", curCore),
					fmt.Sprintf("开关 GitHub 下载加速（当前：%s，%s）", ghState, ghProxyBase),
				}, 1)
				if i < 0 {
					backToMain = true
					break
				}
				if i == 3 {
					st.Settings.GitHubProxy = !st.Settings.GitHubProxy
					if err := st.save(); err != nil {
						fail("保存失败：%v", err)
					} else {
						stateLabel := "关闭"
						if st.Settings.GitHubProxy {
							stateLabel = "开启（" + ghProxyBase + "）"
						}
						ok("已%s GitHub 下载加速", stateLabel)
						if _, set := parseEnvBool(os.Getenv("TSUBASA_GH_PROXY")); set {
							warn("注意：当前环境变量 TSUBASA_GH_PROXY 已设置，会优先覆盖本地开关")
						}
					}
					continue
				}
				target := []string{"all", "self", "core"}[i]
				updatedSelf, updateErr = runUpdate(st, target, true, false)
				if updateErr != nil {
					fail("%v", updateErr)
				}
				break
			}
			if backToMain {
				continue
			}
			if updatedSelf {
				if canReexecSelf() {
					if updateErr != nil {
						pause()
					}
					info("tsb 已更新，正在重新加载新版本...")
					if rerr := reexecSelf(exeBefore); rerr != nil {
						warn("自动重新加载失败（%v），请手动重新运行 tsb", rerr)
						return
					}
				} else {
					info("tsb 已更新，请重新运行 tsb 以使用新版本")
					return
				}
			}
		case "11":
			done, err := uninstallClient(false)
			if err != nil {
				fail("卸载失败：%v", err)
			} else if done {
				return
			}
		case "0", "q":
			return
		default:
			continue
		}
		pause()
	}
}

func parseSpeedSizeMB(raw string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if strings.HasSuffix(s, "mb") {
		s = strings.TrimSuffix(s, "mb")
	} else if strings.HasSuffix(s, "m") {
		s = strings.TrimSuffix(s, "m")
	}
	switch s {
	case "10":
		return 10, nil
	case "100":
		return 100, nil
	default:
		return 0, fmt.Errorf("测速大小仅支持 10 或 100（MB），例如：tsb test --speed 100")
	}
}

func parseTestSpeedArgs(args []string) (int, error) {
	if len(args) == 0 {
		return 0, nil
	}
	a0 := args[0]
	switch {
	case a0 == "--speed" || a0 == "-s":
		if len(args) == 1 {
			return 10, nil
		}
		if len(args) == 2 {
			return parseSpeedSizeMB(args[1])
		}
		return 0, fmt.Errorf("用法：tsb test [--speed [10|100]]")
	case strings.HasPrefix(a0, "--speed="):
		if len(args) != 1 {
			return 0, fmt.Errorf("用法：tsb test [--speed [10|100]]")
		}
		return parseSpeedSizeMB(strings.TrimPrefix(a0, "--speed="))
	case strings.HasPrefix(a0, "-s="):
		if len(args) != 1 {
			return 0, fmt.Errorf("用法：tsb test [--speed [10|100]]")
		}
		return parseSpeedSizeMB(strings.TrimPrefix(a0, "-s="))
	default:
		return 0, fmt.Errorf("用法：tsb test [--speed [10|100]]")
	}
}

func parseUpdateArgs(args []string) (target string, force bool, err error) {
	for _, a := range args {
		switch a {
		case "-f", "--force":
			force = true
		case "all", "self", "tsb", "client", "core", "yamabiko":
			if target != "" {
				return "", false, fmt.Errorf("用法：tsb update [all|self|core] [--force]")
			}
			switch a {
			case "all":
				target = "all"
			case "self", "tsb", "client":
				target = "self"
			case "core", "yamabiko":
				target = "core"
			}
		default:
			return "", false, fmt.Errorf("用法：tsb update [all|self|core] [--force]")
		}
	}
	if target == "" {
		target = "all"
	}
	return target, force, nil
}

func updateYamabikoCore(st *State, f *ghFetcher, interactive, force bool) error {
	if f == nil {
		f = newGHFetcher(st)
	}
	info("正在查询官方 yamabiko 最新版本...")
	cur := coreVersion()
	latest := f.latestTag(yamabikoRepo)
	if latest == "" {
		return fmt.Errorf("拿不到 yamabiko 最新版本号，请检查网络")
	}
	if cur == latest && !force {
		if interactive {
			if !confirm("yamabiko 已经是最新 "+cur+"，还要重装？", false) {
				return nil
			}
		} else {
			ok("yamabiko 已经是最新版本：%s", cur)
			return nil
		}
	}
	wasUp := runningPID() > 0
	if wasUp {
		if err := stopDaemon(); err != nil {
			return err
		}
	}
	if err := installCoreWithFetcher(f, latest); err != nil {
		return err
	}
	warnLinuxSetcapIfNeeded(st)
	if wasUp {
		if err := startDaemon(st); err != nil {
			return fmt.Errorf("重启失败：%v", err)
		}
	}
	return nil
}

func runUpdate(st *State, target string, interactive, force bool) (bool, error) {
	f := newGHFetcher(st)
	switch target {
	case "self":
		return updateSelf(st, f, interactive, force)
	case "core":
		return false, updateYamabikoCore(st, f, interactive, force)
	case "all":
		updatedSelf, errSelf := updateSelf(st, f, interactive, force)
		errCore := updateYamabikoCore(st, f, interactive, force)
		switch {
		case errSelf != nil && errCore != nil:
			return updatedSelf, fmt.Errorf("更新 tsb 失败：%v；更新 yamabiko 失败：%v", errSelf, errCore)
		case errSelf != nil:
			return updatedSelf, fmt.Errorf("更新 tsb 失败：%v", errSelf)
		case errCore != nil:
			return updatedSelf, fmt.Errorf("更新 yamabiko 失败：%v", errCore)
		default:
			return updatedSelf, nil
		}
	default:
		return false, fmt.Errorf("不支持的更新目标 %q", target)
	}
}

func selectByName(st *State, name string) error {
	for _, n := range st.Nodes {
		if n.Name == name {
			st.Active = n.Name
			return st.save()
		}
	}
	return fmt.Errorf("找不到名为 %q 的节点", name)
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 {
		switch args[0] {
		case "server-route":
			os.Exit(srvroute.Main(args[1:]))
		case "-h", "--help", "help":
			usage()
			return
		case "-v", "--version", "version":
			fmt.Println("tsb", version)
			return
		}
	}

	cleanupOldSelfBinary()
	st := loadState()
	if len(args) == 0 {
		menu(st)
		return
	}

	switch args[0] {
	case "add":
		if len(args) < 2 {
			fail("用法：tsb add '<tsubasa://链接或订阅URL>'")
			os.Exit(1)
		}
		if err := addInput(st, strings.Join(args[1:], "\n")); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
	case "list", "ls":
		if len(st.Nodes) == 0 {
			info("还没有任何节点")
			return
		}
		for _, n := range st.Nodes {
			mark := "  "
			if n.Name == st.Active {
				mark = "* "
			}
			fmt.Printf("%s%-24s %s\n", mark, n.Name, n.Summary())
		}
	case "use":
		if len(args) < 2 {
			fail("用法：tsb use <节点名>")
			os.Exit(1)
		}
		if err := selectByName(st, args[1]); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
		ok("默认节点已切换为：%s", args[1])
	case "rm", "remove":
		if len(args) < 2 {
			fail("用法：tsb rm <节点名>")
			os.Exit(1)
		}
		found := false
		for i, n := range st.Nodes {
			if n.Name == args[1] {
				st.Nodes = append(st.Nodes[:i], st.Nodes[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			fail("找不到节点 %q", args[1])
			os.Exit(1)
		}
		if st.Active == args[1] {
			st.Active = ""
			if len(st.Nodes) > 0 {
				st.Active = st.Nodes[0].Name
			}
		}
		_ = st.save()
		ok("已删除节点：%s", args[1])
	case "start", "restart":
		if len(args) >= 2 {
			if err := selectByName(st, args[1]); err != nil {
				fail("%v", err)
				os.Exit(1)
			}
		}
		if err := startDaemon(st); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
	case "run":
		if len(args) >= 2 {
			if err := selectByName(st, args[1]); err != nil {
				fail("%v", err)
				os.Exit(1)
			}
		}
		if err := runForeground(st); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
	case "stop":
		if err := stopDaemon(); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
	case "status":
		statusLine(st)
	case "test":
		speedMB, err := parseTestSpeedArgs(args[1:])
		if err != nil {
			fail("%v", err)
			os.Exit(1)
		}
		if err := testProxy(st, speedMB); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
	case "setup":
		if err := runSetupCLI(st, args[1:]); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
	case "guide":
		printGuide(st)
	case "log":
		fmt.Println(tailLog(60))
	case "update":
		target, force, err := parseUpdateArgs(args[1:])
		if err != nil {
			fail("%v", err)
			os.Exit(1)
		}
		if _, err := runUpdate(st, target, false, force); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
	case "self-update":
		force := false
		for _, a := range args[1:] {
			if a == "-f" || a == "--force" {
				force = true
			} else {
				fail("用法：tsb self-update [--force]")
				os.Exit(1)
			}
		}
		if _, err := runUpdate(st, "self", false, force); err != nil {
			fail("%v", err)
			os.Exit(1)
		}
	case "uninstall":
		yes := len(args) >= 2 && (args[1] == "-y" || args[1] == "--yes")
		if _, err := uninstallClient(yes); err != nil {
			fail("卸载失败：%v", err)
			os.Exit(1)
		}
	default:
		usage()
		os.Exit(1)
	}
}
