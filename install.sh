#!/bin/sh
# tsb 客户端一键安装脚本，支持 macOS 与 Linux (amd64 / arm64)
set -e

case "$(uname -s)" in
    Darwin) os=darwin ;;
    Linux)  os=linux ;;
    *) echo "暂不支持 $(uname -s)，Windows 请直接到 Releases 下载 tsb-windows-amd64.exe"; exit 1 ;;
esac

case "$(uname -m)" in
    x86_64|amd64)  arch=amd64 ;;
    aarch64|arm64) arch=arm64 ;;
    *) echo "暂不支持架构 $(uname -m)"; exit 1 ;;
esac

GH_PROXY_BASE="https://v4.gh-proxy.org"
raw_url="https://github.com/guowanghushifu/tsubasactl/releases/latest/download/tsb-${os}-${arch}"
url="$raw_url"
use_gh_proxy=0
case "$(printf '%s' "${TSUBASA_GH_PROXY:-}" | tr '[:upper:]' '[:lower:]')" in
    1|true|yes|on|"${GH_PROXY_BASE}"|"${GH_PROXY_BASE}/")
        use_gh_proxy=1
        url="${GH_PROXY_BASE}/${raw_url}"
        ;;
esac

if command -v curl >/dev/null 2>&1; then
    dl_tool=curl
elif command -v wget >/dev/null 2>&1; then
    dl_tool=wget
else
    echo "需要 curl 或 wget，请先安装其中一个"
    exit 1
fi

download() {
    if [ "$dl_tool" = "curl" ]; then
        curl -fL --progress-bar "$1" -o "$2"
    else
        wget -O "$2" "$1"
    fi
}

# 优先装进 PATH 里当前用户可直接写的目录，免 root
pick_dir() {
    for d in /opt/homebrew/bin /usr/local/bin; do
        if [ -d "$d" ] && [ -w "$d" ]; then
            printf '%s' "$d"
            return
        fi
    done
    mkdir -p "$HOME/.local/bin"
    printf '%s' "$HOME/.local/bin"
}

dir=$(pick_dir)
dst="$dir/tsb"

echo "下载 tsb (${os}/${arch}) 到 ${dst}"
if [ "$use_gh_proxy" -eq 1 ]; then
    echo "已开启 GitHub 下载加速：${GH_PROXY_BASE}"
    if ! download "$url" "${dst}.new"; then
        rm -f "${dst}.new"
        echo "GitHub 加速下载失败，回退至原始 GitHub 地址重试..."
        download "$raw_url" "${dst}.new"
    fi
else
    download "$url" "${dst}.new"
fi

chmod +x "${dst}.new"
if [ "$os" = "darwin" ]; then
    xattr -d com.apple.quarantine "${dst}.new" 2>/dev/null || true
fi
mv -f "${dst}.new" "$dst"
echo "安装完成：${dst}"
if [ "$use_gh_proxy" -eq 1 ]; then
    echo "提示：本次已通过 TSUBASA_GH_PROXY=1 启用下载加速；如需长期生效，可在 tsb 菜单「8. 修改设置」或「10. 更新」中开启 GitHub 下载加速"
fi

case ":$PATH:" in
    *":$dir:"*) ;;
    *) echo "提示：${dir} 不在当前 PATH 里，运行可直接敲 ${dst}，或把 ${dir} 加进 PATH" ;;
esac

if [ -r /dev/tty ] && ( : < /dev/tty ) 2>/dev/null; then
    exec "$dst" "$@" </dev/tty
fi
