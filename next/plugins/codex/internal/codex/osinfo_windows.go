//go:build windows

package codex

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

func detectHostOSLabel() string {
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

func hostSandbox() string {
	return "windows_sandbox"
}

// legacyHostOSLabel is the former reading (osinfo_legacy.go), unchanged here.
func legacyHostOSLabel() string { return detectHostOSLabel() }
