//go:build !windows

package cli

import "os"

func kfMoveUpdateFileImpl(src, dst string) error {
	return os.Rename(src, dst)
}

func kfPrecheckStagedBinary(path string) error {
	return nil
}
