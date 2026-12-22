package main

// 犇马「璇玑工作台」扩展的前置契约（设计 §13.2、实施计划 Task 1）：
// `daemon status --output json` 追加 ok / started_at / binary / autostart，
// 只增不改。判定口径集中在这里，面板只搬运、不自己推断版本来源。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/xuangene/xuangene/server/internal/cli"
)

// kfDaemonProbeTimeout 是 daemon 探测的硬上限。serviceRequest 单次 20 秒，
// 僵死的 daemon 不能把预算耗光（设计 §13.2 的 A16）。
const kfDaemonProbeTimeout = 3 * time.Second

// kfBuildRelease 是 build 的兜底判据：两个以上纯数字段、没有 - 后缀才算
// release。只有构建期没注入 buildKind 时才会走到这里。
var kfBuildRelease = regexp.MustCompile(`^\d+(\.\d+){2,}$`)

var errKfDaemonTimeout = errors.New("daemon status probe timed out")

// kfBinary 是 §13.1 的取值域，字段名与 CLI JSON 契约一致（下划线）。
type kfBinary struct {
	Path             string `json:"path"`
	InstalledVersion string `json:"installed_version"`
	Build            string `json:"build"`
	ManagedBy        string `json:"managed_by"`
	OS               string `json:"os"`
	Arch             string `json:"arch"`
}

type kfAutostart struct {
	State  string `json:"state"`
	Method string `json:"method"`
	Detail string `json:"detail"`
}

// 注入点：测试里全部替换，不真跑 dpkg、不等真 daemon。
var (
	kfExecutablePath     = kfResolveExecutable
	kfPackageOwnerLookup = kfPackageOwnerFromOS
	kfInstallRecordPath  = kfDefaultInstallRecordPath
	kfAutostartProbe     = kfAutostartStatus
	kfDaemonProbe        = func(profile string) (map[string]any, error) {
		return kfProbeDaemonHealth(kfDaemonStatusPort(profile))
	}
)

// kfResolveExecutable 返回实际被执行的绝对路径。os.Executable 报的是启动这个
// 进程的那条路径，比 exec.LookPath 准——我们就是那个二进制。软链要解开，
// 否则 managed_by 探测的是链接而不是真正的文件。
func kfResolveExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(exe)
	if err != nil {
		// 二进制已被替换/删除：解析不到真实文件时，报实际执行的那条更接近真相。
		return exe, nil
	}
	return resolved, nil
}

// kfDefaultInstallRecordPath 是我们自己安装时留下的记录位置。今天只有
// workbench service（Task 6）会写它；没这个文件是正常状态。
func kfDefaultInstallRecordPath() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "xuangene", "install.json")
}

// kfBinaryInfo 汇总「装在哪、哪个版本、谁装的、什么平台」。
func kfBinaryInfo() kfBinary {
	path, err := kfExecutablePath()
	if err != nil {
		// 拿不到路径时留空：面板按 §13.4 渲染「未安装」，而不是编一条路径。
		path = ""
	}
	b := kfBinary{
		Path:             path,
		InstalledVersion: version,
		Build:            kfBuildKind(version),
		OS:               kfOSName(runtime.GOOS),
		Arch:             runtime.GOARCH,
	}
	if path == "" {
		b.ManagedBy = "unknown"
		return b
	}
	owner, lookupErr := kfPackageOwnerLookup(runtime.GOOS, path)
	switch {
	case owner != "":
		b.ManagedBy = "package"
	case lookupErr == nil:
		// 探测跑过了、没有包归属。本地记录只作佐证（路径对不上说明记录在
		// 说另一个文件，不采信），结论仍是 download。
		b.ManagedBy = "download"
	case kfInstalledByUs(path):
		// 探测命令不存在（Arch/Alpine 这类没有 dpkg/rpm 的机器），但我们
		// 自己的安装记录钉住了这个路径：download 比 unknown 更准。
		b.ManagedBy = "download"
	default:
		b.ManagedBy = "unknown"
	}
	return b
}

// kfBuildKind 是 §13.1 的 build 判据。
//
// 构建期事实优先：正式包在 ldflags 里写 -X main.buildKind=release，dev/rc/带
// 哈希的构建留空或写 dev。靠版本号正则猜迟早会错（版本号刚从三段改到四段），
// 而猜错的方向是「正式包被判 dev → 永久没有升级入口」。
//
// 只有没注入时才退回正则：`dev`、`1.2.0-rc1`、带哈希或 -dirty 一律 dev，
// 永不参与「可更新」比较。
func kfBuildKind(v string) string {
	switch buildKind {
	case "release", "dev":
		return buildKind
	}
	if kfBuildRelease.MatchString(strings.TrimPrefix(v, "v")) {
		return "release"
	}
	return "dev"
}

// kfOSName 用 §13.1 的取值域，不是 runtime.GOOS 的 win32/darwin。
func kfOSName(goos string) string {
	switch goos {
	case "windows":
		return "windows"
	case "darwin":
		return "macos"
	default:
		return goos
	}
}

// kfPackageOwnerFromOS 探测二进制是否归属于系统包管理器。
// 返回 owner 非空 = 有归属；("", nil) = 命令跑过但没有归属；err = 探测命令
// 不存在，无法判断。
func kfPackageOwnerFromOS(goos, absPath string) (string, error) {
	if goos == "darwin" || goos == "linux" {
		// 与 internal/cli.MatchKnownBrewPrefix 共用一份前缀表，避免两处漂移。
		// 少了 linuxbrew 那条，Linux 上 brew 装的会被判成 download，面板
		// 就会给一个「升级」按钮去覆盖 brew 的二进制。
		if p := cli.MatchKnownBrewPrefix(absPath); p != "" {
			return "homebrew", nil
		}
	}

	switch goos {
	case "linux":
		ran := false
		for _, q := range [][]string{{"dpkg", "-S", absPath}, {"rpm", "-qf", absPath}} {
			out, err := exec.Command(q[0], q[1:]...).Output()
			if err == nil {
				if strings.TrimSpace(string(out)) != "" {
					return q[0], nil
				}
				ran = true
				continue
			}
			if errors.Is(err, exec.ErrNotFound) {
				continue
			}
			// 命令在，但没查到归属（dpkg/rpm 用退出码 1 表达）。
			ran = true
		}
		if ran {
			return "", nil
		}
		return "", exec.ErrNotFound
	case "darwin":
		return "", nil
	default:
		// Windows 没有包管理器归属这一层，unknown 归入 download。
		return "", nil
	}
}

// kfInstalledByUs 读本地安装记录并核对路径；路径变了就不采信。
func kfInstalledByUs(absPath string) bool {
	recordPath := kfInstallRecordPath()
	if recordPath == "" || absPath == "" {
		return false
	}
	raw, err := os.ReadFile(recordPath)
	if err != nil {
		return false
	}
	var record struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(raw, &record) != nil || record.Path == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(record.Path), filepath.Clean(absPath))
	}
	return filepath.Clean(record.Path) == filepath.Clean(absPath)
}

// kfAutostartInfo 复用既有 kfAutostartStatus，映射成四态 + method。
func kfAutostartInfo() kfAutostart {
	enabled, detail := kfAutostartProbe()
	a := kfAutostart{Method: "none", Detail: detail}
	switch {
	case enabled:
		a.State = "enabled"
		a.Method = kfAutostartMethod(runtime.GOOS, detail)
	case strings.HasPrefix(detail, "not supported"):
		a.State = "unsupported"
	case detail == "not registered" || strings.HasPrefix(detail, "not enabled"):
		a.State = "disabled"
	default:
		// 读不到 home 之类的探测失败：不能猜成 disabled。
		a.State = "unknown"
	}
	return a
}

func kfAutostartMethod(goos, detail string) string {
	switch goos {
	case "windows":
		return "run-key"
	case "darwin":
		return "launch-agent"
	case "linux":
		switch {
		case strings.HasPrefix(detail, "systemd user unit"):
			return "systemd-user"
		case strings.HasPrefix(detail, "XDG autostart entry"):
			return "xdg-autostart"
		}
	}
	return "none"
}

// kfDaemonStatusPort 与 daemonStatusHealthPort 同源：任务里由宿主注入端口，
// 否则按 profile 哈希。kfDaemonProbe 只拿到 profile，所以在这里重导一次
// （daemonStatusHealthPort 已经把注入值校验过了）。
func kfDaemonStatusPort(profile string) int {
	if inDaemonTaskIdentityContext() {
		if port, err := strconv.Atoi(strings.TrimSpace(os.Getenv("XUANGENE_DAEMON_PORT"))); err == nil && port > 0 {
			return port
		}
	}
	return healthPortForProfile(profile)
}

// kfProbeDaemonHealth 与 checkDaemonHealthOnPort 的唯一区别：能区分
// 「连不上」和「连上了但不回包」。后者必须报 unresponsive，不能让面板把
// 僵死的 daemon 当成没装。
func kfProbeDaemonHealth(port int) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), kfDaemonProbeTimeout)
	defer cancel()

	url := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		var timeout interface{ Timeout() bool }
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) {
			return nil, errKfDaemonTimeout
		}
		return map[string]any{"status": "stopped"}, nil
	}
	defer resp.Body.Close()

	var health map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		return nil, fmt.Errorf("daemon health is not JSON: %w", err)
	}
	return health, nil
}

// kfDaemonStatusDoc 拼出 §13.2 的文档。第二个返回值表示探测是否完成：
// 探测完成时 ok 为 true，即使 status 是 stopped（「问到了，没在跑」不是失败）。
//
// 存在性契约：pid / started_at / uptime / cli_version / profile / server_url /
// agents / workspaces 只在 running / starting 出现——不塞 null、不塞空串。
func kfDaemonStatusDoc(profile string) (map[string]any, bool) {
	health, err := kfProbeWithinDeadline(kfDaemonProbe, profile)
	if err != nil {
		doc := map[string]any{
			"ok":        false,
			"status":    "unresponsive",
			"code":      "daemon-timeout",
			"message":   err.Error(),
			"binary":    kfBinaryInfo(),
			"autostart": kfAutostartInfo(),
		}
		if !errors.Is(err, errKfDaemonTimeout) {
			doc["status"] = "unknown"
			doc["code"] = "daemon-probe-failed"
		}
		return doc, false
	}

	// 只增不改：daemon 自己报的键原样透传，缺什么不补。
	doc := map[string]any{"ok": true}
	for k, v := range health {
		doc[k] = v
	}
	if status, _ := doc["status"].(string); status == "" {
		doc["status"] = "unknown"
	}

	// 端口被别的 profile 的 daemon 占着：照旧报 stopped + port_conflict，
	// 只额外带上永远存在的三组键。
	port := kfDaemonStatusPort(profile)
	if daemonAlive(health) && !inDaemonTaskIdentityContext() {
		var conflict *daemonProfileMismatchError
		if errors.As(daemonIdentityMismatch(health, profile, port), &conflict) {
			return map[string]any{
				"ok":            true,
				"status":        "stopped",
				"port_conflict": conflict.statusJSON(),
				"binary":        kfBinaryInfo(),
				"autostart":     kfAutostartInfo(),
			}, true
		}
	}

	if status, _ := doc["status"].(string); status == "running" || status == "starting" {
		if startedAt := kfStartedAt(doc["uptime"]); startedAt != "" {
			doc["started_at"] = startedAt
		}
	}
	doc["binary"] = kfBinaryInfo()
	doc["autostart"] = kfAutostartInfo()
	return doc, true
}

// kfProbeWithinDeadline 给注入的探测加 3 秒硬上限：context 只能约束我们自己
// 发的 HTTP 请求，测到一半卡住的实现得靠这里兜底。
func kfProbeWithinDeadline(probe func(string) (map[string]any, error), profile string) (map[string]any, error) {
	type result struct {
		health map[string]any
		err    error
	}
	done := make(chan result, 1)
	go func() {
		health, err := probe(profile)
		done <- result{health: health, err: err}
	}()
	select {
	case r := <-done:
		return r.health, r.err
	case <-time.After(kfDaemonProbeTimeout):
		return nil, errKfDaemonTimeout
	}
}

// kfStartedAt 从 uptime 反推启动时刻。
//
// 注意：这是**反推**，不是 daemon 报的。daemon 的 /health 只给时长，没有绝对
// 启动时间；要拿到真值得改上游 HealthResponse，KF 足迹不值得为一个 ≤1s 的
// 误差扩大。RFC3339 UTC 是契约要求。
func kfStartedAt(uptime any) string {
	raw, _ := uptime.(string)
	d, err := time.ParseDuration(raw)
	if err != nil {
		return ""
	}
	return time.Now().UTC().Add(-d).Truncate(time.Second).Format(time.RFC3339)
}

// kfDaemonStatusJSON 打印单一 JSON 文档；探测失败时退出码非零，人类可读的
// 说明走 stderr。
func kfDaemonStatusJSON(profile string) error {
	doc, reachable := kfDaemonStatusDoc(profile)
	if err := cli.PrintJSON(os.Stdout, doc); err != nil {
		return err
	}
	if reachable {
		return nil
	}
	if code, _ := doc["code"].(string); code == "daemon-timeout" {
		fmt.Fprintf(os.Stderr, "Daemon did not answer within %s; it may be running but stuck.\n", kfDaemonProbeTimeout)
	} else {
		fmt.Fprintf(os.Stderr, "Could not probe the daemon: %v\n", doc["message"])
	}
	return errSilent
}
