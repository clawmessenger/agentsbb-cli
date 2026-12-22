//go:build ignore

// 把 CLI（以及 rc-hub 平台的 hub/bridge）打 tar.gz。
//
// Windows 自带的 bsdtar 没有 unix 权限位概念，会把成员一律写成 0666，官方
// 手动下载解压后就 Permission denied。这里显式写 0755，和 GoReleaser 在
// 官方渠道的做法一致（它的 builds_info mode 恒为 0755）。
//
// 用法: go run scripts/kf_tar.go <out.tar.gz> <file>...
//
// 成员名用 filepath.Base：归档根目录直放，与 update 的白名单 filepath.Base
// 匹配方式保持一致。
package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: kf_tar.go <out.tar.gz> <file>...")
		os.Exit(2)
	}
	if err := pack(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "kf_tar: %v\n", err)
		os.Exit(1)
	}
}

func pack(outPath string, srcPaths []string) (err error) {
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()

	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)
	defer func() {
		if cerr := tw.Close(); err == nil {
			err = cerr
		}
		if cerr := gz.Close(); err == nil {
			err = cerr
		}
	}()

	for _, srcPath := range srcPaths {
		info, err := os.Stat(srcPath)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", srcPath)
		}
		src, err := os.Open(srcPath)
		if err != nil {
			return err
		}
		header := &tar.Header{
			Name:     filepath.Base(srcPath),
			Mode:     0o755,
			Size:     info.Size(),
			ModTime:  info.ModTime(),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(header); err != nil {
			_ = src.Close()
			return err
		}
		if _, err := io.Copy(tw, src); err != nil {
			_ = src.Close()
			return err
		}
		if err := src.Close(); err != nil {
			return err
		}
	}
	return nil
}
