package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
)

var (
	kfUninstallYes       bool
	kfUninstallPurgeData bool
)

var kfUninstallCmd = &cobra.Command{
	Use:   "uninstall",
	Short: "Uninstall the Xuangene CLI",
	RunE:  runKfUninstall,
}

func init() {
	kfUninstallCmd.Flags().BoolVar(&kfUninstallYes, "yes", false, "Skip confirmation prompt")
	kfUninstallCmd.Flags().BoolVar(&kfUninstallPurgeData, "purge-data", false, "Also remove ~/.xuangene data directory")
	rootCmd.AddCommand(kfUninstallCmd)
}

func kfUserDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".xuangene"), nil
}

func kfRemoveMarkedRcBlock(content string) string {
	lines := strings.Split(content, "\n")
	out := []string{}
	marker := "# Added by Xuangene CLI installer"
	for i := 0; i < len(lines); i++ {
		if strings.Contains(lines[i], marker) {
			if i+1 < len(lines) {
				i++
			}
			continue
		}
		out = append(out, lines[i])
	}
	return strings.Join(out, "\n")
}

func runKfUninstall(cmd *cobra.Command, _ []string) error {
	profile := resolveProfile(cmd)
	dataDir, _ := kfUserDataDir()
	if dataDir == "" {
		dataDir = "~/.xuangene"
	}

	if !kfUninstallYes {
		reader := bufio.NewReader(os.Stdin)
		fmt.Fprintln(cmd.ErrOrStderr(), "This will remove the xuangene binary, PATH/autostart entries, and stop the daemon.")
		if profile == "" {
			fmt.Fprintln(cmd.ErrOrStderr(), "If you use multiple profiles, stop and uninstall each profile separately.")
		}
		if kfUninstallPurgeData {
			fmt.Fprintf(cmd.ErrOrStderr(), "WARNING: --purge-data will permanently delete %s (workspace/task data).\n", dataDir)
			fmt.Fprint(cmd.ErrOrStderr(), "Type 'delete data' to confirm: ")
			if strings.TrimSpace(mustReadLine(reader)) != "delete data" {
				fmt.Fprintln(cmd.ErrOrStderr(), "Aborted.")
				return nil
			}
		} else {
			fmt.Fprint(cmd.ErrOrStderr(), "Continue? [y/N] ")
			if strings.ToLower(strings.TrimSpace(mustReadLine(reader))) != "y" {
				fmt.Fprintln(cmd.ErrOrStderr(), "Aborted.")
				return nil
			}
		}
	}

	if err := runDaemonStop(cmd, []string{}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: could not stop daemon: %v\n", err)
	} else {
		fmt.Fprintln(cmd.ErrOrStderr(), "✓ Daemon stopped")
	}

	if w := kfDisableAutostart(); w != "" && w != kfAutostartNotEnabled {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", w)
	} else if w == "" {
		fmt.Fprintln(cmd.ErrOrStderr(), "✓ Autostart registration removed")
	}

	if w := kfRemoveFromUserPath(); w != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", w)
	} else {
		fmt.Fprintln(cmd.ErrOrStderr(), "✓ Removed from PATH")
	}

	if w := kfRemoveBinary(); w != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", w)
	} else {
		fmt.Fprintln(cmd.ErrOrStderr(), "✓ Binary deleted")
	}

	if kfUninstallPurgeData {
		fmt.Fprintf(cmd.ErrOrStderr(), "Permanently deleting data directory: %s\n", dataDir)
		if w := kfRemoveDataDir(); w != "" {
			fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %s\n", w)
		} else {
			fmt.Fprintf(cmd.ErrOrStderr(), "✓ Data directory removed: %s\n", dataDir)
		}
	} else {
		fmt.Fprintf(cmd.ErrOrStderr(), "✓ Data kept at %s (run with --purge-data to remove)\n", dataDir)
	}

	fmt.Fprintln(cmd.ErrOrStderr(), "Xuangene CLI uninstalled.")
	return nil
}

func mustReadLine(r *bufio.Reader) string {
	s, _ := r.ReadString('\n')
	return s
}

func kfRemoveDataDir() string {
	dir, err := kfUserDataDir()
	if err != nil {
		return fmt.Sprintf("could not resolve data dir: %v", err)
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Sprintf("could not remove data dir %s: %v", dir, err)
	}
	return ""
}
