//go:build windows

package daemon

// Detection assumes the daemon runs in an interactive user session. A daemon
// installed as a Windows service (SYSTEM) would read SYSTEM's HKCU and
// LOCALAPPDATA, so the app would be silently missed rather than reported as an
// error. Service mode is out of scope; if it is ever added, this file needs a
// machine-wide (HKLM / ProgramData) fingerprint.

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

// HKCU only: the installer is per-user. The subkey GUID is derived from the
// appId (see kfDesktopUninstallGUID); we read it directly first and only
// enumerate when that key is absent, so an appId change still matches by
// DisplayName.
const kfDesktopUninstallRoot = `Software\Microsoft\Windows\CurrentVersion\Uninstall`

// defaultDetectEnv wires the real readers. Kept separate from detectInstall so
// the decision logic stays a pure function (spec §3.5).
func defaultDetectEnv() DetectEnv {
	home, _ := os.UserHomeDir()
	return DetectEnv{
		GOOS:         "windows",
		Home:         home,
		LocalAppData: os.Getenv("LOCALAPPDATA"),
		Getenv:       os.Getenv,
		Stat: func(path string) (bool, error) {
			_, err := os.Stat(path)
			return err == nil, err
		},
		ReadUninstallEntry:   readUninstallEntryWindows,
		ListUninstallEntries: listUninstallEntriesWindows,
		ReadExeVersion:       readExeVersionWindows,
		ReadFile:             os.ReadFile,
	}
}

// readUninstallEntryWindows reads the deterministic appId-derived subkey
// directly. Any open/read failure means "absent" — the caller then enumerates.
func readUninstallEntryWindows(name string) (UninstallEntry, bool) {
	key, err := registry.OpenKey(registry.CURRENT_USER, kfDesktopUninstallRoot+`\`+name, registry.READ)
	if err != nil {
		return UninstallEntry{}, false
	}
	defer key.Close()
	return uninstallEntryFromKey(key), true
}

func listUninstallEntriesWindows() ([]UninstallEntry, error) {
	root, err := registry.OpenKey(registry.CURRENT_USER, kfDesktopUninstallRoot, registry.READ)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	names, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return nil, err
	}
	entries := make([]UninstallEntry, 0, len(names))
	for _, name := range names {
		key, err := registry.OpenKey(registry.CURRENT_USER, kfDesktopUninstallRoot+`\`+name, registry.READ)
		if err != nil {
			continue
		}
		entry := uninstallEntryFromKey(key)
		key.Close()
		if entry.DisplayName == "" {
			continue
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func uninstallEntryFromKey(key registry.Key) UninstallEntry {
	displayName, _, _ := key.GetStringValue("DisplayName")
	displayVersion, _, _ := key.GetStringValue("DisplayVersion")
	installLocation, _, _ := key.GetStringValue("InstallLocation")
	return UninstallEntry{
		DisplayName:     displayName,
		DisplayVersion:  displayVersion,
		InstallLocation: installLocation,
	}
}

var (
	kfVersionDLL              = syscall.NewLazyDLL("version.dll")
	kfGetFileVersionInfoSizeW = kfVersionDLL.NewProc("GetFileVersionInfoSizeW")
	kfGetFileVersionInfoW     = kfVersionDLL.NewProc("GetFileVersionInfoW")
	kfVerQueryValueW          = kfVersionDLL.NewProc("VerQueryValueW")
)

// readExeVersionWindows returns the PE FileVersion as "a.b.c.d". false means the
// file has no version resource (or is unreadable) — never "not installed".
func readExeVersionWindows(path string) (string, bool) {
	utf16Path, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return "", false
	}
	size, _, _ := kfGetFileVersionInfoSizeW.Call(uintptr(unsafe.Pointer(utf16Path)), 0)
	if size == 0 {
		return "", false
	}
	buf := make([]byte, size)
	if ok, _, _ := kfGetFileVersionInfoW.Call(
		uintptr(unsafe.Pointer(utf16Path)), 0, uintptr(size), uintptr(unsafe.Pointer(&buf[0])),
	); ok == 0 {
		return "", false
	}

	root, err := syscall.UTF16PtrFromString(`\`)
	if err != nil {
		return "", false
	}
	var block unsafe.Pointer
	var blockLen uint32
	if ok, _, _ := kfVerQueryValueW.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(root)),
		uintptr(unsafe.Pointer(&block)),
		uintptr(unsafe.Pointer(&blockLen)),
	); ok == 0 || block == nil || blockLen < 16 {
		return "", false
	}

	// VS_FIXEDFILEINFO: dwSignature, dwStrucVersion, dwFileVersionMS, dwFileVersionLS.
	info := (*[4]uint32)(block)
	ms, ls := info[2], info[3]
	return fmt.Sprintf("%d.%d.%d.%d", ms>>16, ms&0xffff, ls>>16, ls&0xffff), true
}
