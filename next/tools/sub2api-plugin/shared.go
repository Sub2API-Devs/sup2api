package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	runtimecontract "github.com/Sub2API-Devs/sup2api/next/runtime-contract"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pkgsig"
)

// The platform packages of one version share everything but runtimes/
// (pkgsig.SharedDigest). CI builds those files once (pack --shared-only, a
// tar) and packs each platform from them (pack --shared), so the shared
// digest of every platform package is the same; compare verifies it before a
// release.

// writeSharedTar writes files as a tar, sorted, with fixed timestamps and
// modes; an existing file is an error.
func writeSharedTar(dest string, files map[string][]byte) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if os.IsExist(err) {
		return fmt.Errorf("refusing to overwrite existing %s", dest)
	}
	if err != nil {
		return err
	}
	tw := tar.NewWriter(f)
	for _, p := range slices.Sorted(maps.Keys(files)) {
		h := &tar.Header{Name: p, Mode: 0o644, Size: int64(len(files[p])), ModTime: zipEpoch, Typeflag: tar.TypeReg, Format: tar.FormatPAX}
		if err = tw.WriteHeader(h); err == nil {
			_, err = tw.Write(files[p])
		}
		if err != nil {
			break
		}
	}
	if err = errors.Join(err, tw.Close(), f.Close()); err != nil {
		_ = os.Remove(dest)
	}
	return err
}

// readSharedTar reads a tar of pack --shared-only: regular files with clean
// relative paths, a manifest.json and nothing below runtimes/.
func readSharedTar(src string) (map[string][]byte, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	files := map[string][]byte{}
	var total int64
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", src, err)
		}
		name := h.Name
		switch {
		case h.Typeflag == tar.TypeDir:
			continue
		case h.Typeflag != tar.TypeReg:
			return nil, fmt.Errorf("%s: %s is not a regular file", src, name)
		case name == "" || path.Clean(name) != name || path.IsAbs(name) || strings.HasPrefix(name, "../") || strings.Contains(name, "\\"):
			return nil, fmt.Errorf("%s: invalid path %q", src, name)
		case strings.HasPrefix(name, pkgsig.RuntimesDir):
			return nil, fmt.Errorf("%s: %s: the shared files have no runtimes/", src, name)
		}
		if total += h.Size; total > runtimecontract.PluginUnpackedMaxBytes || len(files) >= runtimecontract.PluginPackageMaxFiles {
			return nil, fmt.Errorf("%s: over the package limits", src)
		}
		var b bytes.Buffer
		if _, err := io.Copy(&b, io.LimitReader(tr, h.Size)); err != nil {
			return nil, fmt.Errorf("%s: %w", src, err)
		}
		files[name] = b.Bytes()
	}
	if _, ok := files[pkgsig.ManifestFile]; !ok {
		return nil, fmt.Errorf("%s: no %s", src, pkgsig.ManifestFile)
	}
	return files, nil
}

// cmdCompare checks that packages are the platform packages of one version:
// one platform each, all different, the same manifest.json, source.json and
// shared digest. It lists every difference and fails on any.
func cmdCompare(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("compare", stderr)
	pkgs, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pkgs) < 1 {
		return errors.New("usage: sub2api-plugin compare <file.s2plugin>...")
	}
	infos := make([]*pkgInfo, len(pkgs))
	for i, p := range pkgs {
		if infos[i], err = inspectPackage(p); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	var problems []string
	seen := map[string]string{}
	for i, info := range infos {
		plat, err := packagePlatform(info.files, info.m)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", pkgs[i], err))
		} else if other, dup := seen[plat]; dup {
			problems = append(problems, fmt.Sprintf("%s and %s are both %s packages", other, pkgs[i], plat))
		} else {
			seen[plat] = pkgs[i]
		}
		if i > 0 {
			for _, d := range samePlatformSet(infos[0], info) {
				problems = append(problems, fmt.Sprintf("%s differs from %s: %s", pkgs[i], pkgs[0], d))
			}
		}
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(stdout, p)
		}
		return fmt.Errorf("%d difference(s)", len(problems))
	}
	fmt.Fprintf(stdout, "%s %s: %d platform package(s), shared digest %s\n", infos[0].m.Key, infos[0].m.Version, len(infos), infos[0].sharedDigest)
	return nil
}

// samePlatformSet lists what keeps a and b from being platform packages of
// one version: identity, manifest.json, source.json, and each shared file
// that differs (or the shared digest).
func samePlatformSet(a, b *pkgInfo) []string {
	var out []string
	if a.m.Publisher != b.m.Publisher || a.m.Key != b.m.Key || a.m.Version != b.m.Version {
		return []string{fmt.Sprintf("it is %s@%s by %q, not %s@%s by %q", b.m.Key, b.m.Version, b.m.Publisher, a.m.Key, a.m.Version, a.m.Publisher)}
	}
	if a.sharedDigest == b.sharedDigest {
		return nil
	}
	as, bs := withoutRuntimes(a.files), withoutRuntimes(b.files)
	delete(as, pkgsig.SignatureFile)
	delete(bs, pkgsig.SignatureFile)
	for _, p := range slices.Sorted(maps.Keys(as)) {
		if bb, ok := bs[p]; !ok {
			out = append(out, p+" only in the first")
		} else if !bytes.Equal(as[p], bb) {
			out = append(out, p+" differs")
		}
	}
	for _, p := range slices.Sorted(maps.Keys(bs)) {
		if _, ok := as[p]; !ok {
			out = append(out, p+" only in the second")
		}
	}
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("shared digest %s, expected %s", b.sharedDigest, a.sharedDigest))
	}
	return out
}
