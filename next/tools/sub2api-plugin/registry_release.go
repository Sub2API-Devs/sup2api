package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
)

// ghRelease is the part of a GitHub release the registry uses.
type ghRelease struct {
	TagName string    `json:"tag_name"`
	HTMLURL string    `json:"html_url"`
	Assets  []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"` // "sha256:<hex>" when GitHub has computed it
}

// release fetches the latest release of repo, or the one tagged tag.
func (r *remote) release(repo, tag string) (*ghRelease, error) {
	ref := "/repos/" + repo + "/releases/latest"
	if tag != "" {
		ref = "/repos/" + repo + "/releases/tags/" + url.PathEscape(tag)
	}
	resp, err := r.get(strings.TrimRight(r.apiBase, "/")+ref, true)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var rel ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&rel); err != nil {
		return nil, fmt.Errorf("%s: %w", ref, err)
	}
	return &rel, nil
}

// releaseVersion reads release tag of plugin p (the latest when tag is ""),
// downloads its packages and returns the version file the release backs: an
// artifact per platform package (<key>-<version>-<os>-<arch>.s2plugin), or a
// legacy version for a release of one <key>-<version>.s2plugin. The pkgInfo
// is the primary package's.
func (r *remote) releaseVersion(p *regPlugin, tag string) (*pkgInfo, regVersion, error) {
	rel, err := r.release(p.Repo, tag)
	if err != nil {
		return nil, regVersion{}, err
	}
	info, v, err := rel.version(r, p)
	if err != nil {
		return nil, regVersion{}, fmt.Errorf("release %s of %s: %w", rel.TagName, p.Repo, err)
	}
	v.ReleaseURL = rel.HTMLURL
	return info, v, nil
}

func (rel *ghRelease) version(r *remote, p *regPlugin) (*pkgInfo, regVersion, error) {
	assets := rel.packageAssets()
	if len(assets) == 0 {
		return nil, regVersion{}, fmt.Errorf("release %s has no %s asset", rel.TagName, PackageExt)
	}
	var infos []*pkgInfo
	for _, asset := range assets {
		info, err := r.fetchPackage(p, asset.URL)
		if err == nil {
			err = rel.backs(p, asset, info)
		}
		if err != nil {
			return nil, regVersion{}, err
		}
		infos = append(infos, info)
	}
	first := infos[0]
	if len(assets) == 1 && assets[0].Name == first.m.Key+"-"+first.m.Version+PackageExt {
		// One package for every platform, as released before packages
		// carried one platform: it must carry them all.
		for _, plat := range manifest.KnownPlatforms {
			if !hasPlatformBinary(first.files, first.m.Entry.GRPC.Binaries, plat) {
				return nil, regVersion{}, fmt.Errorf("asset %s has no plugin binary for %s: name a package of one platform %s-%s-<platform>%s",
					assets[0].Name, plat, first.m.Key, first.m.Version, PackageExt)
			}
		}
		return first, first.version(assets[0].URL), nil
	}
	v := regVersion{Version: first.m.Version, HostCompat: first.m.HostCompat, SourceDigest: first.sourceDigest, Artifacts: map[string]regArtifact{}}
	byPlat := map[string]*pkgInfo{}
	for i, info := range infos {
		plat, err := assetPlatform(first.m.Key, first.m.Version, assets[i].Name, info)
		if err != nil {
			return nil, regVersion{}, err
		}
		if d := samePlatformSet(first, info); len(d) > 0 {
			return nil, regVersion{}, fmt.Errorf("%s is not a platform package of %s: %s", assets[i].Name, assets[0].Name, strings.Join(d, "; "))
		}
		v.Artifacts[plat] = regArtifact{URL: assets[i].URL, SHA256: info.sha256, Size: info.size}
		byPlat[plat] = info
	}
	plat, _ := v.primary()
	return byPlat[plat], v, nil
}

// assetPlatform is the platform of a platform package asset: its name is
// <key>-<version>-<os>-<arch>.s2plugin, a store platform, and the package
// carries that platform only.
func assetPlatform(key, version, name string, info *pkgInfo) (string, error) {
	rest, ok := strings.CutPrefix(name, key+"-"+version+"-")
	plat, ok2 := strings.CutSuffix(rest, PackageExt)
	if !ok || !ok2 || !manifest.KnownPlatform(plat) {
		return "", fmt.Errorf("asset %s must be named %s-%s-<platform>%s, platform one of %v", name, key, version, PackageExt, manifest.KnownPlatforms)
	}
	got, err := packagePlatform(info.files, info.m)
	if err != nil {
		return "", fmt.Errorf("asset %s: %w", name, err)
	}
	if got != plat {
		return "", fmt.Errorf("asset %s carries %s", name, got)
	}
	return plat, nil
}

// packageAssets are the release's .s2plugin assets (the shared files' tar
// is not one).
func (rel *ghRelease) packageAssets() []*ghAsset {
	var found []*ghAsset
	for i := range rel.Assets {
		if strings.HasSuffix(rel.Assets[i].Name, PackageExt) {
			found = append(found, &rel.Assets[i])
		}
	}
	return found
}

// asset is the release's asset at u.
func (rel *ghRelease) asset(u string) (*ghAsset, error) {
	for i := range rel.Assets {
		if rel.Assets[i].URL == u {
			return &rel.Assets[i], nil
		}
	}
	return nil, fmt.Errorf("release %s has no asset %s", rel.TagName, u)
}

// backs checks that the release publishes this package: its tag names the
// version, its page is in p.Repo, and the asset is under the tag with the
// digest GitHub reports.
func (rel *ghRelease) backs(p *regPlugin, asset *ghAsset, info *pkgInfo) error {
	if err := tagNamesVersion(p.Key, info.m.Version, rel.TagName); err != nil {
		return err
	}
	if want := releasePage(p.Repo, rel.TagName); rel.HTMLURL != want {
		return fmt.Errorf("html_url %q, want %q", rel.HTMLURL, want)
	}
	if tag, _ := releaseAssetTag(p.Repo, asset.URL); tag != rel.TagName {
		return fmt.Errorf("asset %s is not under the tag", asset.URL)
	}
	if asset.Digest != "" && !strings.EqualFold(asset.Digest, "sha256:"+info.sha256) {
		return fmt.Errorf("asset digest %s, the download is sha256:%s", asset.Digest, info.sha256)
	}
	return nil
}

// releaseConsistent checks offline that v names a release of plugin p: every
// url is an asset under a tag named for the version (an artifact's named
// <key>-<version>-<platform>.s2plugin), and release_url is that tag's page. A
// version with artifacts must not admit a core older than artifactsMinHost.
func releaseConsistent(p *regPlugin, v *regVersion) error {
	_, primary := v.primary()
	tag, err := releaseAssetTag(p.Repo, primary.URL)
	if err != nil {
		return err
	}
	if err := tagNamesVersion(p.Key, v.Version, tag); err != nil {
		return err
	}
	if want := releasePage(p.Repo, tag); v.ReleaseURL != want {
		return fmt.Errorf("release_url %q must be %q", v.ReleaseURL, want)
	}
	if v.legacy() {
		return nil
	}
	if admitsPreArtifactsHost(v.HostCompat) {
		return fmt.Errorf("host_compat %q admits a core older than %s, which cannot install a version listing artifacts", v.HostCompat, artifactsMinHost)
	}
	for _, plat := range slices.Sorted(maps.Keys(v.Artifacts)) {
		u := v.Artifacts[plat].URL
		if t, err := releaseAssetTag(p.Repo, u); err != nil || t != tag {
			return fmt.Errorf("artifacts.%s: url %q must be an asset of tag %s", plat, u, tag)
		}
		if want := p.Key + "-" + v.Version + "-" + plat + PackageExt; path.Base(u) != want {
			return fmt.Errorf("artifacts.%s: url %q must name %s", plat, u, want)
		}
	}
	return nil
}

// tagNamesVersion requires a release tag v<ver>, <key>-v<ver> or
// plugin-<key>-v<ver> (the form of the plugins in touwaeriol/sup2api).
func tagNamesVersion(key, ver, tag string) error {
	tags := []string{"v" + ver, key + "-v" + ver, "plugin-" + key + "-v" + ver}
	if slices.Contains(tags, tag) {
		return nil
	}
	return fmt.Errorf("tag %q must be one of %s for version %s", tag, strings.Join(tags, ", "), ver)
}

// githubURL is a page of repo on github.com.
func githubURL(repo string, parts ...string) string {
	return strings.Join(append([]string{"https://github.com", repo}, parts...), "/")
}

func releasePage(repo, tag string) string { return githubURL(repo, "releases", "tag", tag) }

// releaseAssetTag returns the tag of a release asset url of repo, which must
// be https://github.com/<repo>/releases/download/<tag>/<file>.s2plugin.
func releaseAssetTag(repo, u string) (string, error) {
	prefix := githubURL(repo, "releases", "download", "")
	rest, ok := strings.CutPrefix(u, prefix)
	tag, file, _ := strings.Cut(rest, "/")
	parsed, err := url.Parse(u)
	if !ok || err != nil || tag == "" || file == "" || strings.ContainsAny(file, "/?#") ||
		strings.Contains(rest, "..") || parsed.RawQuery != "" || !strings.HasSuffix(file, PackageExt) {
		return "", fmt.Errorf("url %q must be %s<tag>/<file>%s", u, prefix, PackageExt)
	}
	return url.PathUnescape(tag)
}
