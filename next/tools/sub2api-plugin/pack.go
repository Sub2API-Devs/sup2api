package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	runtimecontract "github.com/Sub2API-Devs/sup2api/next/runtime-contract"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pkgsig"
)

// PackageExt is the plugin package file extension.
const PackageExt = ".s2plugin"

// zipEpoch is the fixed modification time of package entries, so packing the
// same inputs yields the same bytes.
var zipEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Directories copied verbatim into the package.
var packDirs = []string{"migrations", "i18n", "assets"}

type packOptions struct {
	allowMissingUI     bool
	requireExecHelpers bool
	// platform is the platform key packed ("linux-amd64"); "" takes the one
	// platform below runtimes/.
	platform string
	// allPlatforms packs every platform below runtimes/ into one package:
	// a built-in package (or a local market's), not a store package.
	allPlatforms bool
	// execPlatforms limits requireExecHelpers to these platform keys
	// (allPlatforms only; nil: every platform packed).
	execPlatforms []string
}

// packed is a collected package.
type packed struct {
	files    map[string][]byte
	m        *manifest.Manifest
	platform string // "" for the shared files (--shared-only) and all
	all      bool   // every platform below runtimes/ (--all-platforms)
	warnings []string
}

// sharedSuffix ends the file name of a version's shared files (pack
// --shared-only): <key>-<version>-shared.tar.
const sharedSuffix = "-shared.tar"

// cmdPack collects the package files and writes an unsigned .s2plugin of one
// platform, or with --shared-only the files the platform packages of a
// version share.
func cmdPack(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("pack", stderr)
	dir := fs.String("dir", ".", "plugin directory")
	out := fs.String("out", "", "output file (.s2plugin)")
	outDir := fs.String("out-dir", "", "output directory; file name is <key>-<version>-<os>-<arch>.s2plugin (--shared-only: <key>-<version>"+sharedSuffix+")")
	runtimesDir := fs.String("runtimes", "", "directory containing runtimes/ (default: --dir)")
	overlay := fs.String("overlay", "", "overlay directory: manifest override plus extra/replacement files")
	platform := fs.String("platform", "", "os/arch to pack (a package carries one platform; default: the only one below runtimes/)")
	allPlatforms := fs.Bool("all-platforms", false, "pack every platform below runtimes/ into one <key>-<version>.s2plugin: a built-in package (build-demo.sh), not a store package")
	sharedOnly := fs.Bool("shared-only", false, "write only the files the platform packages share (everything but runtimes/) as a tar, for --shared")
	shared := fs.String("shared", "", "take everything but runtimes/ from this tar of pack --shared-only instead of --dir (no db check: it ran there)")
	allowMissingUI := fs.Bool("allow-missing-ui", false, "pack even when ui/native/dist is missing")
	requireExecHelpers := fs.Bool("require-exec-helpers", false, "fail when a declared exec scope.binaries helper is missing for the packed platform")
	execPlatforms := fs.String("exec-platforms", "", "with --all-platforms: the os/arch list whose helpers --require-exec-helpers requires (default all); otherwise deprecated, the packed platform is the one checked")
	skipDBCheck := fs.Bool("skip-db-check", false, "do not compare the GORM models with migrations/ (where no PostgreSQL is at hand)")
	if _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	if (*out == "") == (*outDir == "") {
		return fmt.Errorf("exactly one of --out or --out-dir is required")
	}
	if *sharedOnly && (*shared != "" || *platform != "") {
		return fmt.Errorf("--shared-only takes neither --shared nor --platform")
	}
	if *allPlatforms && (*platform != "" || *sharedOnly || *shared != "") {
		return fmt.Errorf("--all-platforms takes none of --platform, --shared-only, --shared")
	}
	if *shared != "" && *overlay != "" {
		return fmt.Errorf("--shared takes no --overlay: pass it to pack --shared-only, whose tar already holds it")
	}
	opts := packOptions{allowMissingUI: *allowMissingUI, requireExecHelpers: *requireExecHelpers, allPlatforms: *allPlatforms}
	if *platform != "" {
		var err error
		if opts.platform, err = parsePlatform(*platform); err != nil {
			return err
		}
	}
	if opts.allPlatforms {
		// One package of every platform: --exec-platforms names the
		// platforms whose helpers --require-exec-helpers requires.
		for _, p := range splitList(*execPlatforms) {
			key, err := parsePlatform(p)
			if err != nil {
				return err
			}
			opts.execPlatforms = append(opts.execPlatforms, key)
		}
	} else if err := checkExecPlatforms(splitList(*execPlatforms), opts.platform, stderr); err != nil {
		return err
	}
	ov, err := resolveOverlay(*dir, *overlay)
	if err != nil {
		return err
	}
	rt := *runtimesDir
	if rt == "" {
		rt = *dir
	}
	var pk *packed
	switch {
	case *sharedOnly:
		pk, err = collectShared(*dir, ov, opts)
	case *shared != "":
		pk, err = collectFromShared(*shared, rt, opts)
	default:
		pk, err = collectPackage(*dir, rt, ov, opts)
	}
	if err != nil {
		return err
	}
	if !*skipDBCheck && *shared == "" {
		// A plugin without GORM models (no internal/model) or without a
		// database has nothing to check. The overlay's migrations are packed,
		// so they are checked too.
		if err := dbCheck(*dir, ov, stderr); err != nil && !nothingToCheck(err) {
			return fmt.Errorf("db check: %w", err)
		}
	}
	for _, w := range pk.warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	dest := *out
	if dest == "" {
		dest = filepath.Join(*outDir, pk.fileName())
	}
	if *sharedOnly {
		err = writeSharedTar(dest, pk.files)
	} else {
		err = writePackageMode(dest, pk.files, true)
	}
	if err != nil {
		return err
	}
	what := pk.platform
	switch {
	case pk.all:
		what = strings.Join(runtimeDirs(pk.files), ", ")
	case what == "":
		what = "shared files"
	}
	fmt.Fprintf(stderr, "packed %s %s (%s): %d files\n", pk.m.Key, pk.m.Version, what, len(pk.files))
	fmt.Fprintln(stdout, dest)
	return nil
}

// fileName is the --out-dir file name: packageFileName, or for every
// platform in one package <key>-<version>.s2plugin.
func (pk *packed) fileName() string {
	if pk.all {
		return pk.m.Key + "-" + pk.m.Version + PackageExt
	}
	return packageFileName(pk.m, pk.platform)
}

// packageFileName is <key>-<version>-<os>-<arch>.s2plugin, or for the shared
// files (plat "") <key>-<version>-shared.tar.
func packageFileName(m *manifest.Manifest, plat string) string {
	if plat == "" {
		return m.Key + "-" + m.Version + sharedSuffix
	}
	return m.Key + "-" + m.Version + "-" + plat + PackageExt
}

// checkExecPlatforms accepts the deprecated --exec-platforms only when it
// names the packed platform.
func checkExecPlatforms(list []string, plat string, stderr io.Writer) error {
	if len(list) == 0 {
		return nil
	}
	fmt.Fprintln(stderr, "warning: --exec-platforms is deprecated: --require-exec-helpers checks the packed platform (--platform)")
	for _, s := range list {
		key, err := parsePlatform(s)
		if err != nil {
			return err
		}
		if plat == "" || key != plat {
			return fmt.Errorf("--exec-platforms %s: a package carries one platform; pass --platform %s", s, s)
		}
	}
	return nil
}

// collectPackage gathers package path -> content.
func collectPackage(dir, runtimesDir, overlay string, opts packOptions) (*packed, error) {
	pk, err := collectShared(dir, overlay, opts)
	if err != nil {
		return nil, err
	}
	if err := addTree(pk.files, filepath.Join(runtimesDir, "runtimes"), "runtimes", nil); err != nil {
		return nil, err
	}
	if err := addOverlayRuntimes(pk.files, overlay); err != nil {
		return nil, err
	}
	return pk, pk.checkPlatform(opts)
}

// collectShared gathers everything but runtimes/ and checks it.
func collectShared(dir, overlay string, opts packOptions) (*packed, error) {
	raw, m, err := effectiveManifest(dir, overlay)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{pkgsig.ManifestFile: raw}
	if err := addPluginFiles(files, dir, m); err != nil {
		return nil, err
	}
	if err := addOverlay(files, overlay); err != nil {
		return nil, err
	}
	if err := addSource(files, dir); err != nil {
		return nil, err
	}
	pk := &packed{files: files, m: m}
	return pk, pk.checkShared(opts)
}

// collectFromShared reads the shared tar and adds the runtimes.
func collectFromShared(sharedTar, runtimesDir string, opts packOptions) (*packed, error) {
	files, err := readSharedTar(sharedTar)
	if err != nil {
		return nil, err
	}
	m, err := parseManifest(files[pkgsig.ManifestFile])
	if err != nil {
		return nil, fmt.Errorf("%s: %w", sharedTar, err)
	}
	pk := &packed{files: files, m: m}
	if err := pk.checkShared(opts); err != nil {
		return nil, err
	}
	if err := addTree(files, filepath.Join(runtimesDir, "runtimes"), "runtimes", nil); err != nil {
		return nil, err
	}
	return pk, pk.checkPlatform(opts)
}

// addPluginFiles adds the plugin directory's packed trees and the icons.
func addPluginFiles(files map[string][]byte, dir string, m *manifest.Manifest) error {
	type tree struct {
		root, prefix string
		skip         func(rel string) bool
	}
	var trees []tree
	for _, d := range packDirs {
		trees = append(trees, tree{filepath.Join(dir, d), d, nil})
	}
	trees = append(trees,
		// ui/: everything except the native sources; native comes from its dist.
		tree{filepath.Join(dir, "ui"), "ui", func(rel string) bool { return rel == "native" || strings.HasPrefix(rel, "native/") }},
		tree{filepath.Join(dir, "ui", "native", "dist"), "ui/native", nil},
	)
	for _, t := range trees {
		if err := addTree(files, t.root, t.prefix, t.skip); err != nil {
			return err
		}
	}
	return addIcons(files, dir, m)
}

// addOverlay adds the overlay's files, which win, except the manifest
// override files and its runtimes/ (addOverlayRuntimes).
func addOverlay(files map[string][]byte, overlay string) error {
	if overlay == "" {
		return nil
	}
	return addTree(files, overlay, "", func(rel string) bool {
		return rel == overlayManifest || rel == overlayPatch || rel == "runtimes"
	})
}

// addOverlayRuntimes adds the overlay's runtimes/, which win.
func addOverlayRuntimes(files map[string][]byte, overlay string) error {
	if overlay == "" {
		return nil
	}
	return addTree(files, filepath.Join(overlay, "runtimes"), "runtimes", nil)
}

// addSource adds source.json: the digest of the plugin directory's sources
// (not the overlay's).
func addSource(files map[string][]byte, dir string) error {
	raw, err := sourceJSON(dir)
	files[sourceFile] = raw
	return err
}

// addIcons stores the plugin's and its account types' icon files.
func addIcons(files map[string][]byte, dir string, m *manifest.Manifest) error {
	icons := []string{m.Icon}
	for _, at := range m.AccountTypes {
		icons = append(icons, at.Icon)
	}
	for _, icon := range icons {
		if icon != "" && !strings.HasPrefix(icon, "text:") {
			b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(icon)))
			if err != nil {
				return fmt.Errorf("icon: %w", err)
			}
			files[icon] = b
		}
	}
	return nil
}

// addTree adds every regular file below root (if it exists) under prefix.
// Dot files are skipped.
func addTree(files map[string][]byte, root, prefix string, skip func(rel string) bool) error {
	st, err := os.Stat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a directory", root)
	}
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || (skip != nil && skip(rel)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[path.Join(prefix, rel)] = b
		return nil
	})
}

// checkShared verifies the manifest and the files it references, but the
// runtimes.
func (pk *packed) checkShared(opts packOptions) error {
	files, m := pk.files, pk.m
	// The manifest is held to the rules the installing host applies
	// (sdk/manifest/check), so a package that packs here also installs.
	invalid, warnings := checkManifest(m, files)
	if len(invalid) > 0 {
		return fmt.Errorf("invalid manifest: %s", strings.Join(invalid, "; "))
	}
	pk.warnings = append(pk.warnings, warnings...)
	if m.UI != nil && m.UI.Native != nil {
		if _, ok := files[m.UI.Native.Entry]; !ok {
			if !opts.allowMissingUI {
				return fmt.Errorf("native UI entry %s missing: build ui/native first (dist/) or pass --allow-missing-ui", m.UI.Native.Entry)
			}
			pk.warnings = append(pk.warnings, "native UI entry "+m.UI.Native.Entry+" missing (--allow-missing-ui)")
		}
	}
	if m.Database != nil {
		prefix := strings.TrimSuffix(m.Database.Migrations, "/") + "/"
		n := 0
		for p := range files {
			if strings.HasPrefix(p, prefix) && strings.HasSuffix(p, ".sql") {
				n++
			}
		}
		if n == 0 {
			return fmt.Errorf("missing package files: %s*.sql (database migrations)", prefix)
		}
	}
	return nil
}

// checkPlatform settles the one platform packed (with --all-platforms,
// every platform below runtimes/) and requires its plugin binary and, with
// --require-exec-helpers, its exec helpers.
func (pk *packed) checkPlatform(opts packOptions) error {
	files := pk.files
	dirs := runtimeDirs(files)
	plat := opts.platform
	switch {
	case opts.allPlatforms && len(dirs) > 0:
		// A directory without the plugin binary (only a helper staged for a
		// platform not built) is left out, not an error.
		var kept []string
		for _, d := range dirs {
			goos, goarch, ok := manifest.SplitPlatform(d)
			if ok && hasPlatformBinary(files, pk.m.Entry.GRPC.Binaries, d) {
				kept = append(kept, d)
				continue
			}
			pk.warnings = append(pk.warnings, "runtimes/"+d+"/ skipped: no plugin binary "+check.BinaryPath(pk.m.Entry.GRPC.Binaries, goos, goarch))
			prefix := pkgsig.RuntimesDir + d + "/"
			for p := range files {
				if strings.HasPrefix(p, prefix) {
					delete(files, p)
				}
			}
		}
		if len(kept) == 0 {
			return fmt.Errorf("no runtime binaries: run `sub2api-plugin build` first")
		}
		pk.all = true
		for _, d := range kept {
			if err := pk.checkRuntime(d, opts); err != nil {
				return err
			}
		}
		return nil
	case plat != "":
		for _, d := range keepPlatform(files, plat) {
			pk.warnings = append(pk.warnings, "runtimes/"+d+"/ skipped: the package carries "+plat+" only")
		}
	case len(dirs) == 0:
		return fmt.Errorf("no runtime binaries: run `sub2api-plugin build` first")
	case len(dirs) > 1:
		return fmt.Errorf("runtimes/ holds %d platforms (%s): pass --platform <os/arch>, a package carries one platform", len(dirs), strings.Join(dirs, ", "))
	default:
		plat = dirs[0]
	}
	if err := pk.checkRuntime(plat, opts); err != nil {
		return err
	}
	pk.platform = plat
	return nil
}

// checkRuntime requires the plugin binary of plat and, with
// --require-exec-helpers, its exec helpers (a warning each otherwise).
func (pk *packed) checkRuntime(plat string, opts packOptions) error {
	files, m := pk.files, pk.m
	if !manifest.KnownPlatform(plat) {
		pk.warnings = append(pk.warnings, "platform "+plat+" is not a store platform ("+strings.Join(manifest.KnownPlatforms, ", ")+")")
	}
	// Every plugin has a process; the manifest check requires its binaries
	// template.
	goos, goarch, _ := manifest.SplitPlatform(plat)
	if p := check.BinaryPath(m.Entry.GRPC.Binaries, goos, goarch); !check.HasBinary(files, p, goos) {
		return fmt.Errorf("runtime binary %s missing: run `sub2api-plugin build --platforms %s/%s` first", p, goos, goarch)
	}
	var missing []string
	for _, tmpl := range execBinaryTemplates(m) {
		hp := check.BinaryPath(tmpl, goos, goarch)
		switch {
		case check.HasBinary(files, hp, goos):
		case opts.requireExecHelpers && (len(opts.execPlatforms) == 0 || slices.Contains(opts.execPlatforms, plat)):
			missing = append(missing, hp+" (exec helper binary)")
		default:
			pk.warnings = append(pk.warnings, "exec helper binary "+hp+" missing")
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing package files: %s", strings.Join(missing, ", "))
	}
	return nil
}

func execBinaryTemplates(m *manifest.Manifest) []string {
	var out []string
	seen := map[string]bool{}
	for _, hp := range m.HostPermissions {
		if hp.ID != "exec" {
			continue
		}
		bins, ok := check.StringList(hp.Scope, "binaries")
		if !ok {
			continue
		}
		for _, tmpl := range bins {
			if !seen[tmpl] {
				seen[tmpl] = true
				out = append(out, tmpl)
			}
		}
	}
	return out
}

// fileMode is the zip mode of a package path.
func fileMode(p string) os.FileMode {
	if strings.HasPrefix(p, "runtimes/") {
		return 0o755
	}
	return 0o644
}

// writePackage writes files as a zip, sorted, with fixed timestamps.
// Signing intentionally replaces an existing archive; pack uses exclusive mode
// so a fixture with the same key/version cannot overwrite a release package.
func writePackage(dest string, files map[string][]byte) error {
	return writePackageMode(dest, files, false)
}

func writePackageMode(dest string, files map[string][]byte, exclusive bool) error {
	if len(files) > runtimecontract.PluginPackageMaxFiles {
		return fmt.Errorf("package has %d files, the limit is %d", len(files), runtimecontract.PluginPackageMaxFiles)
	}
	var total int64
	for _, b := range files {
		total += int64(len(b))
	}
	if total > runtimecontract.PluginUnpackedMaxBytes {
		return fmt.Errorf("package files total %d bytes, the unpacked limit is %d", total, runtimecontract.PluginUnpackedMaxBytes)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	// The archive is streamed to its file (a package may be up to a
	// gigabyte; it is not buffered a second time in memory).
	var f *os.File
	var err error
	if exclusive {
		f, err = os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if os.IsExist(err) {
			return fmt.Errorf("refusing to overwrite existing package %s; use a unique plugin key/version or a fresh output directory", dest)
		}
	} else {
		f, err = os.CreateTemp(filepath.Dir(dest), "."+filepath.Base(dest)+".*.tmp")
	}
	if err != nil {
		return err
	}
	name := f.Name()
	writeErr := writeZip(&limitedWriter{w: f, left: runtimecontract.PluginPackageMaxBytes}, files)
	if writeErr == nil && !exclusive {
		writeErr = f.Chmod(0o644)
	}
	closeErr := f.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr == nil && !exclusive {
		writeErr = os.Rename(name, dest)
	}
	if writeErr != nil {
		_ = os.Remove(name)
		return writeErr
	}
	return nil
}

// writeZip writes files sorted, manifest.json first, with fixed timestamps.
func writeZip(w io.Writer, files map[string][]byte) error {
	zw := zip.NewWriter(w)
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	// manifest.json first for readers that stream the archive.
	sort.SliceStable(paths, func(i, j int) bool { return paths[i] == pkgsig.ManifestFile && paths[j] != pkgsig.ManifestFile })
	for _, p := range paths {
		h := &zip.FileHeader{Name: p, Method: zip.Deflate, Modified: zipEpoch}
		h.SetMode(fileMode(p))
		fw, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := fw.Write(files[p]); err != nil {
			return err
		}
	}
	return zw.Close()
}

// limitedWriter fails once more than left bytes are written.
type limitedWriter struct {
	w    io.Writer
	left int64
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > l.left {
		return 0, fmt.Errorf("package exceeds the %d byte limit", runtimecontract.PluginPackageMaxBytes)
	}
	l.left -= int64(len(p))
	return l.w.Write(p)
}

// fileSHA256 streams a file through SHA-256.
func fileSHA256(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// readPackage reads every file of a .s2plugin, within the package limits.
func readPackage(src string) (map[string][]byte, error) {
	st, err := os.Stat(src)
	if err != nil {
		return nil, err
	}
	if st.Size() > runtimecontract.PluginPackageMaxBytes {
		return nil, fmt.Errorf("%s is %d bytes, the package limit is %d", src, st.Size(), runtimecontract.PluginPackageMaxBytes)
	}
	zr, err := zip.OpenReader(src)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	files := map[string][]byte{}
	var total int64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		name := f.Name
		if strings.Contains(name, "\\") || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
			return nil, fmt.Errorf("unsafe path %q in package", name)
		}
		if _, dup := files[name]; dup {
			return nil, fmt.Errorf("duplicate entry %q in package", name)
		}
		if len(files) >= runtimecontract.PluginPackageMaxFiles {
			return nil, fmt.Errorf("%s has more than %d files", src, runtimecontract.PluginPackageMaxFiles)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		// Never trust the declared size: read one byte past the limit.
		b, err := io.ReadAll(io.LimitReader(rc, runtimecontract.PluginUnpackedMaxBytes-total+1))
		rc.Close()
		if err != nil {
			return nil, err
		}
		total += int64(len(b))
		if total > runtimecontract.PluginUnpackedMaxBytes {
			return nil, fmt.Errorf("%s unpacks to more than %d bytes", src, runtimecontract.PluginUnpackedMaxBytes)
		}
		files[name] = b
	}
	if _, ok := files[pkgsig.ManifestFile]; !ok {
		return nil, fmt.Errorf("%s: manifest.json missing", src)
	}
	return files, nil
}
