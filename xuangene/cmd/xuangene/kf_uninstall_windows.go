//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"golang.org/x/sys/windows/registry"
)

func kfRemoveFromUserPath() string {
	binDir := filepath.Join(os.Getenv("LOCALAPPDATA"), "xuangene")
	k, err := registry.OpenKey(registry.CURRENT_USER, `Environment`, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return fmt.Sprintf("could not open user PATH registry: %v", err)
	}
	defer k.Close()

	cur, _, err := k.GetStringValue("Path")
	if err != nil && err != registry.ErrNotExist {
		return fmt.Sprintf("could not read user PATH: %v", err)
	}
	newPath := kfUserPathWithoutSegment(cur, binDir)
	if newPath == cur {
		return ""
	}
	if err := k.SetStringValue("Path", newPath); err != nil {
		return fmt.Sprintf("could not update user PATH: %v", err)
	}
	return ""
}

func kfRemoveBinary() string {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Sprintf("could not resolve executable: %v", err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return fmt.Sprintf("could not resolve executable: %v", err)
	}
	dir := filepath.Dir(exe)
	cmd := fmt.Sprintf(`timeout /t 2 >nul & del /f /q "%s" & rmdir "%s"`, exe, dir)
	c := exec.Command("cmd", "/c", "start", "/b", "", "cmd", "/c", cmd)
	if err := c.Start(); err != nil {
		return fmt.Sprintf("could not schedule binary deletion: %v", err)
	}
	return ""
}
