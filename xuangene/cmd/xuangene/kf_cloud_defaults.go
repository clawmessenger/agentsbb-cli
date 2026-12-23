package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// kf_cloud_defaults.json 在构建期通过 go:embed 固化进二进制，作为
// `xuangene setup`（cloud）的出厂默认地址。私有部署 fork 不连官方云，
// 部署方修改该 JSON 后重新 build 即可，打包脚本无需改动。
//
//go:embed kf_cloud_defaults.json
var cloudDefaultsJSON []byte

var (
	cloudDefaultsOnce sync.Once
	cloudDefaultsVal  struct {
		ServerURL string `json:"server_url"`
		AppURL    string `json:"app_url"`
	}
	cloudDefaultsErr error
)

// cloudDefaults returns the default server/app URLs for `xuangene setup`.
// Resolution order:
//
//  1. Fetch /config from the cloud config base (KFCloudConfigBase: env
//     override > baked default > site default) so each deployment can set its
//     own URLs without rebuilding the binary.
//  2. Otherwise fall back to the build-time embedded kf_cloud_defaults.json.
//
// The network lookup uses a short timeout and never fails hard: if the server
// is unreachable or returns an invalid payload, the embedded JSON is used.
func cloudDefaults() (string, string, error) {
	if base := cli.KFCloudConfigBase(); base != "" {
		if serverURL, appURL, ok := fetchCloudDefaultsFrom(base); ok {
			return serverURL, appURL, nil
		}
	}

	cloudDefaultsOnce.Do(func() {
		if err := json.Unmarshal(cloudDefaultsJSON, &cloudDefaultsVal); err != nil {
			cloudDefaultsErr = fmt.Errorf("parse embedded kf_cloud_defaults.json: %w", err)
			return
		}
		if cloudDefaultsVal.ServerURL == "" || cloudDefaultsVal.AppURL == "" {
			cloudDefaultsErr = fmt.Errorf("kf_cloud_defaults.json: server_url and app_url must be non-empty")
		}
	})
	return cloudDefaultsVal.ServerURL, cloudDefaultsVal.AppURL, cloudDefaultsErr
}

func fetchCloudDefaultsFrom(releaseBase string) (string, string, bool) {
	configURL := strings.TrimSuffix(releaseBase, "/releases") + "/config"
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(configURL)
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", false
	}
	var payload struct {
		ServerURL string `json:"server_url"`
		AppURL    string `json:"app_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", "", false
	}
	if payload.ServerURL == "" || payload.AppURL == "" {
		return "", "", false
	}
	return payload.ServerURL, payload.AppURL, true
}
