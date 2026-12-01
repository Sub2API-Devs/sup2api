package market

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/install"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
)

// Download downloads publisher's key@version from channel sourceID (0: the
// default one) and checks its size and sha256 against the index. Its
// publisher must be listed active (403 otherwise,
// pkg.IndexedPublisher.Check). The options are the ones to hand it to the
// installer with (install.Upload, ReviewPackage, InstallWithConsent): its
// trust level is the index's, not its signature's (CONTRACTS §136, §137.6).
func (s *Service) Download(ctx context.Context, sourceID int64, publisher, key, version string) ([]byte, install.UploadOptions, error) {
	e, err := s.findEntry(ctx, sourceID, publisher, key, version)
	if err != nil {
		return nil, install.UploadOptions{}, err
	}
	if err := e.publisher.Check(); err != nil {
		return nil, install.UploadOptions{}, err
	}
	pick, arts, err := s.pickArtifact(ctx, e)
	if err != nil {
		return nil, install.UploadOptions{}, err
	}
	dl, err := s.downloadURL(e, pick.URL, pick.Size)
	if err != nil {
		return nil, install.UploadOptions{}, err
	}
	data, err := s.fetchChecked(ctx, dl, pick)
	if err != nil {
		return nil, install.UploadOptions{}, err
	}
	return data, install.UploadOptions{ExpectID: manifest.PluginID(publisher, key), ExpectVersion: version, Source: fmt.Sprintf("market:%d", e.src.ID),
		PackageURL: dl, Indexed: &e.publisher, Artifacts: arts}, nil
}

// pickArtifact is the package of e this node downloads and the artifacts
// to record. An entry without artifacts has one package for every node
// (arts nil; the installer checks the live nodes' platforms against the
// package). Otherwise each artifact's URL is resolved and checked like a
// package URL (one that fails is no package), every live node's platform
// must have one (pkg.CheckClusterPlatforms, before anything is downloaded),
// and this node takes the one of its platform.
func (s *Service) pickArtifact(ctx context.Context, e *entry) (pkg.Artifact, pkg.Artifacts, error) {
	v := e.version
	if len(v.Artifacts) == 0 {
		return pkg.Artifact{URL: v.URL, SHA256: v.SHA256, Size: v.Size}, nil, nil
	}
	arts := s.artifacts(e)
	if err := pkg.CheckClusterPlatforms(ctx, s.opt.Nodes, s.opt.Platform, arts.Supports); err != nil {
		return pkg.Artifact{}, nil, err
	}
	pick, ok := arts[s.opt.Platform]
	if !ok { // this node is not live in the registry (a test, a node starting)
		return pkg.Artifact{}, nil, pkg.PlatformError([]pkg.PlatformIssue{{Code: pkg.IssuePlatformUnsupported,
			Platform: s.opt.Platform, Message: s.opt.Platform + " is not supported"}})
	}
	return pick, arts, nil
}

// artifacts are the artifacts of e's version that are packages: a known
// platform, a 64-digit sha256 (lower-cased) and a URL that passes
// downloadURL (resolved). Empty (not nil) when the version lists artifacts
// but none of them is one; nil when it lists none.
func (s *Service) artifacts(e *entry) pkg.Artifacts {
	if len(e.version.Artifacts) == 0 {
		return nil
	}
	arts := pkg.Artifacts{}
	for plat, a := range e.version.Artifacts {
		if !manifest.KnownPlatform(plat) || len(a.SHA256) != 64 {
			continue
		}
		if dl, err := s.downloadURL(e, a.URL, a.Size); err == nil {
			arts[plat] = pkg.Artifact{URL: dl, SHA256: strings.ToLower(a.SHA256), Size: a.Size}
		}
	}
	return arts
}

// entry is a version of the index of src and what the index says of its
// publisher.
type entry struct {
	src       *Source
	base      *url.URL // the index URL
	version   *IndexVersion
	publisher pkg.IndexedPublisher
}

// findEntry finds publisher's key@version in a fresh copy of the index of
// source sourceID: an install goes by what the market lists now.
func (s *Service) findEntry(ctx context.Context, sourceID int64, publisher, key, version string) (*entry, error) {
	idx, src, err := s.Index(ctx, sourceID, true)
	if err != nil {
		return nil, err
	}
	p, v, ok := idx.find(publisher, key, version)
	if !ok {
		return nil, core.ErrNotFound.WithMessage(fmt.Sprintf("plugin %s %s not found in market index", manifest.DisplayID(manifest.PluginID(publisher, key)), version))
	}
	return s.newEntry(src, idx, p, v)
}

// newEntry is the entry of version v of plugin p, listed by idx of src.
func (s *Service) newEntry(src *Source, idx *Index, p *IndexPlugin, v *IndexVersion) (*entry, error) {
	base, err := s.indexURL(src.URL)
	if err != nil {
		return nil, core.ErrInvalidArgument.WithMessage(err.Error())
	}
	return &entry{src: src, base: base, version: v, publisher: idx.indexed(p.Publisher)}, nil
}

// releaseAssetRe is the form of a package URL of the official store: the
// .s2plugin asset of a GitHub release.
var releaseAssetRe = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+/releases/download/[^/?#]+/[^/?#]+\.s2plugin$`)

// downloadURL is a package URL raw of e resolved against its index URL:
// https (http with AllowHTTP), a GitHub release asset (releaseAssetRe)
// unless the market is a local one (Options.BaseURL or AllowHTTP set), for
// a version whose size is within the download limit.
func (s *Service) downloadURL(e *entry, raw string, size int64) (string, error) {
	ref, err := url.Parse(raw)
	if err != nil {
		return "", core.ErrUnavailable.WithMessage("market entry has an invalid url")
	}
	dl := e.base.ResolveReference(ref)
	if !schemeAllowed(dl, s.opt.AllowHTTP) {
		return "", core.ErrUnavailable.WithMessage("market entry url must be https")
	}
	if s.releasesOnly() && !releaseAssetRe.MatchString(dl.String()) {
		return "", core.ErrUnavailable.WithMessage("market entry url must be https://github.com/<owner>/<repo>/releases/download/<tag>/<file>.s2plugin")
	}
	if size > s.opt.MaxPackageBytes {
		return "", core.ErrInvalidArgument.WithMessage(fmt.Sprintf("package size %d exceeds the limit of %d bytes", size, s.opt.MaxPackageBytes))
	}
	return dl.String(), nil
}

// releasesOnly reports whether packages come from GitHub releases only: the
// market is not a local one (SUB2API_MARKET_BASE_URL, SUB2API_MARKET_ALLOW_HTTP).
func (s *Service) releasesOnly() bool {
	return strings.TrimSpace(s.opt.BaseURL) == "" && !s.opt.AllowHTTP
}

// fetchChecked downloads the package at dl and checks it against the size
// and sha256 of v.
func (s *Service) fetchChecked(ctx context.Context, dl string, v pkg.Artifact) ([]byte, error) {
	data, err := Fetch(ctx, s.pkg, dl, s.opt.MaxPackageBytes)
	if err != nil {
		return nil, err
	}
	if v.Size > 0 && int64(len(data)) != v.Size {
		return nil, core.ErrInvalidArgument.WithMessage("downloaded package size does not match the index")
	}
	if !strings.EqualFold(pkg.SHA256Hex(data), v.SHA256) {
		return nil, core.ErrInvalidArgument.WithMessage("downloaded package sha256 does not match the index")
	}
	return data, nil
}
