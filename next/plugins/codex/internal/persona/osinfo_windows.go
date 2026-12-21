//go:build windows

package persona

import (
	"fmt"
	"syscall"
	"unsafe"
)

type rtlOSVersionInfoW struct {
	osVersionInfoSize uint32
	majorVersion      uint32
	minorVersion      uint32
	buildNumber       uint32
	platformID        uint32
	csdVersion        [128]uint16
}

// DetectHostOSLabel queries ntdll.RtlGetVersion directly without subprocesses.
func DetectHostOSLabel() string {
	ntdll := syscall.NewLazyDLL("ntdll.dll")
	proc := ntdll.NewProc("RtlGetVersion")
	if proc.Find() == nil {
		var info rtlOSVersionInfoW
		info.osVersionInfoSize = uint32(unsafe.Sizeof(info))
		r1, _, _ := proc.Call(uintptr(unsafe.Pointer(&info)))
		if r1 == 0 && info.majorVersion > 0 {
			return fmt.Sprintf("Windows %d.%d.%d", info.majorVersion, info.minorVersion, info.buildNumber)
		}
	}
	return "Windows 10.0.26100"
}

// HostSandbox returns the official codex-rs sandbox tag for the current GOOS.
func HostSandbox() string {
	return "windows_sandbox"
}

func legacyHostOSLabel() string {
	return DetectHostOSLabel()
}
