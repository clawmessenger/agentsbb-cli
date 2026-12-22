//go:build windows

package cli

func kfMoveUpdateFileImpl(src, dst string) error {
	return kfMoveOrCopy(src, dst)
}

func kfPrecheckStagedBinary(path string) error {
	return kfValidateDownloadedBinary(path)
}
