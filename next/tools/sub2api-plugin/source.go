package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/Sub2API-Devs/sup2api/sdk/pkgsig"
)

// A package's source digest (CONTRACTS §135): pack writes the digest of
// what the package is built from (pluginDigest) into source.json, the
// registry records it per version (source_digest) and released-check
// compares it with a plugin directory, so sources that changed under a
// version already registered are caught before a release.
const sourceFile = "source.json"

// sourceInfo is the content of source.json.
type sourceInfo struct {
	Digest string `json:"digest"`
}

var sourceDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// sourceJSON is the source.json of the plugin in dir.
func sourceJSON(dir string) ([]byte, error) {
	digest, err := pluginDigest(dir)
	if err != nil {
		return nil, fmt.Errorf("source digest: %w", err)
	}
	return encodeJSON(sourceInfo{Digest: digest})
}

// packageSourceDigest is the digest a package's source.json records ("" for
// a package without one, packed before source digests).
func packageSourceDigest(files map[string][]byte) (string, error) {
	raw, ok := files[sourceFile]
	if !ok {
		return "", nil
	}
	var s sourceInfo
	if err := json.Unmarshal(raw, &s); err != nil || !sourceDigestRe.MatchString(s.Digest) {
		return "", fmt.Errorf(`%s must be {"digest": "sha256:<64 lowercase hex digits>"}`, sourceFile)
	}
	return s.Digest, nil
}

var (
	// unpackedDirs hold no package input: tests, dependencies, build
	// outputs.
	unpackedDirs = map[string]bool{"testdata": true, "node_modules": true, "dist": true, "runtimes": true, "__tests__": true}
	// packedDirs are copied into the package (pack) or built into its ui.
	packedDirs = append([]string{"ui/"}, func() (out []string) {
		for _, d := range packDirs {
			out = append(out, d+"/")
		}
		return out
	}()...)
	// unpackedFiles are tests, docs and lock files: dependency-only changes
	// (go.mod as well; the SDK, see hostContractModules) rebuild the
	// same plugin, and a release may keep the package production has.
	unpackedFiles = regexp.MustCompile(`(_test\.go|\.(test|spec)\.[cm]?[jt]sx?|\.md)$|(^|/)(go\.mod|go\.sum|package-lock\.json)$`)
)

// pluginDigest hashes what the package of the plugin in dir is built from:
// manifest.json, the directories pack copies, ui/ and every Go file of the
// plugin's binaries; see unpackedDirs and unpackedFiles for what is left out.
// The modules outside dir its go.mod replaces dependencies with are compiled
// into it as well and follow, see sharedModules, and so are the sources its ui
// shares with other plugins, see sharedUIDir.
func pluginDigest(dir string) (string, error) {
	replaces, err := localReplaces(dir)
	if err != nil {
		return "", err
	}
	vendored := map[string]bool{}
	for _, r := range replaces {
		vendored[r.rel(dir)] = true
	}
	shared, err := sharedModules(dir, replaces)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if err := hashSourceTree(h, dir, "", vendored, packedSource); err != nil {
		return "", err
	}
	for _, m := range shared {
		if err := hashSharedTree(h, m.dir, sharedSourcePrefix+m.name+"/", sharedModuleSource); err != nil {
			return "", fmt.Errorf("replaced module %s: %w", m.name, err)
		}
	}
	ui, err := sharedUIDir(dir)
	if err != nil {
		return "", err
	}
	if ui != "" {
		if err := hashSharedTree(h, ui, sharedUIPrefix, sharedUISource); err != nil {
			return "", fmt.Errorf("shared plugin UI: %w", err)
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// hashSharedTree is hashSourceTree for sources shared with other plugins. A
// build follows a symbolic link the digest would miss, so one is an error.
func hashSharedTree(h hash.Hash, dir, prefix string, keep func(rel string, d fs.DirEntry) bool) error {
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return skipUnpackedDir(p, rel, d.Name(), nil)
		}
		if d.Type()&fs.ModeSymlink != 0 && !unpackedDirName(d.Name()) {
			return fmt.Errorf("%s is a symbolic link: shared sources must be regular files", rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return hashSourceTree(h, dir, prefix, nil, keep)
}

// hashSourceTree hashes the files below dir keep accepts, each named prefix
// plus its path relative to dir.
func hashSourceTree(h hash.Hash, dir, prefix string, vendored map[string]bool, keep func(rel string, d fs.DirEntry) bool) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return skipUnpackedDir(p, rel, d.Name(), vendored)
		}
		if !keep(rel, d) {
			return nil
		}
		return hashSourceFile(h, prefix+rel, p)
	})
}

// skipUnpackedDir skips a directory that holds no package input, including a
// nested standalone Go module (a companion service with its own go.mod). A
// nested module in vendored is compiled into the plugin and stays.
func skipUnpackedDir(p, rel, name string, vendored map[string]bool) error {
	if rel != "." && (unpackedDirName(name) || hasRegularGoMod(p) && !vendored[rel]) {
		return filepath.SkipDir
	}
	return nil
}

func unpackedDirName(name string) bool {
	return unpackedDirs[name] || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// sharedSourcePrefix starts the hashed name of a file of a shared module. No
// file of the plugin itself is named so: directories starting with "_" are
// skipped.
const sharedSourcePrefix = "_replace/"

// lockFiles are those unpackedFiles does not name: adding them there would
// change the digests released versions are registered with.
var lockFiles = regexp.MustCompile(`(^|/)(go\.work|go\.work\.sum|npm-shrinkwrap\.json|pnpm-lock\.yaml|yarn\.lock|bun\.lockb?|Cargo\.lock)$`)

// sharedModuleSource reports whether the file rel of a shared module counts:
// any but tests, docs, module and lock files, since its Go code may embed
// files of every kind.
func sharedModuleSource(rel string, d fs.DirEntry) bool {
	return !unpackedFiles.MatchString(rel) && !lockFiles.MatchString(rel) && !strings.HasPrefix(d.Name(), ".") && d.Type().IsRegular()
}

// sharedUIName is the directory of UI sources several plugins build into their
// own ui (package @subhub/plugin-ui). This repository has none; first-party
// plugins developed elsewhere are packed with this tool, and their released
// digests are registered with these names. It is no Go module, so no replace
// tells of it; sharedUIPrefix starts the hashed names of its files.
const (
	sharedUIName   = "subhub/plugin-ui"
	sharedUIPrefix = "_shared_ui/" + sharedUIName + "/"
)

var (
	// uiSourceFiles are the files of a ui that can refer to another one.
	uiSourceFiles = regexp.MustCompile(`(\.(ts|tsx|js|vue|css)|(^|/)(tsconfig|package)\.json)$`)
	// sharedUIRef is a quoted path or package name of the shared UI, with
	// what precedes it in the quotes.
	sharedUIRef = regexp.MustCompile("[\"'`]([^\"'`\n]*)" + sharedUIName + "[/\"'`]")
	// sharedUIFiles are the shared sources a build can take up.
	sharedUIFiles = regexp.MustCompile(`\.(ts|tsx|js|vue|css)$`)
)

func sharedUISource(rel string, d fs.DirEntry) bool {
	return sharedUIFiles.MatchString(rel) && !unpackedFiles.MatchString(rel) && !strings.HasPrefix(d.Name(), ".") && d.Type().IsRegular()
}

// sharedUIDir is the shared UI directory the sources in the ui of the plugin
// in dir refer to, "" when they do not. Tests do not count: they are not built
// into the package.
func sharedUIDir(dir string) (string, error) {
	base, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	root := filepath.Join(base, "ui")
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return "", nil
	}
	found := ""
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(base, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			return skipUnpackedDir(p, rel, d.Name(), nil)
		}
		if !packedSource(rel, d) || !uiSourceFiles.MatchString(rel) {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, m := range sharedUIRef.FindAllSubmatch(src, -1) {
			target, err := resolveSharedUI(filepath.Dir(p), string(m[1]))
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			if found != "" && found != target {
				return fmt.Errorf("%s: refers to %s, another file to %s", rel, target, found)
			}
			found = target
		}
		return nil
	})
	return found, err
}

// resolveSharedUI finds the directory a reference in a file of dir means: by
// its relative path, or for the package name (prefix "@") the one next to a
// parent directory.
func resolveSharedUI(dir, prefix string) (string, error) {
	isDir := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.IsDir()
	}
	target := ""
	if strings.HasPrefix(prefix, ".") {
		target = filepath.Join(dir, filepath.FromSlash(prefix), filepath.FromSlash(sharedUIName))
	} else {
		for at := dir; !isDir(target); at = filepath.Dir(at) {
			target = filepath.Join(at, filepath.FromSlash(sharedUIName))
			if at == filepath.Dir(at) {
				break
			}
		}
	}
	if !isDir(target) {
		return "", fmt.Errorf("the shared UI %s%s does not exist", prefix, sharedUIName)
	}
	return filepath.EvalSymlinks(target)
}

// hostContractModules are replaced by every plugin of this repository, but
// they are the contract with the host: like those of any dependency, their
// changes alone do not make a plugin another one.
var hostContractModules = map[string]bool{
	"github.com/Sub2API-Devs/sup2api/sdk":              true,
	"github.com/Sub2API-Devs/sup2api/runtime-contract": true,
}

// localReplace is a module a go.mod replaces with a directory.
type localReplace struct {
	name string // the replaced module, with "@version" when limited to one
	path string // the replaced module without a version
	dir  string // absolute
}

// rel is the slash-separated path of the module from dir ("" when there is
// none, e.g. on another volume).
func (r localReplace) rel(dir string) string {
	base, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(base, r.dir)
	if err != nil {
		return ""
	}
	return filepath.ToSlash(rel)
}

// outside reports whether the module is not below dir.
func (r localReplace) outside(dir string) bool {
	rel := r.rel(dir)
	return rel == "" || rel == ".." || strings.HasPrefix(rel, "../")
}

// sharedModules lists, sorted by name, the modules outside dir compiled into
// the plugin there: the ones its replaces name and, transitively, the ones
// their go.mod files do. The first replacement of a module wins, so the
// plugin's own do, as in a build. hostContractModules are left out.
func sharedModules(dir string, replaces []localReplace) ([]localReplace, error) {
	seen := map[string]bool{}
	var shared []localReplace
	for queue := slices.Clone(replaces); len(queue) > 0; queue = queue[1:] {
		r := queue[0]
		if seen[r.name] {
			continue
		}
		seen[r.name] = true
		if hostContractModules[r.path] || !r.outside(dir) {
			continue
		}
		mod, err := parseGoMod(r.dir)
		if err != nil {
			return nil, fmt.Errorf("replaced module %s: %w", r.name, err)
		}
		if mod != nil && mod.Module != nil && hostContractModules[mod.Module.Mod.Path] {
			continue
		}
		// WalkDir does not follow a link it is started at.
		if r.dir, err = filepath.EvalSymlinks(r.dir); err != nil {
			return nil, fmt.Errorf("replaced module %s: %w", r.name, err)
		}
		shared = append(shared, r)
		nested, err := localReplaces(r.dir)
		if err != nil {
			return nil, fmt.Errorf("replaced module %s: %w", r.name, err)
		}
		queue = append(queue, nested...)
	}
	slices.SortFunc(shared, func(a, b localReplace) int { return strings.Compare(a.name, b.name) })
	return shared, nil
}

// localReplaces lists the modules the go.mod in dir replaces with directories
// (none without a go.mod).
func localReplaces(dir string) ([]localReplace, error) {
	mod, err := parseGoMod(dir)
	if err != nil || mod == nil {
		return nil, err
	}
	base, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var out []localReplace
	for _, r := range mod.Replace {
		if r.New.Version != "" {
			continue
		}
		target := filepath.FromSlash(r.New.Path)
		if !filepath.IsAbs(target) {
			target = filepath.Join(base, target)
		}
		out = append(out, localReplace{name: r.Old.String(), path: r.Old.Path, dir: filepath.Clean(target)})
	}
	return out, nil
}

// parseGoMod reads the go.mod in dir, nil when there is none.
func parseGoMod(dir string) (*modfile.File, error) {
	name := filepath.Join(dir, "go.mod")
	raw, err := os.ReadFile(name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return modfile.Parse(name, raw, nil)
}

func hasRegularGoMod(dir string) bool {
	st, err := os.Stat(filepath.Join(dir, "go.mod"))
	return err == nil && st.Mode().IsRegular()
}

// packedSource reports whether the file rel is package input.
func packedSource(rel string, d fs.DirEntry) bool {
	packed := rel == pkgsig.ManifestFile || strings.HasSuffix(rel, ".go")
	for _, prefix := range packedDirs {
		packed = packed || strings.HasPrefix(rel, prefix)
	}
	return packed && !unpackedFiles.MatchString(rel) && !strings.HasPrefix(d.Name(), ".") && d.Type().IsRegular()
}

func hashSourceFile(h hash.Hash, rel, p string) error {
	b, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	fmt.Fprintf(h, "%s\x00%d\x00", rel, len(b))
	h.Write(b)
	return nil
}
