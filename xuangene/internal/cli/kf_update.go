package cli

import (
	"fmt"
	"os"
)

// kfInstallDownloadedBinary installs the downloaded binary and, when the
// install fails, keeps the download if no executable is left: it is then the
// only recoverable copy of the new version (field incident: exe, .old and the
// download were all gone, so nothing could be restored).
func kfInstallDownloadedBinary(tmpPath, exePath string) error {
	if err := replaceBinary(tmpPath, exePath); err != nil {
		kfRemoveTempAfterFailedReplace(tmpPath, exePath)
		return fmt.Errorf("replace binary: %w", err)
	}
	return nil
}

func kfRemoveTempAfterFailedReplace(tmpPath, exePath string) {
	if _, err := os.Stat(exePath); err != nil {
		return
	}
	_ = os.Remove(tmpPath)
}
