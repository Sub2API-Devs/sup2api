//go:build windows

package agytest

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

var (
	launcherOnce  sync.Once
	launcherBytes []byte
	launcherErr   error
	pythonExePath string
)

func ensureLauncher() error {
	launcherOnce.Do(func() {
		pythonExePath, launcherErr = findWindowsPython()
		if launcherErr != nil {
			return
		}
		dir, err := os.MkdirTemp("", "agytest-launcher-*")
		if err != nil {
			launcherErr = err
			return
		}
		defer os.RemoveAll(dir)

		sysRoot := os.Getenv("SYSTEMROOT")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		src := fmt.Sprintf(windowsLauncherSource, pythonExePath, sysRoot)
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module agytestlauncher\n\ngo 1.24\n"), 0o600); err != nil {
			launcherErr = err
			return
		}
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o600); err != nil {
			launcherErr = err
			return
		}
		outExe := filepath.Join(dir, "launcher.exe")
		build := exec.Command("go", "build", "-o", outExe, ".")
		build.Dir = dir
		build.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			launcherErr = fmt.Errorf("build windows fake-agy launcher: %w\n%s", err, out)
			return
		}
		launcherBytes, launcherErr = os.ReadFile(outExe)
	})
	return launcherErr
}

func findWindowsPython() (string, error) {
	probe := `import encodings, os, sys; root = os.path.dirname(os.path.dirname(os.path.dirname(encodings.__file__))); exe = os.path.join(root, 'python.exe'); print(exe if os.path.exists(exe) else sys.executable)`
	for _, cand := range [][]string{
		{"py", "-3", "-c", probe},
		{"python", "-c", probe},
		{"python3", "-c", probe},
	} {
		out, err := exec.Command(cand[0], cand[1:]...).Output()
		if err == nil {
			if p := strings.TrimSpace(string(out)); p != "" {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("agytest: python3 interpreter not found")
}

func writeLauncher(t testing.TB, path string) {
	t.Helper()
	if strings.EqualFold(filepath.Ext(path), ".exe") {
		return
	}
	if err := ensureLauncher(); err != nil {
		t.Fatal(err)
	}
	exePath := path + ".exe"
	if st, err := os.Stat(exePath); err == nil && !st.IsDir() && st.Size() == int64(len(launcherBytes)) {
		return
	}
	if err := writeFileBytes(exePath, launcherBytes, 0o755); err != nil {
		t.Fatal(err)
	}
}

// PythonCommand builds an exec.Cmd invoking the resolved Python 3 interpreter on Windows.
func PythonCommand(t testing.TB, args ...string) *exec.Cmd {
	t.Helper()
	if err := ensureLauncher(); err != nil {
		t.Fatal(err)
	}
	return exec.Command(pythonExePath, append([]string{"-X", "utf8"}, args...)...)
}

const windowsLauncherSource = `package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

const (
	pythonBin  = %q
	systemRoot = %q
)

type jobObjectBasicLimitInfo struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInfo struct {
	BasicLimitInformation jobObjectBasicLimitInfo
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

func bindKillOnCloseJob() {
	k32 := syscall.NewLazyDLL("kernel32.dll")
	createJob := k32.NewProc("CreateJobObjectW")
	setInfo := k32.NewProc("SetInformationJobObject")
	assign := k32.NewProc("AssignProcessToJobObject")
	currentProc := k32.NewProc("GetCurrentProcess")

	job, _, _ := createJob.Call(0, 0)
	if job == 0 {
		return
	}
	var info jobObjectExtendedLimitInfo
	info.BasicLimitInformation.LimitFlags = 0x00002000 // JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, _, _ = setInfo.Call(job, 9, uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	self, _, _ := currentProc.Call()
	_, _, _ = assign.Call(job, self)
}

func main() {
	bindKillOnCloseJob()
	exe, err := os.Executable()
	if err != nil {
		os.Exit(127)
	}
	base := exe
	if len(base) > 4 && strings.EqualFold(base[len(base)-4:], ".exe") {
		base = base[:len(base)-4]
	}
	if st, err := os.Stat(base); err != nil || st.IsDir() {
		os.Exit(127)
	}
	_ = os.Chdir(os.TempDir())

	boot := "import runpy, sys\n" +
		"if hasattr(sys.stdout, 'reconfigure'): sys.stdout.reconfigure(newline='\\n')\n" +
		"if hasattr(sys.stderr, 'reconfigure'): sys.stderr.reconfigure(newline='\\n')\n" +
		"sys.argv = [sys.argv[1]] + sys.argv[2:]\n" +
		"runpy.run_path(sys.argv[0], run_name='__main__')\n"
	args := append([]string{"-X", "utf8", "-u", "-c", boot, base}, os.Args[1:]...)
	cmd := exec.Command(pythonBin, args...)
	cmd.Dir = os.TempDir()
	env := append([]string{}, os.Environ()...)
	hasSysRoot := false
	for _, kv := range env {
		if len(kv) >= 11 && strings.EqualFold(kv[:11], "SYSTEMROOT=") {
			hasSysRoot = true
			break
		}
	}
	if !hasSysRoot {
		env = append(env, "SYSTEMROOT="+systemRoot)
	}
	env = append(env, "PYTHONUTF8=1", "PYTHONIOENCODING=utf-8")
	cmd.Env = env
	parentStderr := os.Stderr
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		os.Exit(127)
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	if err := cmd.Start(); err != nil {
		os.Exit(127)
	}
	// Release parent stdin/stdout handles so child os.close(1) delivers immediate EOF.
	_ = os.Stdin.Close()
	_ = os.Stdout.Close()

	errDone := make(chan struct{})
	go func() {
		defer close(errDone)
		const prefixWarn = "Could not find platform independent libraries <prefix>"
		var head []byte
		buf := make([]byte, 4096)
		settled := false
		for {
			n, rErr := errPipe.Read(buf)
			if n > 0 {
				if settled {
					_, _ = parentStderr.Write(buf[:n])
				} else {
					head = append(head, buf[:n]...)
					if nl := bytes.IndexByte(head, '\n'); nl >= 0 {
						line := strings.TrimRight(string(head[:nl]), "\r")
						rest := head[nl+1:]
						if line != prefixWarn {
							_, _ = parentStderr.Write(head[:nl+1])
						}
						if len(rest) > 0 {
							_, _ = parentStderr.Write(rest)
						}
						head = nil
						settled = true
					} else if len(head) > len(prefixWarn)+4 {
						_, _ = parentStderr.Write(head)
						head = nil
						settled = true
					}
				}
			}
			if rErr != nil {
				if len(head) > 0 && strings.TrimSpace(string(head)) != prefixWarn {
					_, _ = parentStderr.Write(head)
				}
				if !errors.Is(rErr, io.EOF) {
					return
				}
				return
			}
		}
	}()

	waitErr := cmd.Wait()
	<-errDone
	_ = parentStderr.Close()
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			os.Exit(ee.ExitCode())
		}
		os.Exit(1)
	}
}
`
