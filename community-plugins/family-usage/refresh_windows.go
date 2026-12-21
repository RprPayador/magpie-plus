package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

var usageVersion = lazyPattern(`\b1\.(\d+)\.(\d+)\b`)

type boundedBuffer struct{ bytes.Buffer }

func (output *boundedBuffer) Write(data []byte) (int, error) {
	if len(data)+output.Len() > 1<<20 {
		return 0, refreshFailed
	}
	return output.Buffer.Write(data)
}

func agyCommand(ctx context.Context, exe, work string, args ...string) []byte {
	var output boundedBuffer
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = work
	for _, name := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP", "APPDATA", "LOCALAPPDATA", "USERPROFILE", "HOME", "PATH", "PROGRAMDATA", "LANG", "COMSPEC"} {
		if value := os.Getenv(name); value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.Stdout = &output
	cmd.WaitDelay = time.Second
	if cmd.Run() != nil {
		return nil
	}
	return output.Bytes()
}

func (dirs paths) refresh(ctx context.Context, login string, grant permit) []reading {
	base := os.Getenv("LOCALAPPDATA")
	if !localPath(base) || os.Getenv("GEMINI_HOME") != "" || os.Getenv("GEMINI_CLI_HOME") != "" {
		return nil
	}
	exe := filepath.Join(base, "agy", "bin", "agy.exe")
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	version := usageVersion().FindSubmatch(agyCommand(ctx, exe, dirs.data, "--version"))
	if version == nil {
		return nil
	}
	minor, _ := strconv.Atoi(string(version[1]))
	patch, _ := strconv.Atoi(string(version[2]))
	if minor < 5 || minor == 5 && patch < 22 || !dirs.enabled() || login != dirs.login() {
		return nil
	}
	data := agyCommand(ctx, exe, dirs.data, "usage", "--output-format", "json")
	if login != dirs.login() {
		return nil
	}
	return parseUsage(data, login, grant, time.Now().UnixMilli())
}
