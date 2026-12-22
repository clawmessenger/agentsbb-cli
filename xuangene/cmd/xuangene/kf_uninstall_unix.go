//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func kfRemoveFromUserPath() string {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Sprintf("could not resolve executable: %v", err)
	}
	binDir := filepath.Dir(exe)

	var rcFile string
	switch {
	case strings.HasSuffix(os.Getenv("SHELL"), "/zsh"):
		rcFile = filepath.Join(os.Getenv("HOME"), ".zshrc")
	case strings.HasSuffix(os.Getenv("SHELL"), "/bash"):
		if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), ".bashrc")); err == nil {
			rcFile = filepath.Join(os.Getenv("HOME"), ".bashrc")
		} else {
			rcFile = filepath.Join(os.Getenv("HOME"), ".bash_profile")
		}
	default:
		return fmt.Sprintf("unsupported shell %q for PATH cleanup; remove %s from your shell profile manually", os.Getenv("SHELL"), binDir)
	}

	data, err := os.ReadFile(rcFile)
	if err != nil {
		return fmt.Sprintf("could not read %s: %v", rcFile, err)
	}
	newContent := kfRemoveMarkedRcBlock(string(data))
	if newContent == string(data) {
		return ""
	}
	if err := os.WriteFile(rcFile, []byte(newContent), 0o644); err != nil {
		return fmt.Sprintf("could not write %s: %v", rcFile, err)
	}
	return ""
}

func kfRemoveBinary() string {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Sprintf("could not resolve executable: %v", err)
	}
	if err := os.Remove(exe); err != nil {
		return fmt.Sprintf("could not remove binary %s: %v", exe, err)
	}
	return ""
}
