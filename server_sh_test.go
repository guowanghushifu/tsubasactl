//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func loadServerSHBody(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("server.sh")
	if err != nil {
		t.Fatalf("读取 server.sh 失败：%v", err)
	}
	txt := string(raw)
	lines := strings.Split(txt, "\n")
	if len(lines) < 2 || !strings.Contains(lines[1], "tsubasa-tun") {
		t.Fatalf("server.sh 第 2 行必须保留 tsubasa-tun 标识（供 install_self 识别）")
	}
	trimmed := strings.TrimSpace(txt)
	const mainCall = `main "$@"`
	if !strings.HasSuffix(trimmed, mainCall) {
		t.Fatalf("server.sh 末尾不是 %q，无法注入测试桩", mainCall)
	}
	idx := strings.LastIndex(txt, mainCall)
	return txt[:idx]
}

func runServerSHSnippet(t *testing.T, extraEnv map[string]string, snippet string) (string, error) {
	t.Helper()
	body := loadServerSHBody(t)
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "etc-tsubasa")
	if err := os.MkdirAll(confDir, 0700); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(tmp, "harness.sh")
	harness := body + "\n" +
		"CONF_DIR='" + confDir + "'\n" +
		"CONF_FILE='" + filepath.Join(confDir, "exit.toml") + "'\n" +
		"META_FILE='" + filepath.Join(confDir, "meta.env") + "'\n" +
		"INFO_FILE='" + filepath.Join(confDir, "client.txt") + "'\n" +
		"BIN_PATH='" + filepath.Join(tmp, "no-such-bin") + "'\n" +
		"hostname() { printf 'testhost.example'; }\n" +
		snippet + "\n"
	if err := os.WriteFile(scriptPath, []byte(harness), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", scriptPath)
	env := os.Environ()
	for k, v := range extraEnv {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func extractURIs(infoText string) []string {
	var uris []string
	for _, line := range strings.Split(infoText, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "tsubasa://") {
			uris = append(uris, line)
		}
	}
	return uris
}

func TestServerShLegacyMetaEnv(t *testing.T) {
	out, err := runServerSHSnippet(t, nil, `
cat > "$META_FILE" <<'EOF'
TS_PORT='25000'
TS_PORT_END='25007'
TS_PUB_PORT='25000'
TS_PORT_MODE='direct'
TS_PASSWORD='legacy-password'
TS_TUN_ADDR='10.9.0.1/24'
TS_IP4='203.0.113.10'
TS_IP6=''
TS_LOOK='quic'
TS_LOOK_SITE='www.bing.com'
TS_MAX_RATE=''
TS_TAIL_REPAIR='1'
EOF
load_meta
printf 'TR=%s LOOK=%s REPAIR=%s\n' "$TS_TRANSPORT" "$TS_LOOK" "$TS_TAIL_REPAIR"

cat > "$META_FILE" <<'EOF'
TS_PORT='443'
TS_PORT_END='0'
TS_PUB_PORT='443'
TS_PORT_MODE='direct'
TS_PASSWORD='legacy-password'
TS_TUN_ADDR='10.9.0.1/24'
TS_IP4='203.0.113.10'
TS_LOOK=''
EOF
load_meta
printf 'EMPTY_LOOK_TR=%s LOOK=%s\n' "$TS_TRANSPORT" "$TS_LOOK"

cat > "$META_FILE" <<'EOF'
TS_PORT='443'
TS_PORT_END='0'
TS_PUB_PORT='443'
TS_PORT_MODE='direct'
TS_PASSWORD='legacy-password'
TS_TUN_ADDR='10.9.0.1/24'
TS_IP4='203.0.113.10'
TS_TRANSPORT='faketcp'
TS_LOOK='quic'
EOF
load_meta
printf 'FTCP_TR=%s LOOK=%s\n' "$TS_TRANSPORT" "$TS_LOOK"
`)
	if err != nil {
		t.Fatalf("执行 legacy meta.env 测试失败：%v\n%s", err, out)
	}
	for _, want := range []string{
		"TR=udp LOOK=quic REPAIR=1",
		"EMPTY_LOOK_TR=udp LOOK=obfs",
		"FTCP_TR=faketcp LOOK=tls",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("输出缺少 %q：\n%s", want, out)
		}
	}
}

func TestServerShConfigAndShareLinksMatrix(t *testing.T) {
	cases := []struct {
		name           string
		transport      string
		look           string
		lookSite       string
		tsVersion      string
		port           string
		portEnd        string
		wantTOMLLook   string
		wantLinkCount  int
		wantPrimaryTP  string
		wantPrimaryLk  string
		wantHello      string
		wantObfs       bool
		wantHop        bool
		wantYamaTP     string
	}{
		{
			name:          "udp_quic_explicit_site_range_314",
			transport:     "udp",
			look:          "quic",
			lookSite:      "www.bing.com",
			tsVersion:     "314.67",
			port:          "25000",
			portEnd:       "25007",
			wantTOMLLook:  `look = "quic"`,
			wantLinkCount: 1,
			wantPrimaryTP: "udp",
			wantPrimaryLk: "quic",
			wantHello:     "browser",
			wantHop:       true,
		},
		{
			name:          "udp_quic_auto_site_314dev",
			transport:     "udp",
			look:          "quic",
			lookSite:      "",
			tsVersion:     "314-dev",
			port:          "443",
			portEnd:       "0",
			wantTOMLLook:  `look = "quic"`,
			wantLinkCount: 1,
			wantPrimaryTP: "udp",
			wantPrimaryLk: "quic",
			wantHello:     "browser",
			wantHop:       true,
		},
		{
			name:          "udp_quic_312_25_no_hello",
			transport:     "udp",
			look:          "quic",
			lookSite:      "www.bing.com",
			tsVersion:     "312.25",
			port:          "25000",
			portEnd:       "25007",
			wantTOMLLook:  `look = "quic"`,
			wantLinkCount: 1,
			wantPrimaryTP: "udp",
			wantPrimaryLk: "quic",
			wantHello:     "",
			wantHop:       true,
		},
		{
			name:          "udp_obfs_314",
			transport:     "udp",
			look:          "obfs",
			lookSite:      "",
			tsVersion:     "314.67",
			port:          "25000",
			portEnd:       "0",
			wantTOMLLook:  `obfs = true`,
			wantLinkCount: 1,
			wantPrimaryTP: "udp",
			wantPrimaryLk: "",
			wantObfs:      true,
			wantHop:       true,
		},
		{
			name:          "faketcp_tls_explicit_site_314",
			transport:     "faketcp",
			look:          "tls",
			lookSite:      "www.bing.com",
			tsVersion:     "314.67",
			port:          "443",
			portEnd:       "0",
			wantTOMLLook:  `look = "tls"`,
			wantLinkCount: 1,
			wantPrimaryTP: "faketcp",
			wantPrimaryLk: "tls",
			wantHello:     "browser",
			wantHop:       false,
			wantYamaTP:    `transport    = "faketcp"`,
		},
		{
			name:          "faketcp_tls_auto_site_range_314",
			transport:     "faketcp",
			look:          "tls",
			lookSite:      "",
			tsVersion:     "314.67",
			port:          "25000",
			portEnd:       "25007",
			wantTOMLLook:  `look = "tls"`,
			wantLinkCount: 1,
			wantPrimaryTP: "faketcp",
			wantPrimaryLk: "tls",
			wantHello:     "browser",
			wantHop:       false,
			wantYamaTP:    `transport    = "faketcp"`,
		},
		{
			name:          "faketcp_obfs_314",
			transport:     "faketcp",
			look:          "obfs",
			lookSite:      "",
			tsVersion:     "314.67",
			port:          "443",
			portEnd:       "0",
			wantTOMLLook:  `obfs = true`,
			wantLinkCount: 1,
			wantPrimaryTP: "faketcp",
			wantPrimaryLk: "",
			wantObfs:      true,
			wantHop:       false,
			wantYamaTP:    `transport    = "faketcp"`,
		},
		{
			name:          "auto_quic_explicit_site_314",
			transport:     "auto",
			look:          "quic",
			lookSite:      "www.bing.com",
			tsVersion:     "314.67",
			port:          "443",
			portEnd:       "0",
			wantTOMLLook:  `look = "quic"`,
			wantLinkCount: 3,
			wantPrimaryTP: "faketcp-auto",
			wantPrimaryLk: "quic",
			wantHello:     "browser",
			wantHop:       false,
			wantYamaTP:    `transport    = "faketcp-auto"`,
		},
		{
			name:          "auto_quic_auto_site_range_314",
			transport:     "auto",
			look:          "quic",
			lookSite:      "",
			tsVersion:     "314.67",
			port:          "25000",
			portEnd:       "25007",
			wantTOMLLook:  `look = "quic"`,
			wantLinkCount: 3,
			wantPrimaryTP: "faketcp-auto",
			wantPrimaryLk: "quic",
			wantHello:     "browser",
			wantHop:       false,
			wantYamaTP:    `transport    = "faketcp-auto"`,
		},
		{
			name:          "auto_obfs_314",
			transport:     "auto",
			look:          "obfs",
			lookSite:      "",
			tsVersion:     "314.67",
			port:          "443",
			portEnd:       "0",
			wantTOMLLook:  `obfs = true`,
			wantLinkCount: 3,
			wantPrimaryTP: "faketcp-auto",
			wantPrimaryLk: "",
			wantObfs:      true,
			wantHop:       false,
			wantYamaTP:    `transport    = "faketcp-auto"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snippet := `
ts_version() { printf '%s' '` + tc.tsVersion + `'; }
TS_PORT='` + tc.port + `'
TS_PORT_END='` + tc.portEnd + `'
TS_PUB_PORT='` + tc.port + `'
TS_PORT_MODE='direct'
TS_PASSWORD='secretpassword123456'
TS_TUN_ADDR='10.9.0.1/24'
TS_IP4='203.0.113.5'
TS_IP6=''
TS_TRANSPORT='` + tc.transport + `'
TS_LOOK='` + tc.look + `'
TS_LOOK_SITE='` + tc.lookSite + `'
TS_MAX_RATE='100M'
TS_TAIL_REPAIR='1'
save_meta
write_config
show_info >/dev/null
printf '===TOML===\n'
cat "$CONF_FILE"
printf '===INFO===\n'
cat "$INFO_FILE"
`
			out, err := runServerSHSnippet(t, nil, snippet)
			if err != nil {
				t.Fatalf("执行矩阵用例 %s 失败：%v\n%s", tc.name, err, out)
			}
			parts := strings.Split(out, "===INFO===\n")
			if len(parts) != 2 {
				t.Fatalf("输出格式异常：\n%s", out)
			}
			tomlPart := strings.TrimPrefix(parts[0], "===TOML===\n")
			infoPart := parts[1]

			if !strings.Contains(tomlPart, `transport = "`+tc.transport+`"`) {
				t.Errorf("exit.toml 缺少 transport=%s：\n%s", tc.transport, tomlPart)
			}
			if !strings.Contains(tomlPart, tc.wantTOMLLook) {
				t.Errorf("exit.toml 缺少 %s：\n%s", tc.wantTOMLLook, tomlPart)
			}
			if strings.Contains(tomlPart, "obfs-prefix") {
				t.Errorf("exit.toml 不应硬编码 obfs-prefix：\n%s", tomlPart)
			}
			if tc.lookSite != "" && !tc.wantObfs {
				if !strings.Contains(tomlPart, `look-site = "`+tc.lookSite+`:443"`) {
					t.Errorf("exit.toml 缺少 look-site：\n%s", tomlPart)
				}
			} else if strings.Contains(tomlPart, "look-site") {
				t.Errorf("自动选站或 obfs 下 exit.toml 不应含 look-site：\n%s", tomlPart)
			}

			uris := extractURIs(infoPart)
			if len(uris) != tc.wantLinkCount {
				t.Fatalf("链接数量不对 got=%d want=%d\n%s", len(uris), tc.wantLinkCount, infoPart)
			}
			for i, raw := range uris {
				n, err := ParseURI(raw)
				if err != nil {
					t.Fatalf("第 %d 条链接 %q 无法被 ParseURI 解析：%v", i, raw, err)
				}
				if i == 0 {
					if n.Transport != tc.wantPrimaryTP || n.Look != tc.wantPrimaryLk || n.SNI != tc.lookSite || n.Hello != tc.wantHello || n.Obfs != tc.wantObfs {
						t.Errorf("主链接解析字段不对：%+v (raw=%s)", n, raw)
					}
				}
			}
			if tc.transport == "auto" {
				nUDP, _ := ParseURI(uris[1])
				nTCP, _ := ParseURI(uris[2])
				if nUDP.Transport != "udp" || nTCP.Transport != "faketcp" {
					t.Errorf("auto 伴随链接 transport 不对：udp=%q faketcp=%q", nUDP.Transport, nTCP.Transport)
				}
				if !tc.wantObfs {
					if nUDP.Look != "quic" || nTCP.Look != "tls" {
						t.Errorf("auto 伴随链接 look 不对：udp=%q faketcp=%q", nUDP.Look, nTCP.Look)
					}
				}
			}

			hasHop := strings.Contains(infoPart, `hop`)
			// 说明文字里有提到 hop 仅在 udp 模式出现，检查配置行本身
			hasHopLine := strings.Contains(infoPart, `hop          = "10m"`) || strings.Contains(infoPart, `hop      = "10m"`)
			if hasHopLine != tc.wantHop {
				t.Errorf("hop 配置行期望 %v 实际 %v (hasHop=%v)\n%s", tc.wantHop, hasHopLine, hasHop, infoPart)
			}
			if tc.wantYamaTP != "" && !strings.Contains(infoPart, tc.wantYamaTP) {
				t.Errorf("yamabiko.toml 缺少 %s：\n%s", tc.wantYamaTP, infoPart)
			}
			if tc.lookSite != "" && !tc.wantObfs {
				if !strings.Contains(infoPart, `look-name    = "`+tc.lookSite+`"`) {
					t.Errorf("yamabiko.toml 缺少 look-name：\n%s", infoPart)
				}
			} else if strings.Contains(infoPart, "look-name") {
				t.Errorf("自动选站或 obfs 下 yamabiko.toml 不应含 look-name：\n%s", infoPart)
			}
		})
	}
}

func TestServerShHelpersAndFirewall(t *testing.T) {
	out, err := runServerSHSnippet(t, map[string]string{
		"TSUBASA_TRANSPORT": "fake-tcp",
		"TSUBASA_LOOK":      "quic",
		"TSUBASA_LOOK_SITE": "auto",
	}, `
for v in udp UDP faketcp fake-tcp FAKETCP auto AUTO both dual faketcp-auto; do
	got=$(parse_transport_val "$v") || exit 1
	printf 'OK:%s=%s\n' "$v" "$got"
done
for bad in tcp quic "" invalid; do
	if parse_transport_val "$bad" >/dev/null 2>&1; then
		printf 'BAD_ACCEPTED:%s\n' "$bad"
		exit 1
	fi
done

for ver in 314.67 314-dev v313.70 312.26; do
	ts_version() { printf '%s' "$ver"; }
	ts_ver_gt_312_25 || { printf 'VER_FAIL:%s\n' "$ver"; exit 1; }
done
for ver in 312.25 312.25+0ffc736f 312.9 310.30 "" bad; do
	ts_version() { printf '%s' "$ver"; }
	if ts_ver_gt_312_25; then
		printf 'VER_OLD_ACCEPTED:%s\n' "$ver"
		exit 1
	fi
done

TS_TRANSPORT="udp"; TS_LOOK="tls"; normalize_look_for_transport
printf 'NORM_UDP=%s\n' "$TS_LOOK"
TS_TRANSPORT="auto"; TS_LOOK="tls"; normalize_look_for_transport
printf 'NORM_AUTO=%s\n' "$TS_LOOK"
TS_TRANSPORT="faketcp"; TS_LOOK="quic"; normalize_look_for_transport
printf 'NORM_FTCP=%s\n' "$TS_LOOK"
TS_TRANSPORT="faketcp"; TS_LOOK="obfs"; normalize_look_for_transport
printf 'NORM_OBFS=%s\n' "$TS_LOOK"

pick_transport_mode
pick_look_mode
printf 'PICK=%s:%s:%s\n' "$TS_TRANSPORT" "$TS_LOOK" "$TS_LOOK_SITE"

fw_open_udp() { printf 'FW_UDP:%s\n' "$1"; }
fw_open_tcp() { printf 'FW_TCP:%s\n' "$1"; }
TS_PORT=25000; TS_PORT_END=25007
TS_TRANSPORT="udp"; fw_open_ports
TS_TRANSPORT="faketcp"; fw_open_ports
TS_TRANSPORT="auto"; fw_open_ports

# 验证 write_service 模板中的 $MAINPID 已正确转义
systemctl() { :; }

# 验证端口占用归属逻辑：UDP 被己方占用(inode 100)，TCP 443 被他方占用(inode 200)
our_socket_inodes() { printf '100\n'; }
sock_port_inodes() {
	if [ "$1" = "udp" ] && [ "$2" = "443" ]; then printf '100\n'; fi
	if [ "$1" = "tcp" ] && [ "$2" = "443" ]; then printf '200\n'; fi
}
TS_PORT=443; TS_PORT_END=0
TS_TRANSPORT="udp"; port_busy_for_transport 443 "udp" && exit 1
TS_TRANSPORT="faketcp"; port_busy_for_transport 443 "faketcp" || exit 1
TS_TRANSPORT="auto"; port_busy_for_transport 443 "auto" || exit 1
udp_port_ours 443 || exit 1
tcp_port_ours 443 && exit 1
printf 'BUSY_REASON_AUTO=%s\n' "$(port_busy_reason 443 auto)"

# 非交互模式下切换至冲突端口应明确报错而非死循环
TS_TRANSPORT="faketcp"
if ( check_existing_ports_for_transport </dev/null ) >/dev/null 2>&1; then
	printf 'CONFLICT_NOT_CAUGHT\n'
	exit 1
fi
printf 'CONFLICT_CAUGHT\n'
`)
	if err != nil {
		t.Fatalf("辅助函数测试失败：%v\n%s", err, out)
	}
	if body := loadServerSHBody(t); !strings.Contains(body, `ExecReload=/bin/kill -HUP \$MAINPID`) {
		t.Errorf("server.sh write_service 未正确转义 \\$MAINPID")
	}
	for _, want := range []string{
		"OK:fake-tcp=faketcp",
		"OK:faketcp-auto=auto",
		"NORM_UDP=quic",
		"NORM_AUTO=quic",
		"NORM_FTCP=tls",
		"NORM_OBFS=obfs",
		"PICK=faketcp:tls:",
		"FW_UDP:25000:25007",
		"FW_TCP:25000:25007",
		"BUSY_REASON_AUTO=TCP 443",
		"CONFLICT_CAUGHT",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("输出缺少 %q：\n%s", want, out)
		}
	}
	// auto 模式应当同时触发 FW_UDP 与 FW_TCP，合计各两次
	if strings.Count(out, "FW_UDP:25000:25007") != 2 || strings.Count(out, "FW_TCP:25000:25007") != 2 {
		t.Errorf("fw_open_ports 调用次数不对：\n%s", out)
	}
}
