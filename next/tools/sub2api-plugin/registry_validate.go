package main

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"

	runtimecontract "github.com/Sub2API-Devs/sup2api/next/runtime-contract"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
)

// Registry identifiers. A plugin's publisher and key follow the manifest's
// rules (check.ValidatePluginID); a publisher id is the manifest's publisher
// (check.ValidatePublisherID, which the core's market client applies too). A
// GitHub login is alphanumeric with single inner hyphens, at most 39 bytes.
var (
	regRepoRe   = regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9])*/[A-Za-z0-9._-]{1,100}$`)
	regLoginRe  = regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9])*$`)
	regSHA256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// regLoginMaxLen is GitHub's limit on a login (and an owner) name.
const regLoginMaxLen = 39

var (
	regTrustLevels = []string{"official", "verified", "community"}
	regStatuses    = []string{"active", "revoked"}
	regLanguages   = []string{"zh", "en"}
)

// problems collects "field: message" lines.
type problems []string

func (p *problems) addf(format string, args ...any) { *p = append(*p, fmt.Sprintf(format, args...)) }

// when adds the message when bad holds.
func (p *problems) when(bad bool, format string, args ...any) {
	if bad {
		p.addf(format, args...)
	}
}

func (p *problems) text(field string, t manifest.LocalizedText) {
	for _, lang := range regLanguages {
		p.when(strings.TrimSpace(t[lang]) == "", "%s.%s is required", field, lang)
	}
}

func (p *problems) deprecated(field string, d *deprecation) {
	if d != nil {
		p.text(field+".reason", d.Reason)
	}
}

func (p *problems) httpsURL(field, raw string) {
	u, err := url.Parse(raw)
	p.when(raw != "" && (err != nil || u.Scheme != "https" || u.Host == ""), "%s must be an https URL", field)
}

func checkPublisher(name string, pub *regPublisher) []string {
	var p problems
	p.when(pub.ID != name, "id %q must equal the file name %q", pub.ID, name)
	if err := check.ValidatePublisherID(pub.ID); err != nil {
		p.addf("id: %v", err)
	}
	p.text("name", pub.Name)
	p.httpsURL("homepage", pub.Homepage)
	p.when(!slices.Contains(regTrustLevels, pub.Trust), "trust must be one of %v", regTrustLevels)
	p.when(!slices.Contains(regStatuses, pub.Status), "status must be one of %v", regStatuses)
	p.logins(pub.GitHub)
	return p
}

// logins requires a non-empty list of distinct valid GitHub logins.
func (p *problems) logins(list []string) {
	p.when(len(list) == 0, "github must list at least one GitHub login")
	seen := map[string]bool{}
	for _, login := range list {
		p.when(!validLogin(login), "github login %q is invalid", login)
		p.when(seen[strings.ToLower(login)], "github login %q is listed twice", login)
		seen[strings.ToLower(login)] = true
	}
}

func validLogin(s string) bool { return len(s) <= regLoginMaxLen && regLoginRe.MatchString(s) }

// validRepo accepts owner/name with a GitHub owner and a name that is not
// "." or "..".
func validRepo(repo string) bool {
	owner, name, _ := strings.Cut(repo, "/")
	return regRepoRe.MatchString(repo) && validLogin(owner) && name != "." && name != ".."
}

// checkPlugin validates a plugin.json against its directory, the plugin
// ref name.
func checkPlugin(name string, pl *regPlugin) []string {
	var p problems
	p.when(regRef(pl.Publisher, pl.Key) != name, "publisher %q and key %q must equal the directory %s", pl.Publisher, pl.Key, pluginDir(name))
	if err := check.ValidatePluginID(pl.Publisher, pl.Key); err != nil {
		p.addf("%v", err)
	}
	p.text("name", pl.Name)
	p.text("description", pl.Description)
	p.when(!validRepo(pl.Repo), "repo %q must be a GitHub owner/name", pl.Repo)
	p.httpsURL("source", pl.Source)
	p.deprecated("deprecated", pl.Deprecated)
	return p
}

func checkVersion(name string, v *regVersion) []string {
	var p problems
	p.when(v.Version != name, "version %q must equal the file name %q", v.Version, name)
	sv, err := semver.StrictNewVersion(v.Version)
	p.when(err != nil || sv.Metadata() != "", "version %q is not semver without build metadata", v.Version)
	if v.legacy() {
		p.artifact("", regArtifact{URL: v.URL, SHA256: v.SHA256, Size: v.Size})
	} else {
		p.when(v.URL != "" || v.SHA256 != "" || v.Size != 0, "a version lists artifacts or the top-level url, sha256 and size, not both")
		seen := map[string]string{}
		for _, plat := range slices.Sorted(maps.Keys(v.Artifacts)) {
			a := v.Artifacts[plat]
			p.when(!manifest.KnownPlatform(plat), "artifacts: platform %q is not one of %v", plat, manifest.KnownPlatforms)
			p.artifact("artifacts."+plat+".", a)
			// A package carries one platform: one package for two keys
			// would be a package of several.
			if other, dup := seen[a.SHA256]; dup {
				p.addf("artifacts.%s is the package of %s: each platform has a package of its own", plat, other)
			}
			seen[a.SHA256] = plat
		}
	}
	_, err = semver.NewConstraint(v.HostCompat)
	p.when(err != nil, "host_compat %q is not a semver range", v.HostCompat)
	p.when(v.ReleaseURL == "", "release_url is required")
	p.httpsURL("release_url", v.ReleaseURL)
	p.when(v.SourceDigest != "" && !sourceDigestRe.MatchString(v.SourceDigest), "source_digest must be sha256:<64 lowercase hex digits>")
	p.deprecated("deprecated", v.Deprecated)
	return p
}

// artifact checks the url, sha256 and size of a package; field prefixes
// them.
func (p *problems) artifact(field string, a regArtifact) {
	u, err := url.Parse(a.URL)
	p.when(a.URL == "" || err != nil || strings.ContainsAny(a.URL, " \t\r\n") || u.Fragment != "" || !strings.HasSuffix(u.Path, PackageExt),
		"%surl %q is invalid (a %s file)", field, a.URL, PackageExt)
	p.when(!regSHA256Re.MatchString(a.SHA256), "%ssha256 must be 64 lowercase hex digits", field)
	p.when(a.Size <= 0 || a.Size > runtimecontract.PluginPackageMaxBytes, "%ssize must be 1..%d", field, runtimecontract.PluginPackageMaxBytes)
}

// artifactsMinHost is the first core that reads a version's artifacts; a
// store version listing them must not admit an older one (CONTRACTS §11.1):
// an older core ignores artifacts and finds no package to install.
const artifactsMinHost = "0.1.325"

// admitsPreArtifactsHost reports whether hostCompat admits a core older than
// artifactsMinHost. It samples: it tries the last core before artifacts and
// two early ones, not every older version, which catches the ranges
// registrations use (">=0.1.x", "^0.1", "<0.2.0"); a range that excludes all
// three samples but admits another old core slips through.
func admitsPreArtifactsHost(hostCompat string) bool {
	c, err := semver.NewConstraint(hostCompat)
	if err != nil {
		return false // checkVersion reports it
	}
	for _, old := range []string{"0.1.324", "0.1.0", "0.0.1"} {
		if c.Check(semver.MustParse(old)) {
			return true
		}
	}
	return false
}

// newestVersion is the highest version of e accepted by keep (nil: none).
func (e *regEntry) newestVersion(keep func(*regVersion) bool) *regVersion {
	for _, v := range e.sortedVersions() {
		if keep(v) {
			return v
		}
	}
	return nil
}

// sortedVersions lists the versions newest first.
func (e *regEntry) sortedVersions() []*regVersion {
	out := make([]*regVersion, 0, len(e.versions))
	for _, v := range e.versions {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b *regVersion) int {
		if c := semver.MustParse(b.Version).Compare(semver.MustParse(a.Version)); c != 0 {
			return c
		}
		return strings.Compare(b.Version, a.Version)
	})
	return out
}
