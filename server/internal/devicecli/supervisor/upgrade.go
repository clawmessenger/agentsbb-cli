package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	deviceapi "github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/api"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/selfupdate"
	"github.com/clawmessenger/agentsbb-cli/server/internal/devicecli/state"
)

const (
	DefaultUpgradeIdle          = 300 * time.Second
	DefaultUpgradeQuietPolls    = 3
	DefaultUpgradeReportRetries = 5
)

type pendingUpgradeReport struct {
	Status      string
	ErrorCode   string
	ErrorDetail string
	Attempts    int
}

type inflightUpgrade struct {
	Generation    int    `json:"generation"`
	TargetVersion string `json:"targetVersion"`
	Phase         string `json:"phase"`
}

func (s *Supervisor) markActivity() {
	atomic.StoreInt64(&s.lastActivityAt, time.Now().UnixNano())
}

func (s *Supervisor) requestShutdown() {
	s.shutdownOnce.Do(func() { close(s.shutdownCh) })
}

// SplitPlatformTag splits tags such as "win32-x64" into platform and arch.
func SplitPlatformTag(tag string) (string, string) {
	idx := strings.LastIndex(tag, "-")
	if idx <= 0 || idx == len(tag)-1 {
		return tag, ""
	}
	return tag[:idx], tag[idx+1:]
}

func (s *Supervisor) platformSupportsUpgrade() bool {
	platform, arch := SplitPlatformTag(s.opts.Platform)
	return selfupdate.AssetNameForPlatform(platform, arch) != ""
}

func (s *Supervisor) upgradeTargetPath() string {
	if s.opts.UpgradeTarget != "" {
		return s.opts.UpgradeTarget
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return exe
}

func (s *Supervisor) upgradeInflightPath() string {
	if s.opts.UpgradeInflightPath != "" {
		return s.opts.UpgradeInflightPath
	}
	return filepath.Join(state.StateHome(), "upgrade-inflight.json")
}

func (s *Supervisor) upgradeHTTPClient() *http.Client {
	if s.opts.UpgradeHTTPClient != nil {
		return s.opts.UpgradeHTTPClient
	}
	return &http.Client{Timeout: 5 * time.Minute}
}

func (s *Supervisor) readInflight() *inflightUpgrade {
	data, err := os.ReadFile(s.upgradeInflightPath())
	if err != nil {
		return nil
	}
	var record inflightUpgrade
	if json.Unmarshal(data, &record) != nil || record.Generation <= 0 || record.TargetVersion == "" {
		return nil
	}
	if record.Phase != "restarting" {
		record.Phase = "applying"
	}
	return &record
}

func (s *Supervisor) writeInflight(record inflightUpgrade) {
	path := s.upgradeInflightPath()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.logf("supervisor: could not record in-flight upgrade: %v\n", err)
		return
	}
	data, err := json.Marshal(record)
	if err != nil {
		s.logf("supervisor: could not record in-flight upgrade: %v\n", err)
		return
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		s.logf("supervisor: could not record in-flight upgrade: %v\n", err)
	}
}

func (s *Supervisor) clearInflight() {
	_ = os.Remove(s.upgradeInflightPath())
}

func (s *Supervisor) clearInflightIfMatchesLocked(generation int) {
	if inflight := s.readInflight(); inflight != nil && inflight.Generation == generation {
		s.clearInflight()
	}
}

func (s *Supervisor) clearInflightIfMatches(generation int) {
	s.upgradeMu.Lock()
	defer s.upgradeMu.Unlock()
	s.clearInflightIfMatchesLocked(generation)
}

func (s *Supervisor) reportUpgrade(generation int, status, errorCode, errorDetail string) bool {
	if s.opts.API == nil {
		return false
	}
	if len(errorDetail) > 800 {
		errorDetail = errorDetail[:800]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	err := s.opts.API.ReportDeviceUpgrade(ctx, s.opts.NodeID, s.opts.CredentialID, s.opts.DeviceSecret, deviceapi.DeviceUpgradeReport{
		Generation:       generation,
		Status:           status,
		ErrorCode:        errorCode,
		ErrorDetail:      errorDetail,
		ReportedVersion:  s.opts.Version,
		ReportedPlatform: s.opts.Platform,
		ReportedHostname: s.opts.Hostname,
		InstallDir:       s.opts.InstallDir,
	})
	s.upgradeMu.Lock()
	defer s.upgradeMu.Unlock()
	if err == nil {
		delete(s.pendingReports, generation)
		if status == "succeeded" || status == "failed" {
			s.clearInflightIfMatchesLocked(generation)
		}
		return true
	}
	s.logf("supervisor: upgrade report failed: %v\n", err)
	previous := s.pendingReports[generation]
	s.pendingReports[generation] = pendingUpgradeReport{
		Status: status, ErrorCode: errorCode, ErrorDetail: errorDetail, Attempts: previous.Attempts + 1,
	}
	return false
}

func (s *Supervisor) flushPendingReports() {
	s.upgradeMu.Lock()
	type item struct {
		generation int
		report     pendingUpgradeReport
	}
	items := make([]item, 0, len(s.pendingReports))
	for generation, report := range s.pendingReports {
		if report.Attempts >= s.opts.upgradeReportRetries {
			delete(s.pendingReports, generation)
			s.logf("supervisor: giving up on upgrade report %d/%s after %d attempts\n", generation, report.Status, report.Attempts)
			continue
		}
		items = append(items, item{generation: generation, report: report})
	}
	s.upgradeMu.Unlock()
	for _, entry := range items {
		s.reportUpgrade(entry.generation, entry.report.Status, entry.report.ErrorCode, entry.report.ErrorDetail)
	}
}

func (s *Supervisor) finishInflightUpgrade() {
	inflight := s.readInflight()
	if inflight == nil {
		return
	}
	if inflight.TargetVersion == s.opts.Version {
		s.reportUpgrade(inflight.Generation, "succeeded", "", "")
		return
	}
	s.reportUpgrade(inflight.Generation, "failed", "restart_failed",
		fmt.Sprintf("expected %s on disk but this process runs %s", inflight.TargetVersion, s.opts.Version))
}

func (s *Supervisor) executeUpgrade(intent deviceapi.DeviceUpgradeIntent) {
	defer func() {
		s.upgradeMu.Lock()
		s.upgrading = false
		s.upgradeMu.Unlock()
	}()
	if intent.TargetVersion == s.opts.Version {
		s.reportUpgrade(intent.Generation, "succeeded", "", "")
		return
	}
	s.writeInflight(inflightUpgrade{Generation: intent.Generation, TargetVersion: intent.TargetVersion, Phase: "applying"})
	s.logf("supervisor: upgrading to %s (generation %d)\n", intent.TargetVersion, intent.Generation)
	target := s.upgradeTargetPath()
	lastReportedStage := ""
	plan := selfupdate.MirrorPlan{
		Version: intent.TargetVersion, AssetName: intent.AssetName,
		Sha256: intent.SHA256, Mirrors: intent.Mirrors,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	staged, err := selfupdate.StageUpdateFromMirrors(ctx, s.upgradeHTTPClient(), plan, target, s.opts.ServerURL, func(stage, source string) {
		if stage == lastReportedStage {
			return
		}
		lastReportedStage = stage
		s.reportUpgrade(intent.Generation, stage, "", "")
	})
	if err != nil {
		errorCode := "download_failed"
		if strings.Contains(strings.ToLower(err.Error()), "checksum mismatch") {
			errorCode = "checksum_mismatch"
		}
		s.logf("supervisor: upgrade download failed: %v\n", err)
		s.reportUpgrade(intent.Generation, "failed", errorCode, err.Error())
		s.clearInflightIfMatches(intent.Generation)
		return
	}
	s.logf("supervisor: staged %s from %s (%d bytes), swapping in place\n", staged.Version, staged.Source, staged.Bytes)
	platform, _ := SplitPlatformTag(s.opts.Platform)
	applied := selfupdate.ApplyStagedUpdate(target, platform)
	if !applied.Applied {
		if healed := selfupdate.HealInstall(target); healed.Healed {
			from := healed.Staged
			if from == "" {
				from = healed.From
			}
			s.logf("supervisor: swap failed, restored %s from %s\n", target, from)
		}
		reason := applied.Reason
		if reason == "" {
			reason = "applyStagedUpdate refused the swap"
		}
		s.reportUpgrade(intent.Generation, "failed", "swap_failed", reason)
		return
	}
	s.writeInflight(inflightUpgrade{Generation: intent.Generation, TargetVersion: intent.TargetVersion, Phase: "restarting"})
	s.reportUpgrade(intent.Generation, "restarting", "", "")
	relaunch := s.opts.Relaunch
	if relaunch == nil {
		relaunch = ExecRelaunch
	}
	if err := relaunch(target, os.Getpid(), s.opts.Model, s.opts.Workdir); err != nil {
		s.reportUpgrade(intent.Generation, "failed", "restart_failed", err.Error())
		return
	}
	s.requestShutdown()
}

func (s *Supervisor) deviceQuietLocked() bool {
	if time.Since(time.Unix(0, atomic.LoadInt64(&s.lastActivityAt))) < s.opts.upgradeIdle {
		s.quietPolls = 0
		return false
	}
	s.quietPolls++
	return s.quietPolls >= s.opts.upgradeQuietPolls
}

func (s *Supervisor) handleUpgradeIntent(intent *deviceapi.DeviceUpgradeIntent) {
	if intent == nil {
		return
	}
	s.upgradeMu.Lock()
	if s.upgrading || intent.Generation <= s.claimedGeneration {
		s.upgradeMu.Unlock()
		return
	}
	if !s.platformSupportsUpgrade() {
		s.claimedGeneration = intent.Generation
		s.upgradeMu.Unlock()
		s.reportUpgrade(intent.Generation, "failed", "platform_unsupported",
			fmt.Sprintf("本机平台 %s 不在发布矩阵里（支持 win32-x64 / linux-x64 / linux-arm64 / darwin-arm64）", s.opts.Platform))
		return
	}
	if !intent.Force && !s.deviceQuietLocked() {
		if s.waitingGeneration != intent.Generation {
			s.waitingGeneration = intent.Generation
			s.upgradeMu.Unlock()
			s.reportUpgrade(intent.Generation, "waiting_idle", "", "")
			return
		}
		s.upgradeMu.Unlock()
		return
	}
	s.claimedGeneration = intent.Generation
	s.upgrading = true
	s.upgradeMu.Unlock()
	copied := *intent
	copied.Mirrors = append([]string(nil), intent.Mirrors...)
	go s.executeUpgrade(copied)
}

// ExecRelaunch spawns the detached __relaunch helper from the installed exe.
func ExecRelaunch(target string, waitPID int, model, workdir string) error {
	args := []string{"__relaunch", "--wait-pid", strconv.Itoa(waitPID), "--target", target}
	if model != "" {
		args = append(args, "--model", model)
	}
	if workdir != "" {
		args = append(args, "--workdir", workdir)
	}
	cmd := exec.Command(target, args...)
	logPath := filepath.Join(filepath.Dir(target), "relaunch.log")
	if logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
		defer logFile.Close()
	}
	cmd.Stdin = nil
	cmd.SysProcAttr = relaunchSysProcAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
