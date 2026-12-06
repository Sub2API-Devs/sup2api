package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// checkResult is what `registry check` reports (--json prints it as is).
type checkResult struct {
	OK                bool            `json:"ok"`
	NeedsManualReview bool            `json:"needs_manual_review"`
	Publisher         string          `json:"publisher,omitempty"`
	Errors            []string        `json:"errors"`
	ManualReview      []string        `json:"manual_review"`
	Versions          []versionReport `json:"versions"`
}

// versionReport describes one verified new version, or the platforms a
// published version gained (Appended).
type versionReport struct {
	Plugin        string           `json:"plugin"`
	Version       string           `json:"version"`
	URL           string           `json:"url"` // the primary package's
	SHA256        string           `json:"sha256"`
	Size          int64            `json:"size"`
	Platforms     []string         `json:"platforms"`
	Appended      []string         `json:"appended,omitempty"`
	Previous      string           `json:"previous,omitempty"`
	PreviousError string           `json:"previous_error,omitempty"`
	Changes       *manifestChanges `json:"changes"`
}

// cmdRegistryCheck reviews a registry pull request: the head checkout
// against the base checkout.
func cmdRegistryCheck(args []string, stdout, stderr io.Writer) error {
	fs := newFlagSet("registry check", stderr)
	head := fs.String("registry", "", "registry checkout of the pull request head (required)")
	base := fs.String("base", "", "registry checkout of the pull request base (required)")
	author := fs.String("author", "", "GitHub login of the pull request author (required)")
	summary := fs.String("summary", "", "also write the Markdown summary to this file")
	asJSON := fs.Bool("json", false, "print the result as JSON instead of Markdown")
	promotion := fs.Bool("promotion", false, "the pull request promotes develop to main: skip the author, one-publisher and package checks done on develop")
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	if *head == "" || *base == "" || *author == "" {
		return errors.New("--registry, --base and --author are required")
	}
	res := runRegistryCheck(*head, *base, *author, *promotion, newRemote())
	if err := reportCheck(res, *summary, *asJSON, stdout); err != nil {
		return err
	}
	if !res.OK {
		return fmt.Errorf("%d problem(s)", len(res.Errors))
	}
	return nil
}

func reportCheck(res *checkResult, summary string, asJSON bool, stdout io.Writer) error {
	md := checkMarkdown(res)
	if summary != "" {
		if err := os.WriteFile(summary, []byte(md), 0o644); err != nil {
			return err
		}
	}
	out := []byte(md)
	if asJSON {
		var err error
		if out, err = encodeJSON(res); err != nil {
			return err
		}
	}
	_, err := stdout.Write(out)
	return err
}

// checker holds one review. A promotion (develop merged into main) brings
// changes each checked by its own pull request on develop: it is held to the
// file rules and the immutability of published versions only, and lists its
// new versions for the maintainer instead of downloading them again.
type checker struct {
	head, base *registry
	author     string
	promotion  bool
	remote     *remote
	res        *checkResult
	owners     map[string]bool             // publishers whose files change
	previous   map[string]*previousPackage // by plugin ref
}

// previousPackage is the version a plugin's new versions are compared with.
type previousPackage struct {
	version string
	info    *pkgInfo
	err     string
}

func runRegistryCheck(headRoot, baseRoot, author string, promotion bool, r *remote) *checkResult {
	budget := int64(checkDownloadBudget)
	r.budget = &budget
	c := &checker{author: author, promotion: promotion, remote: r, owners: map[string]bool{}, previous: map[string]*previousPackage{},
		res: &checkResult{Errors: []string{}, ManualReview: []string{}, Versions: []versionReport{}}}
	var err error
	c.head, err = loadRegistry(headRoot, false)
	c.lines(err, c.fail, "")
	c.base, err = loadRegistry(baseRoot, false)
	// A base that fails today's rules (they were tightened) is read as far
	// as it loads; a person looks at the pull request.
	c.lines(err, c.manual, "the base does not pass the current checks: ")
	changes, err := diffTrees(baseRoot, headRoot)
	c.lines(err, c.fail, "")
	if len(c.res.Errors) == 0 {
		c.review(changes)
	}
	c.res.OK = len(c.res.Errors) == 0
	c.res.NeedsManualReview = len(c.res.ManualReview) > 0
	if len(c.owners) == 1 {
		c.res.Publisher = slices.Collect(maps.Keys(c.owners))[0]
	}
	return c.res
}

// lines reports each line of a joined error through add.
func (c *checker) lines(err error, add func(string, ...any), prefix string) {
	if err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			add("%s%s", prefix, line)
		}
	}
}

func (c *checker) fail(format string, args ...any) {
	c.res.Errors = append(c.res.Errors, fmt.Sprintf(format, args...))
}

func (c *checker) manual(format string, args ...any) {
	c.res.ManualReview = append(c.res.ManualReview, fmt.Sprintf(format, args...))
}

// review applies the rules to every changed file.
func (c *checker) review(changes []fileChange) {
	byPlugin := map[string][]fileChange{}
	for _, ch := range changes {
		if ref := c.classify(ch); ref != "" {
			byPlugin[ref] = append(byPlugin[ref], ch)
		}
	}
	for _, ref := range slices.Sorted(maps.Keys(byPlugin)) {
		c.pluginChanges(ref, byPlugin[ref])
	}
	if len(c.owners) > 1 && !c.promotion {
		c.fail("a pull request may change the files of one publisher only; this one changes %s", strings.Join(slices.Sorted(maps.Keys(c.owners)), ", "))
	}
}

// classify reviews a change outside the plugin directories and returns the
// plugin ref of one inside them: the publisher always comes from the path.
func (c *checker) classify(ch fileChange) string {
	dir, rest, _ := strings.Cut(ch.path, "/")
	switch {
	case strings.ContainsFunc(ch.path, unicode.IsControl):
		c.fail("%q: a path with control characters", ch.path)
	case dir == regPublishersDir:
		c.owners[strings.TrimSuffix(rest, regJSONExt)] = true
		c.manual("%s: publisher file %s", ch.path, ch.kind)
	case dir == regPluginsDir:
		parts := strings.SplitN(rest, "/", 3)
		c.owners[parts[0]] = true
		if len(parts) == 3 {
			return regRef(parts[0], parts[1])
		}
		c.manual("%s %s", ch.path, ch.kind)
	default:
		c.manual("%s: %s outside %s/ and %s/", ch.path, ch.kind, regPublishersDir, regPluginsDir)
	}
	return ""
}

// pluginChanges reviews the changed files of plugins/<ref>/.
func (c *checker) pluginChanges(ref string, chs []fileChange) {
	pub, _, _ := strings.Cut(ref, refSep)
	old, cur := c.base.plugins[ref], c.head.plugins[ref]
	what := pluginDir(ref)
	switch {
	case old == nil:
		c.manual("%s: new plugin", what)
		if _, known := c.base.publishers[pub]; known {
			c.requireAuthor(pub, what)
		}
	case cur == nil:
		c.manual("%s: plugin removed", what)
	default:
		c.requireAuthor(pub, what)
	}
	for _, ch := range chs {
		c.pluginFileChange(ref, ch)
	}
}

func (c *checker) pluginFileChange(ref string, ch fileChange) {
	rel := strings.TrimPrefix(ch.path, pluginDir(ref)+"/")
	ver, isVersion := strings.CutPrefix(rel, regVersionsDir+"/")
	ver = strings.TrimSuffix(ver, regJSONExt)
	old := c.baseVersion(ref, ver)
	switch {
	case !isVersion:
		c.manual("%s %s", ch.path, ch.kind)
	case ch.kind == changeDeleted:
		c.manual("%s: version %s deleted", ch.path, ver)
	case ch.kind == changeModified && old != nil:
		c.immutable(ref, ch.path, old, c.head.plugins[ref].versions[ver])
	case c.promotion:
		c.manual("%s: version %s promoted from develop", ch.path, ver)
	default: // added, or a base version that did not load
		c.verifyNew(ref, c.head.plugins[ref].versions[ver])
	}
}

func (c *checker) baseVersion(ref, ver string) *regVersion {
	if e := c.base.plugins[ref]; e != nil {
		return e.versions[ver]
	}
	return nil
}

// requireAuthor fails unless the author is one of the base publisher's
// GitHub logins and the publisher is active.
func (c *checker) requireAuthor(pubID, what string) {
	pub := c.base.publishers[pubID]
	switch {
	case c.promotion: // each change was checked on develop
	case pub == nil:
		c.manual("%s: publisher %s did not load from the base, the author is not checked", what, pubID)
	case pub.Status != "active":
		c.fail("%s: publisher %s is %s", what, pubID, pub.Status)
	case !slices.ContainsFunc(pub.GitHub, func(l string) bool { return strings.EqualFold(l, c.author) }):
		c.fail("%s: %s is not in the github list of %s/%s%s", what, c.author, regPublishersDir, pubID, regJSONExt)
	}
}

// immutable allows a published version file only to gain (or reword) its
// deprecation and to gain artifacts: the package of a platform the release
// added (verifyAppended). An artifact once listed never changes or goes.
func (c *checker) immutable(ref, file string, old, cur *regVersion) {
	o, n := *old, *cur
	if o.Deprecated != nil && n.Deprecated == nil {
		c.fail("%s: a deprecation cannot be removed", file)
	}
	o.Deprecated, n.Deprecated = nil, nil
	var added []string
	if !o.legacy() && !n.legacy() {
		for plat, a := range o.Artifacts {
			if b, ok := n.Artifacts[plat]; !ok || a != b {
				c.fail("%s: artifacts.%s of a published version cannot change or go", file, plat)
				return
			}
		}
		for plat := range n.Artifacts {
			if _, ok := o.Artifacts[plat]; !ok {
				added = append(added, plat)
			}
		}
		n.Artifacts = o.Artifacts
	}
	if !equalVersion(o, n) {
		c.fail("%s: a published version may only add deprecated and artifacts; %s", file, versionMismatch(o, n))
		return
	}
	if len(added) > 0 {
		slices.Sort(added)
		if c.promotion {
			c.manual("%s: artifacts %s promoted from develop", file, strings.Join(added, ", "))
			return
		}
		c.verifyAppended(ref, file, old, cur, added)
	}
}

// verifyAppended checks the artifacts a published version gained: each is
// an asset of the version's release, a package of its platform only, and a
// platform package of the version (compare: manifest.json, source.json and
// the shared digest of an artifact already listed).
func (c *checker) verifyAppended(ref, file string, old, cur *regVersion, added []string) {
	p := &c.head.plugins[ref].plugin
	_, primary := old.primary()
	tag, err := releaseAssetTag(p.Repo, primary.URL)
	var rel *ghRelease
	var ref0 *pkgInfo
	if err == nil {
		rel, err = c.remote.release(p.Repo, tag)
	}
	if err == nil {
		ref0, err = c.remote.fetchPackage(p, primary.URL)
	}
	if err != nil {
		c.fail("%s: %v", file, err)
		return
	}
	for _, plat := range added {
		a := cur.Artifacts[plat]
		if err := c.appendedArtifact(p, rel, plat, a, ref0, cur); err != nil {
			c.fail("%s: artifacts.%s: %v", file, plat, err)
			return
		}
	}
	// The gained packages share the reviewed manifest: nothing changes.
	_, a := cur.primary()
	c.res.Versions = append(c.res.Versions, versionReport{Plugin: ref, Version: cur.Version, URL: a.URL, SHA256: a.SHA256, Size: a.Size,
		Platforms: slices.Sorted(maps.Keys(cur.platforms())), Appended: added, Changes: compareManifests(factsOf(ref0), factsOf(ref0))})
}

// appendedArtifact checks one gained artifact against its release asset and
// the version's reference package ref0.
func (c *checker) appendedArtifact(p *regPlugin, rel *ghRelease, plat string, a regArtifact, ref0 *pkgInfo, v *regVersion) error {
	asset, err := rel.asset(a.URL)
	if err != nil {
		return err
	}
	info, err := c.remote.fetchPackage(p, a.URL)
	if err == nil {
		err = rel.backs(p, asset, info)
	}
	if err != nil {
		return err
	}
	got, err := assetPlatform(p.Key, v.Version, asset.Name, info)
	if err != nil {
		return err
	}
	if got != plat {
		return fmt.Errorf("asset %s is the package of %s", asset.Name, got)
	}
	if info.sha256 != a.SHA256 || info.size != a.Size {
		return fmt.Errorf("the package is sha256 %s, %d bytes; the file says %s, %d", info.sha256, info.size, a.SHA256, a.Size)
	}
	if d := samePlatformSet(ref0, info); len(d) > 0 {
		return fmt.Errorf("not a platform package of the version: %s", strings.Join(d, "; "))
	}
	return nil
}

// verifyNew reads the release a new version's url names, downloads its
// packages and compares the version file with what they say, source_digest
// included (the package's source.json).
func (c *checker) verifyNew(ref string, v *regVersion) {
	file := path.Join(pluginDir(ref), regVersionsDir, v.Version+regJSONExt)
	p := &c.head.plugins[ref].plugin
	_, primary := v.primary()
	tag, err := releaseAssetTag(p.Repo, primary.URL)
	var info *pkgInfo
	var want regVersion
	if err == nil {
		info, want, err = c.remote.releaseVersion(p, tag)
	}
	if err != nil {
		c.fail("%s: %v", file, err)
		return
	}
	want.Deprecated = v.Deprecated
	if !equalVersion(want, *v) {
		c.fail("%s: does not match the package: %s", file, versionMismatch(*v, want))
		return
	}
	prev := c.previousOf(ref)
	c.res.Versions = append(c.res.Versions, versionReport{Plugin: ref, Version: v.Version, URL: primary.URL, SHA256: primary.SHA256,
		Size: primary.Size, Platforms: slices.Sorted(maps.Keys(v.platforms())), Previous: prev.version, PreviousError: prev.err,
		Changes: compareManifests(factsOf(prev.info), factsOf(info))})
}

// previousOf is the newest non-deprecated version the base lists for ref,
// downloaded once per plugin.
func (c *checker) previousOf(ref string) *previousPackage {
	if prev, ok := c.previous[ref]; ok {
		return prev
	}
	prev := &previousPackage{}
	c.previous[ref] = prev
	old := c.base.plugins[ref]
	if old == nil {
		return prev
	}
	if v := old.newestVersion(func(v *regVersion) bool { return v.Deprecated == nil }); v != nil {
		prev.version = v.Version
		_, primary := v.primary()
		info, err := c.remote.fetchPackage(&old.plugin, primary.URL)
		if prev.info = info; err != nil {
			prev.err = err.Error()
		}
	}
	return prev
}

// versionMismatch lists the fields where file and want differ.
func versionMismatch(file, want regVersion) string {
	fields := [][3]string{
		{"version", file.Version, want.Version},
		{"url", file.URL, want.URL},
		{"sha256", file.SHA256, want.SHA256},
		{"size", strconv.FormatInt(file.Size, 10), strconv.FormatInt(want.Size, 10)},
		{"host_compat", file.HostCompat, want.HostCompat},
		{"release_url", file.ReleaseURL, want.ReleaseURL},
		{"source_digest", file.SourceDigest, want.SourceDigest},
	}
	var out []string
	for _, f := range fields {
		if f[1] != f[2] {
			out = append(out, fmt.Sprintf("%s is %q, expected %q", f[0], f[1], f[2]))
		}
	}
	plats := map[string]bool{}
	for plat := range file.Artifacts {
		plats[plat] = true
	}
	for plat := range want.Artifacts {
		plats[plat] = true
	}
	for _, plat := range slices.Sorted(maps.Keys(plats)) {
		a, inFile := file.Artifacts[plat]
		b, inWant := want.Artifacts[plat]
		switch {
		case !inWant:
			out = append(out, fmt.Sprintf("artifacts.%s is not expected", plat))
		case !inFile:
			out = append(out, fmt.Sprintf("artifacts.%s is missing", plat))
		case a != b:
			out = append(out, fmt.Sprintf("artifacts.%s is %+v, expected %+v", plat, a, b))
		}
	}
	return strings.Join(out, "; ")
}
