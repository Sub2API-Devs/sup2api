package pkg

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// Artifact is the package of one platform of a store version (index.json v2
// version entry artifacts, plugin_versions.artifacts).
type Artifact struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Artifacts are a store version's packages by platform key ("linux-amd64").
// Nil for a version with one package for every node (uploaded, built in,
// recorded before, or listed by an index without artifacts).
type Artifacts map[string]Artifact

// ParseArtifacts reads plugin_versions.artifacts (NULL: nil).
func ParseArtifacts(raw []byte) (Artifacts, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var a Artifacts
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("plugin_versions.artifacts: %w", err)
	}
	if len(a) == 0 {
		return nil, nil
	}
	return a, nil
}

// Supports reports whether a lists a package for platform.
func (a Artifacts) Supports(platform string) bool {
	_, ok := a[platform]
	return ok
}

// HasSHA256 reports whether a lists a package of sha256 (any case).
func (a Artifacts) HasSHA256(sha256 string) bool {
	for _, art := range a {
		if strings.EqualFold(art.SHA256, sha256) {
			return true
		}
	}
	return false
}

// PackageSupports reports whether a package (manifest m, files) carries the
// plugin binary and every exec helper of platform, what the host of that
// platform requires (check.Validate).
func PackageSupports(m *manifest.Manifest, files map[string][]byte) func(platform string) bool {
	return func(platform string) bool {
		goos, goarch, ok := manifest.SplitPlatform(platform)
		if !ok || m.Entry.GRPC == nil || !check.HasBinary(files, check.BinaryPath(m.Entry.GRPC.Binaries, goos, goarch), goos) {
			return false
		}
		for _, hp := range m.HostPermissions {
			bins, _ := check.StringList(hp.Scope, "binaries")
			if hp.ID != "exec" {
				continue
			}
			for _, tpl := range bins {
				if !check.HasBinary(files, check.BinaryPath(tpl, goos, goarch), goos) {
					return false
				}
			}
		}
		return true
	}
}

// Platform issue codes (PlatformIssue.Code).
const (
	// IssuePlatformUnsupported: the version has no package for a platform
	// some live node runs.
	IssuePlatformUnsupported = "platform_unsupported"
	// IssueNodePlatformMissing: a live node's platform has no package.
	IssueNodePlatformMissing = "node_platform_missing"
	// IssueNodePlatformUnknown: a live node does not report its platform
	// (its core is too old).
	IssueNodePlatformUnknown = "node_platform_unknown"
	// IssueClusterUnknown: the live nodes could not be read.
	IssueClusterUnknown = "cluster_unknown"
)

// PlatformIssue is one reason a version cannot run on every live node.
type PlatformIssue struct {
	Code     string `json:"code"`
	NodeID   string `json:"node_id,omitempty"`
	Platform string `json:"platform,omitempty"`
	Message  string `json:"message"`
}

// PlatformIssues checks a version against the live nodes (core.
// ClusterPlatforms): supported tells whether it has a package for a
// platform (Artifacts.Supports, PackageSupports). Each platform without a
// package gives one IssuePlatformUnsupported, followed by an
// IssueNodePlatformMissing for each node running it; a node without a
// platform gives IssueNodePlatformUnknown. Nil when every node is covered.
func PlatformIssues(nodes []core.NodePlatform, supported func(platform string) bool) []PlatformIssue {
	var unsupported []string
	var perNode []PlatformIssue
	for _, n := range nodes {
		switch {
		case n.Platform == "":
			perNode = append(perNode, PlatformIssue{Code: IssueNodePlatformUnknown, NodeID: n.NodeID,
				Message: fmt.Sprintf("node %s does not report its platform: its core is too old", n.NodeID)})
		case !supported(n.Platform):
			if !slices.Contains(unsupported, n.Platform) {
				unsupported = append(unsupported, n.Platform)
			}
			perNode = append(perNode, PlatformIssue{Code: IssueNodePlatformMissing, NodeID: n.NodeID, Platform: n.Platform,
				Message: fmt.Sprintf("node %s (%s) has no package", n.NodeID, n.Platform)})
		}
	}
	var out []PlatformIssue
	for _, p := range unsupported {
		out = append(out, PlatformIssue{Code: IssuePlatformUnsupported, Platform: p, Message: p + " is not supported"})
	}
	return append(out, perNode...)
}

// ErrPlatformUnavailable is the 409 of a version that cannot run on every
// live node; details.issues lists the PlatformIssues.
var ErrPlatformUnavailable = core.NewError(http.StatusConflict, "platform_unavailable", "the plugin version has no package for every node's platform")

// CheckClusterPlatforms is the platform check before an install or update:
// every live node's platform must be supported (PlatformIssues), and the
// live nodes must be readable. It fails with ErrPlatformUnavailable.
// nodes nil (a core without a node registry: tests, dev) checks this node
// alone, as self.
func CheckClusterPlatforms(ctx context.Context, nodes core.NodeRegistry, self string, supported func(platform string) bool) error {
	if issues := ReadClusterPlatforms(ctx, nodes, self).Issues(supported); len(issues) > 0 {
		return PlatformError(issues)
	}
	return nil
}

// ClusterPlatforms are the live nodes' platforms read once
// (ReadClusterPlatforms), to check many versions against (the store
// listing).
type ClusterPlatforms struct {
	nodes []core.NodePlatform
	err   error // the live nodes could not be read
}

// ReadClusterPlatforms reads the live nodes' platforms (core.
// ClusterPlatforms); nodes nil reads this node alone, as self.
func ReadClusterPlatforms(ctx context.Context, nodes core.NodeRegistry, self string) ClusterPlatforms {
	if nodes == nil {
		return ClusterPlatforms{nodes: []core.NodePlatform{{NodeID: "self", Platform: self}}}
	}
	live, err := core.ClusterPlatforms(ctx, nodes)
	return ClusterPlatforms{nodes: live, err: err}
}

// Issues checks a version against c (PlatformIssues): when the live nodes
// could not be read, the one IssueClusterUnknown.
func (c ClusterPlatforms) Issues(supported func(platform string) bool) []PlatformIssue {
	if c.err != nil {
		return []PlatformIssue{{Code: IssueClusterUnknown,
			Message: "the platforms of the live nodes could not be read: " + c.err.Error()}}
	}
	return PlatformIssues(c.nodes, supported)
}

// PlatformError is ErrPlatformUnavailable with issues.
func PlatformError(issues []PlatformIssue) *core.Error {
	msgs := make([]string, len(issues))
	for i, is := range issues {
		msgs[i] = is.Message
	}
	return ErrPlatformUnavailable.WithMessage(ErrPlatformUnavailable.Message + ": " + strings.Join(msgs, "; ")).
		WithDetails(map[string]any{"issues": issues})
}
