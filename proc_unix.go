//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func effectiveUserHomeDir() (string, error) {
	if os.Geteuid() == 0 {
		if su := strings.TrimSpace(os.Getenv("SUDO_USER")); su != "" && su != "root" {
			if u, err := user.Lookup(su); err == nil && u.HomeDir != "" {
				return u.HomeDir, nil
			}
		}
	}
	return os.UserHomeDir()
}

func sudoUIDGID() (int, int, bool) {
	if os.Geteuid() != 0 {
		return 0, 0, false
	}
	su := strings.TrimSpace(os.Getenv("SUDO_USER"))
	if su == "" || su == "root" {
		return 0, 0, false
	}
	uidStr := strings.TrimSpace(os.Getenv("SUDO_UID"))
	gidStr := strings.TrimSpace(os.Getenv("SUDO_GID"))
	if uidStr != "" && gidStr != "" {
		uid, err1 := strconv.Atoi(uidStr)
		gid, err2 := strconv.Atoi(gidStr)
		if err1 == nil && err2 == nil && uid > 0 {
			return uid, gid, true
		}
	}
	u, err := user.Lookup(su)
	if err != nil {
		return 0, 0, false
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil || uid <= 0 {
		return 0, 0, false
	}
	return uid, gid, true
}

func chownToSudoUser(path string) {
	uid, gid, ok := sudoUIDGID()
	if !ok || path == "" {
		return
	}
	_ = os.Chown(path, uid, gid)
}

func detachCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

func stopPID(pid int) error {
	if pid <= 0 {
		return nil
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	if err := p.Signal(syscall.SIGTERM); err != nil {
		if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if errors.Is(err, syscall.EPERM) {
			return fmt.Errorf("%w（PID %d），请使用 sudo tsb stop 停止", errNeedRootToStop, pid)
		}
		return err
	}
	for i := 0; i < 20; i++ {
		if !pidAlive(pid) {
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	if err := p.Signal(syscall.SIGKILL); err != nil {
		if errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if errors.Is(err, syscall.EPERM) {
			return fmt.Errorf("%w（PID %d），请使用 sudo tsb stop 停止", errNeedRootToStop, pid)
		}
		return err
	}
	return nil
}

func linuxHasCapNetRaw(binPath string) bool {
	if runtime.GOOS != "linux" || binPath == "" {
		return false
	}
	getcapBin, err := exec.LookPath("getcap")
	if err != nil {
		for _, cand := range []string{"/sbin/getcap", "/usr/sbin/getcap"} {
			if fi, serr := os.Stat(cand); serr == nil && !fi.IsDir() {
				getcapBin = cand
				break
			}
		}
	}
	if getcapBin == "" {
		return false
	}
	out, err := exec.Command(getcapBin, binPath).CombinedOutput()
	if err != nil {
		return false
	}
	line := strings.TrimSpace(string(out))
	capPart := strings.TrimSpace(strings.TrimPrefix(line, binPath))
	if capPart == line {
		idx := strings.IndexAny(line, " \t")
		if idx < 0 {
			return false
		}
		capPart = line[idx:]
	}
	capPart = strings.ToLower(capPart)
	return strings.Contains(capPart, "cap_net_raw") &&
		(strings.Contains(capPart, "=ep") || strings.Contains(capPart, "+ep") || strings.Contains(capPart, "=eip") || strings.Contains(capPart, "+eip"))
}

func checkFakeTCPPlatform(coreBin string) (ready bool, canSudo bool, summary string, guide string) {
	if os.Geteuid() == 0 {
		return true, false, "已就绪（root 权限）", ""
	}
	_, sudoErr := exec.LookPath("sudo")
	canSudo = sudoErr == nil
	switch runtime.GOOS {
	case "darwin":
		return false, canSudo,
			"需要 root 权限（macOS 需打开 raw socket 与 /dev/bpf）",
			"macOS 使用 Fake-TCP 需要 root 权限，请执行：sudo tsb start"
	case "linux":
		if linuxHasCapNetRaw(coreBin) {
			return true, false, "已就绪（cap_net_raw）", ""
		}
		return false, canSudo,
			"需要 root 或 cap_net_raw 权限",
			fmt.Sprintf("Linux 使用 Fake-TCP 需要 root 或给核心授权，任选其一：\n  1. 一次性授权免 sudo（推荐）：sudo setcap cap_net_raw,cap_net_admin+ep %s\n  2. 临时提权启动：sudo tsb start", strconv.Quote(coreBin))
	default:
		return false, canSudo,
			"当前系统可能不支持 Fake-TCP",
			"当前系统可能不支持 Fake-TCP，可尝试 sudo tsb start"
	}
}

func runWithSudo(subArgs []string) error {
	if os.Geteuid() == 0 {
		return errors.New("当前已是 root 权限")
	}
	exe, err := os.Executable()
	if err != nil || exe == "" {
		exe = os.Args[0]
	}
	var envArgs []string
	if customHome := strings.TrimSpace(os.Getenv("TSUBASA_CLI_HOME")); customHome != "" {
		envArgs = append(envArgs, "TSUBASA_CLI_HOME="+customHome)
	}
	if ghProxy := strings.TrimSpace(os.Getenv("TSUBASA_GH_PROXY")); ghProxy != "" {
		envArgs = append(envArgs, "TSUBASA_GH_PROXY="+ghProxy)
	}
	var sudoArgs []string
	if len(envArgs) > 0 {
		sudoArgs = append(sudoArgs, "env")
		sudoArgs = append(sudoArgs, envArgs...)
	}
	sudoArgs = append(sudoArgs, exe)
	sudoArgs = append(sudoArgs, subArgs...)
	cmd := exec.Command("sudo", sudoArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func removeSelfBinary(exe string) error {
	return os.Remove(exe)
}

func replaceSelfBinary(tmpPath, dstPath string) error {
	if fi, err := os.Stat(dstPath); err == nil {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			_ = os.Chown(tmpPath, int(st.Uid), int(st.Gid))
		}
	}
	return os.Rename(tmpPath, dstPath)
}

func cleanupOldSelfBinary() {}

func canReexecSelf() bool { return true }

func reexecSelf(targetPath string) error {
	exe := strings.TrimSpace(targetPath)
	if exe == "" {
		p, err := os.Executable()
		if err != nil || p == "" {
			return fmt.Errorf("无法定位当前程序路径：%v", err)
		}
		exe = strings.TrimSuffix(p, " (deleted)")
	}
	return syscall.Exec(exe, os.Args, os.Environ())
}
