//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const createNewProcessGroup = 0x00000200

func effectiveUserHomeDir() (string, error) {
	return os.UserHomeDir()
}

func chownToSudoUser(string) {}

func detachCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: createNewProcessGroup,
		HideWindow:    true,
	}
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/NH").CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), strconv.Itoa(pid))
}

func stopPID(pid int) error {
	if pid <= 0 {
		return nil
	}
	_ = exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T").Run()
	for i := 0; i < 15; i++ {
		if !pidAlive(pid) {
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}
	if p, err := os.FindProcess(pid); err == nil {
		if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
	}
	if pidAlive(pid) {
		return fmt.Errorf("%w（PID %d），请以管理员身份运行 PowerShell 执行 tsb stop", errNeedRootToStop, pid)
	}
	return nil
}

func isWindowsAdmin() bool {
	proc := syscall.NewLazyDLL("shell32.dll").NewProc("IsUserAnAdmin")
	if err := proc.Find(); err == nil {
		r1, _, _ := proc.Call()
		return r1 != 0
	}
	f, err := os.Open(`\\.\PHYSICALDRIVE0`)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func checkFakeTCPPlatform(coreBin string) (ready bool, canSudo bool, summary string, guide string) {
	if runtime.GOARCH != "amd64" {
		return false, false,
			fmt.Sprintf("不支持的架构 %s（WinDivert 仅支持 amd64）", runtime.GOARCH),
			fmt.Sprintf("Windows 下 Fake-TCP 需要 WinDivert 驱动，官方仅支持 amd64 架构（当前 %s）", runtime.GOARCH)
	}
	binDir := filepath.Dir(coreBin)
	_, errDLL := os.Stat(filepath.Join(binDir, "WinDivert.dll"))
	_, errSys := os.Stat(filepath.Join(binDir, "WinDivert64.sys"))
	hasWinDivert := errDLL == nil && errSys == nil
	isAdmin := isWindowsAdmin()
	if hasWinDivert && isAdmin {
		return true, false, "已就绪（管理员权限 + WinDivert）", ""
	}
	var missing []string
	if !isAdmin {
		missing = append(missing, "管理员权限")
	}
	if !hasWinDivert {
		missing = append(missing, "WinDivert.dll / WinDivert64.sys")
	}
	guide = fmt.Sprintf(
		"Windows 使用 Fake-TCP 需要满足以下条件（当前缺少：%s）：\n"+
			"  1. 下载官方 WHQL 签名的 WinDivert 2.2+，将 WinDivert.dll 与 WinDivert64.sys 放入：\n     %s\n"+
			"  2. 以「管理员身份」打开 PowerShell 或终端再运行 tsb start\n"+
			"  提示：部分内核级游戏反作弊（如 Vanguard / BattlEye / EAC / ACE）可能与 WinDivert 冲突",
		strings.Join(missing, "、"), binDir,
	)
	return false, false, "缺少 " + strings.Join(missing, " 与 "), guide
}

func runWithSudo([]string) error {
	return errors.New("Windows 请以管理员身份运行 PowerShell 后执行 tsb")
}

func removeSelfBinary(exe string) error {
	if err := os.Remove(exe); err == nil {
		return nil
	}
	// Windows 不允许删除运行中的自身 exe，延时后台删；路径通过环境变量传入避免引号转义问题
	cmd := exec.Command("cmd", "/C", `ping 127.0.0.1 -n 2 >NUL & del /F /Q "%TSUBASA_SELF%"`)
	cmd.Env = append(os.Environ(), "TSUBASA_SELF="+exe)
	detachCmd(cmd)
	return cmd.Start()
}

func replaceSelfBinary(tmpPath, dstPath string) error {
	oldPath := dstPath + ".old"
	_ = os.Remove(oldPath)
	if err := os.Rename(dstPath, oldPath); err != nil {
		return fmt.Errorf("重命名旧版本失败：%v", err)
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Rename(oldPath, dstPath)
		return fmt.Errorf("替换新版本失败：%v", err)
	}
	_ = removeSelfBinary(oldPath)
	return nil
}

func cleanupOldSelfBinary() {
	raw, resolved := currentExePaths()
	if raw != "" {
		_ = os.Remove(raw + ".old")
	}
	if resolved != "" && resolved != raw {
		_ = os.Remove(resolved + ".old")
	}
}

func canReexecSelf() bool { return false }

func reexecSelf(string) error {
	return errors.New("Windows 不支持原地重启，请手动重新运行 tsb")
}
