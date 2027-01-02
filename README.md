# tsubasactl

[Tsubasa](https://github.com/AFK-in-RL/tsubasa) 的服务端一键脚本与跨平台命令行客户端：

- `server.sh`：Linux VPS 服务端安装与管理脚本，支持纯 `udp`、`faketcp`（Fake-TCP）及 `auto`（UDP + Fake-TCP 双模），不依赖域名和 Cloudflare
- `tsb`：Go 写的跨平台 CLI 客户端，支持直接导入 `tsubasa://` 链接，自动托管官方 `yamabiko` 核心并在本地提供 SOCKS5 和 HTTP 混合代理

## 服务端安装

要求 Linux VPS、root 登录且宿主机开启 `/dev/net/tun`，支持 amd64 和 arm64。已在 Debian 和 Ubuntu 实测，脚本也适配 CentOS、Alma、Rocky 和 Alpine，详情见下方实测范围。

```sh
curl -fsSL https://raw.githubusercontent.com/guowanghushifu/tsubasactl/refs/heads/main/server.sh | sh -s -- install
```

Alpine 默认没有 curl，换成 wget：

```sh
wget -qO- https://raw.githubusercontent.com/guowanghushifu/tsubasactl/refs/heads/main/server.sh | sh -s -- install
```

装完后会输出 `tsubasa://` 分享链接以及 `yamabiko.toml` 的代理模式和全局 TUN 模式两套配置模板，一并存放在权限为 `0600` 的 `/etc/tsubasa/client.txt`。同时脚本会安装或更新到 `/usr/local/bin/tsb`（可通过 `TSUBASA_SCRIPT_URL` 指定自定义脚本地址，默认优先 Releases 并在版本号落后时回退 `main` 分支），平时直接敲命令管理：

```sh
tsb                        # 打开管理菜单
tsb info                   # 重新查看分享链接和客户端配置
tsb port                   # 修改端口或切换单多端口模式
tsb transport udp|faketcp|auto  # 一键切换传输模式（纯 UDP / Fake-TCP / 双模）
tsb mode                   # 切换伪装模式、出口限速与尾包修复
tsb tail-repair on|off     # 一键开关尾包修复（关闭可省近两成中小包流量）
tsb route                  # 服务端出站分流（WARP / 落地代理 / 规则 / 开关）
tsb route on|off           # 一键开启 / 关闭服务端分流（关闭即零开销）
tsb reset                  # 重置密码
tsb update                 # 更新 tsubasa-tun、管理脚本与分流组件
tsb log                    # 查看日志
tsb uninstall              # 彻底卸载并清理防火墙与分流规则
```

非交互安装需要把环境变量写在管道右侧 `sh` 前面。`TSUBASA_TRANSPORT` 可选 `udp`、`faketcp` 或 `auto`（UDP + Fake-TCP 双模），`TSUBASA_LOOK` 可选 `quic`、`tls` 或 `obfs`（`faketcp` 下会自动匹配 `tls`），`TSUBASA_MODE` 可选 `direct` 或 `mapped`，`TSUBASA_TAIL_REPAIR` 填 `0` 可关闭尾包修复省流量：

```sh
# 默认 UDP + QUIC 偷站
curl -fsSL https://raw.githubusercontent.com/guowanghushifu/tsubasactl/refs/heads/main/server.sh | \
  TSUBASA_TRANSPORT=udp TSUBASA_LOOK=quic TSUBASA_PORT=25000 TSUBASA_MODE=direct sh -s -- install

# Fake-TCP + TLS 偷站（或 TSUBASA_TRANSPORT=auto 开启双模）
curl -fsSL https://raw.githubusercontent.com/guowanghushifu/tsubasactl/refs/heads/main/server.sh | \
  TSUBASA_TRANSPORT=faketcp TSUBASA_LOOK=tls TSUBASA_PORT=443 TSUBASA_MODE=direct sh -s -- install
```

### 服务端出站分流与尾包修复开关

- **尾包修复开关（`tsb tail-repair off` / `on`）**：`tsubasa-tun 312.25+` 默认开启 `tail-repair` 给短突发末尾预发修复包换更低尾延迟；小流量 VPS 执行 `tsb tail-repair off` 可一键关闭，实测能省下近两成中小包冗余流量
- **服务端出站分流（`tsb route`）**：不开启分流时不下载额外组件、不跑任何常驻进程、不写一条规则，零开销；开启后按需拉取独立 `sing-box` 与 MetaCubeX `.srs` 规则集，通过 `tsubasa-tun` 专属系统组透明接管出站 TCP，支持一键注册免费 Cloudflare WARP、粘贴导入 14 种代理链接（`vless`/`vmess`/`trojan`/`ss`/`hysteria2`/`tuic`/`anytls`/`wireguard`/`socks5`/`http`、`IP:端口:用户:密码` 及 JSON）以及 AI、Google、流媒体等常用分流预设
- **一键关闭分流（`tsb route off`）**：立即清空全部 `TSUBASA_ROUTE` 防火墙转发规则并停掉独立 `tsubasa-route` 服务，保留已配好的 WARP、落地和规则配置，随时可 `tsb route on` 重新开启

```sh
tsb route warp                          # 一键注册免费 Cloudflare WARP
tsb route rule preset ai warp           # 把 AI 相关域名分流到 WARP
tsb route on                            # 开启服务端分流
tsb route off                           # 关闭服务端分流（清规则停服务，保留配置）
```

### 安装脚本会做什么

- 生成 `/etc/tsubasa/exit.toml`，写入 `transport`（`udp` / `faketcp` / `auto`）并开启 `streams`、`fec`、`gateway` 和 `multi`
- 默认开启偷站伪装（`udp`/`auto` 为 `look = "quic"`，`faketcp` 为 `look = "tls"`），从内置的 6 个非 Cloudflare HTTP/3 目标站中随机挑一个做回落（也可填 `auto` 由客户端自动选站）；链路 MTU 偏小或不希望依赖外部回落站时可切回 `obfs`
- 独享公网且端口大于等于 `1024` 时自动监听连续 8 个端口（按传输模式检查 UDP / TCP 占用），客户端填首端口即可多路选优；小于 `1024` 的端口或 NAT 映射端口自动走单端口，避免占用相邻系统端口
- 自动避开宿主机已占用的 `10.9.x.1/24` 网段
- 自动在 `ufw`、`firewalld` 或 `iptables` 中按传输模式放行所需 UDP / TCP 端口；云厂商后台安全组仍需手动放行安装完成时显示的全部对应端口（`faketcp` 需放行 TCP，`auto` 需同时放行 UDP 与 TCP）

## 客户端安装与使用

### macOS 与 Linux

```sh
curl -fsSL https://github.com/guowanghushifu/tsubasactl/releases/latest/download/install.sh | sh
```

国内网络直连 GitHub 较慢或不通时，可使用 GitHub 下载加速（安装脚本与二进制下载链接前均加上 `https://v4.gh-proxy.org/`，并在右侧传入 `TSUBASA_GH_PROXY=1`）：

```sh
curl -fsSL https://v4.gh-proxy.org/https://github.com/guowanghushifu/tsubasactl/releases/latest/download/install.sh | TSUBASA_GH_PROXY=1 sh
```

`TSUBASA_GH_PROXY=1` 会让 `install.sh` 优先走 `https://v4.gh-proxy.org` 下载 `tsb` 二进制（失败时自动回退直连），并自动传递给安装后启动的首次 `tsb` 会话。如需长期开启，可在 `tsb` 菜单「`8. 修改设置`」或「`10. 更新`」中打开 **GitHub 下载加速**，之后 `tsb` 自更新与 `yamabiko` 核心首次下载/更新都会优先走加速节点（失败自动回退直连）；也支持命令行临时启用：`TSUBASA_GH_PROXY=1 tsb update`。

脚本按系统架构从 Releases 下载 `tsb`，不需要 root，依次尝试装进 `/opt/homebrew/bin` 或 `/usr/local/bin`，均不可写时落到 `~/.local/bin` 并在不在 `PATH` 时给出提示。升级 `tsb` 本身可直接执行 `tsb update`（或在菜单选 10），也可重跑这条命令。

### Windows

到 [Releases](https://github.com/guowanghushifu/tsubasactl/releases/latest) 下载 `tsb-windows-amd64.exe`（加速直链：`https://v4.gh-proxy.org/https://github.com/guowanghushifu/tsubasactl/releases/latest/download/tsb-windows-amd64.exe`），可改名为 `tsb.exe` 后在 PowerShell 里运行。Windows 版本目前属于实验性构建，暂未在真机完成实测。

### 常用命令

```sh
tsb                          # 打开交互菜单
tsb add 'tsubasa://...'      # 添加单条链接或 base64/多行订阅地址
tsb start                    # 后台启动，默认监听 127.0.0.1:5678 混合代理
tsb test --speed             # 测出口 IP、首包延迟与单线程下载（支持 --speed 100，403 自动切换就近节点）
tsb setup                    # 一键配置第三方客户端（sing-box / Clash / v2rayN）
tsb guide                    # 打印带当前节点 IP 的 v2rayN 和 Clash 文字配置
tsb stop                     # 停止后台代理
tsb update                   # 检查并更新 tsb 客户端与官方 yamabiko 核心（支持 all / self / core）
tsb uninstall                # 彻底卸载客户端、核心与配置
```

首次启动会自动拉取对应系统的官方 `yamabiko` 二进制。节点、日志、配置和核心都放在用户主目录下的 `.tsubasa-cli`，可通过环境变量 `TSUBASA_CLI_HOME` 修改；临时开启或关闭 GitHub 下载加速可通过环境变量 `TSUBASA_GH_PROXY=1` / `0` 控制。

### Fake-TCP 模式说明

客户端已支持 `transport=faketcp`（如 `tsubasa://...@ip:port?transport=faketcp&look=tls&sni=www.fastly.com&hello=browser`）与 `transport=faketcp-auto` 链接（同时兼容 `313.33+` 不带 `sni` 的自动选站链接）。因为 Fake-TCP 需要构造原始 TCP 报文或加载抓包驱动，各系统要求如下：

- **macOS**：要求官方 `yamabiko >= 313.70` 且以 `root` 权限运行；普通用户执行 `tsb start` 会在交互终端下询问并自动通过 `sudo` 提权启动（仍读写当前用户的 `~/.tsubasa-cli`）。
- **Linux**：要求官方 `yamabiko >= 312.25`，需要 `root` 权限（`tsb start` 支持交互自动询问 `sudo`）或给核心授权免 `sudo` 运行：
  ```sh
  sudo setcap cap_net_raw,cap_net_admin+ep ~/.tsubasa-cli/bin/yamabiko
  ```
- **Windows（仅 `amd64`）**：要求官方 `yamabiko >= 312.25`，需从官网下载 WHQL 签名的 `WinDivert 2.2+`，将 `WinDivert.dll` 与 `WinDivert64.sys` 放进 `%USERPROFILE%\.tsubasa-cli\bin\`（与 `yamabiko.exe` 同级），并以管理员身份运行终端后再执行 `tsb start`（注意可能与部分内核级游戏反作弊驱动冲突）。

## 一键配置第三方客户端（sing-box / Clash / v2rayN）

`tsb` 只在本地 `127.0.0.1:5678` 提供 SOCKS5 和 HTTP 混合代理，本身不做分流。现在可以直接用 `tsb setup` 给 **sing-box**、**Clash / Clash Verge / mihomo** 和 **v2rayN** 做一键配置，每款都支持两条路径：

- **路径 1（`new` 零配置生成）**：从零生成可直接导入或运行的完整配置，自动写入本地 SOCKS5 出站、顶部服务器 IP 防回环直连、国内直连分流以及 TUN `system` 协议栈和 `route_exclude_address`
- **路径 2（`patch` 修改已有配置）**：自动备份原文件为 `.bak-<时间戳>`，再幂等注入 Tsubasa 节点、顶部防回环直连规则，并把已有 TUN 入站的 `stack` 改为 `system`、补进 `<服务器IP>/32` 排除地址；重复执行不会产生重复条目

```sh
tsb setup                              # 交互选择客户端与路径
tsb setup singbox new                  # 零配置生成 sing-box JSON
tsb setup singbox patch /path/cfg.json # 备份并修改已有 sing-box JSON
tsb setup clash new                    # 零配置生成 Clash / mihomo YAML
tsb setup clash patch /path/prof.yaml  # 备份并修改已有 Clash YAML
tsb setup v2rayn new                   # 零配置导出 v2rayN 节点链接、规则集与自定义配置
tsb setup v2rayn patch                 # 自动定位并修改本机 v2rayN（先退出 v2rayN 防覆盖）
```

如果手动配置 TUN 模式，记得在规则最顶部把服务器 IP 设为 `direct`，并把 `<服务器IP>/32` 加进 TUN 路由排除地址（v2rayN 填 `route_exclude_address`，mihomo 填 `route-exclude-address`），协议栈切到 `system`，否则高频 UDP 绕进 `gvisor` 虚拟网卡容易掉包并拉高 CPU，把吞吐卡在 300 Mbps 左右。执行 `tsb guide` 仍可随时打印纯文字配置片段。

## 实测范围与已知限制

已在 Debian 13 arm64、Ubuntu 26.04 amd64 和 Debian 12 amd64 服务端，以及 macOS arm64 和 Linux amd64 客户端跑通完整流程。CentOS、Alma、Rocky、Alpine OpenRC 与 Windows 仅通过语法或交叉编译检查，暂未在真机完整验证。

已知限制：

- 目前仅提供桌面端 CLI，主流手机代理客户端暂不支持 Tsubasa 协议
- 高丢包高吞吐下 FEC 纠错会吃单核 CPU，没有 AVX2 的低配单核 VPS 速度下降明显；macOS 和 Windows 下的官方 `yamabiko` 没有 Linux 的 `recvmmsg` 和 UDP GRO，高丢包大带宽场景下客户端容易先顶到单核 CPU 上限
- 纯 IPv6 机器做出口连不上 IPv4 目标和 Yamabiko 默认的 IPv4 DNS
- `tsb` 暂不支持经由中继链 `via=` 的节点
- `tsubasa-tun` 经宿主机内核 NAT 出网，流转发默认只拦回环和链路本地地址，不拦 `10.0.0.0/8` 等私有网段，也不做 BT 拦截
- `look = "quic"` 对陌生流量不校验 SNI 直接透传到回落目标，自定义回落站不要填 Cloudflare 域名，避免服务器被当作 CF 反代 IP 使用
- 服务端和客户端命令都叫 `tsb`，不要在同一台 Linux 机器上同时安装两者，否则 `/usr/local/bin/tsb` 会互相覆盖
- 上游 Tsubasa 与 Yamabiko 建仓不久且仍在高频迭代，握手尚未经外部安全审计

## 自己编译

需要 Go 1.24 及以上版本，在仓库根目录执行：

```sh
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=dev" -o tsb .
```

Releases 中附带 `sha256sums.txt` 可供校验下载文件。

## 许可

- 本仓库代码采用 [MIT + NO CLAUDE (MITNC-1.0)](LICENSE) 许可，具体条款见 `LICENSE`
- 本仓库不包含上游代码；运行时按需下载的 `AFK-in-RL/tsubasa` 与 `AFK-in-RL/yamabiko` 二进制采用 PolyForm Noncommercial 1.0.0 许可，仅限非商业使用
