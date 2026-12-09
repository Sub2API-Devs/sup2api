package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// sdkPkg is the package whose build-time variables carry key and version.
const sdkPkg = "github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"

// binaryName returns the runtime binary name for an OS. The manifest
// template is runtimes/{os}-{arch}/plugin; Windows (dev mode only) needs the
// .exe suffix to be executable.
func binaryName(goos string) string {
	if goos == "windows" {
		return "plugin.exe"
	}
	return "plugin"
}

// cmdBuild cross-compiles the plugin in --dir into
// <out>/runtimes/{os}-{arch}/plugin, injecting key and version from the
// effective manifest via -ldflags -X.
func cmdBuild(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("build", stderr)
	dir := fs.String("dir", ".", "plugin directory (Go main package + manifest.json)")
	out := fs.String("out", "", "output directory (default: --dir); binaries go to <out>/runtimes/{os}-{arch}/")
	dev := fs.Bool("dev", false, "also build for the local platform ("+runtime.GOOS+"/"+runtime.GOARCH+")")
	tags := fs.String("tags", "", "comma-separated Go build tags")
	overlay := fs.String("overlay", "", "overlay directory (manifest.json / manifest.patch.json override)")
	platforms := fs.String("platforms", "", "comma-separated os/arch list (default: the local platform; a package carries one, see pack --platform)")
	pkg := fs.String("pkg", ".", "main package, relative to --dir")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	absDir, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	ov, err := resolveOverlay(absDir, *overlay)
	if err != nil {
		return err
	}
	_, m, err := effectiveManifest(absDir, ov)
	if err != nil {
		return err
	}
	outDir := *out
	if outDir == "" {
		outDir = absDir
	}
	if outDir, err = filepath.Abs(outDir); err != nil {
		return err
	}
	targets := []string{runtime.GOOS + "/" + runtime.GOARCH}
	if *platforms != "" {
		targets = splitList(*platforms)
	}
	if *dev {
		local := runtime.GOOS + "/" + runtime.GOARCH
		found := false
		for _, t := range targets {
			found = found || t == local
		}
		if !found {
			targets = append(append([]string{}, targets...), local)
		}
	}
	for _, w := range unstableImports(absDir, *pkg, splitList(*tags), targets) {
		fmt.Fprintln(stderr, "warning:", w)
	}
	bins, err := buildRuntimes(absDir, outDir, m.Key, m.Version, targets, splitList(*tags), *pkg, stderr)
	for _, bin := range bins {
		fmt.Fprintln(stdout, bin)
	}
	return err
}

// buildRuntimes compiles the main package pkg of dir for every os/arch
// target into <outDir>/runtimes/{os}-{arch}/, with key and version injected.
// It returns the binaries built so far.
func buildRuntimes(dir, outDir, key, version string, targets, tags []string, pkg string, stderr io.Writer) ([]string, error) {
	ldflags := fmt.Sprintf("-s -w -X %s.buildKey=%s -X %s.buildVersion=%s", sdkPkg, key, sdkPkg, version)
	var bins []string
	for _, t := range targets {
		goos, goarch, ok := strings.Cut(t, "/")
		if !ok || goos == "" || goarch == "" {
			return bins, fmt.Errorf("bad platform %q (want os/arch)", t)
		}
		bin := filepath.Join(outDir, "runtimes", goos+"-"+goarch, binaryName(goos))
		if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
			return bins, err
		}
		goArgs := []string{"build", "-trimpath", "-ldflags", ldflags, "-o", bin}
		if len(tags) > 0 {
			goArgs = append(goArgs, "-tags", strings.Join(tags, ","))
		}
		goArgs = append(goArgs, pkg)
		cmd := exec.Command("go", goArgs...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
		cmd.Stdout = stderr
		cmd.Stderr = stderr
		fmt.Fprintf(stderr, "building %s %s for %s/%s\n", key, version, goos, goarch)
		if err := cmd.Run(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				return bins, fmt.Errorf("go build for %s failed", t)
			}
			return bins, err
		}
		bins = append(bins, bin)
	}
	return bins, nil
}

// canonPkg is the internal IR of the conversion library. The core changes it
// freely between releases; a plugin converts through sdk/irconv and
// sdk/pluginsdk/converter, whose API only grows.
const canonPkg = "github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"

// listedPackage is what unstableImports reads of `go list -deps -json`.
type listedPackage struct {
	ImportPath string
	Imports    []string
	DepOnly    bool
	Module     *struct{ Path string }
}

func (p listedPackage) module() string {
	if p.Module == nil {
		return ""
	}
	return p.Module.Path
}

// unstableImports returns one warning per package of the plugin's own module
// that imports canonPkg in the build for one of the os/arch targets: a file
// only one target compiles counts. The SDK's stable packages import it too,
// so only the plugin's direct imports count. A package list that cannot be
// read gives no warnings: the build that follows reports what is wrong.
func unstableImports(dir, pkg string, tags, targets []string) []string {
	var warnings []string
	for _, t := range targets {
		goos, goarch, _ := strings.Cut(t, "/")
		for _, p := range canonImporters(dir, pkg, tags, goos, goarch) {
			warnings = append(warnings, p+" imports "+canonPkg+": the internal IR is not a stable API and changes with the core; use sdk/irconv and sdk/pluginsdk/converter")
		}
	}
	slices.Sort(warnings)
	return slices.Compact(warnings)
}

// canonImporters lists the packages of the module of the main package pkg
// that import canonPkg when built for goos/goarch.
func canonImporters(dir, pkg string, tags []string, goos, goarch string) []string {
	args := []string{"list", "-deps", "-json=ImportPath,Imports,DepOnly,Module"}
	if len(tags) > 0 {
		args = append(args, "-tags", strings.Join(tags, ","))
	}
	cmd := exec.Command("go", append(args, pkg)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var pkgs []listedPackage
	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var p listedPackage
		if dec.Decode(&p) != nil {
			return nil
		}
		pkgs = append(pkgs, p)
	}
	main := slices.IndexFunc(pkgs, func(p listedPackage) bool { return !p.DepOnly })
	if main < 0 {
		return nil
	}
	own := pkgs[main].module()
	var importers []string
	for _, p := range pkgs {
		if p.module() == own && slices.ContainsFunc(p.Imports, isCanon) {
			importers = append(importers, p.ImportPath)
		}
	}
	return importers
}

func isCanon(importPath string) bool {
	return importPath == canonPkg || strings.HasPrefix(importPath, canonPkg+"/")
}
