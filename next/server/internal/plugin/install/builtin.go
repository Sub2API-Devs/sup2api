package install

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/audit"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/plugin/pkg"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
	"github.com/Sub2API-Devs/sup2api/runtime-contract/gormpg"
	"github.com/Sub2API-Devs/sup2api/sdk/manifest"
)

// Built-in plugins ship inside the image (config Plugins.BuiltinDir). The
// core installs them at startup with every requested host permission granted,
// enables them on first install (unless listed in InstallOnlyFile) and
// upgrades enabled ones when the image carries a newer version.
// Administrators can disable them but not uninstall them.

// InstallOnlyFile, in the built-in directory, lists the keys (one per line,
// "#" comments) of built-in plugins that are installed but left disabled on
// first install: they need per-deployment configuration before they can do
// anything, so an operator enables them on purpose. Written by build-go.sh
// from BUILTIN_PLUGINS_INSTALL_ONLY. It only governs a plugin that was never
// enabled: once an operator enabled or disabled one, that choice stands.
const InstallOnlyFile = "install-only.txt"

type systemKey struct{}

// withSystem marks work done by the core itself for the built-in package with
// archive digest sha256 (no operator involved).
func withSystem(ctx context.Context, sha256 string) context.Context {
	return context.WithValue(ctx, systemKey{}, sha256)
}

func systemPackageSHA(ctx context.Context) (string, bool) {
	sha, ok := ctx.Value(systemKey{}).(string)
	return sha, ok && sha != ""
}

func isSystem(ctx context.Context) bool {
	_, ok := systemPackageSHA(ctx)
	return ok
}

// ErrBuiltin is returned when an operation is not allowed on a built-in plugin.
var ErrBuiltin = core.ErrPermissionDenied.WithMessage("built-in plugins cannot be uninstalled; disable them instead").
	WithDetails(map[string]any{"reason": "builtin"})

// IsBuiltin reports whether key is a built-in plugin.
func IsBuiltin(ctx context.Context, q *gorm.DB, key string) (bool, error) {
	var b bool
	err := pluginRow(store.G(ctx, q), key).Select("builtin").Take(&b).Error
	if store.IsNoRows(err) {
		return false, nil
	}
	return b, err
}

type builtinPkg struct {
	path     string
	key      string // the plugin id
	version  *semver.Version
	manifest *manifest.Manifest
	sha256   string
	data     []byte
}

// readInstallOnly reads InstallOnlyFile from dir; a missing file lists nothing.
func readInstallOnly(dir string) (map[string]bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, InstallOnlyFile))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]bool{}, nil
	}
	if err != nil {
		return nil, err
	}
	keys := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		keys[line] = true
	}
	return keys, sc.Err()
}

// builtinPackagePaths lists the *.s2plugin files in dir via os.ReadDir so
// unreadable directories fail explicitly instead of looking empty
// (filepath.Glob ignores directory read errors). A missing directory returns
// an empty slice without error so local runs without /opt/sub2api/builtin
// still become ready while never clearing existing builtin flags.
func builtinPackagePaths(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".s2plugin") {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// EnsureBuiltin installs, marks and enables (or upgrades) every package in
// dir, and clears builtin=true on installed plugins no longer present in dir
// once the directory was read completely and every live core node runs this
// node's version. Errors of one package are logged and do not stop the others.
// Run it on one node at a time (cluster lock); it is idempotent.
func (s *Service) EnsureBuiltin(ctx context.Context, dir string, log *slog.Logger) error {
	ctx = audit.WithSource(ctx, "builtin")
	if dir == "" {
		return nil
	}
	// Unreadable is not "empty": treating it so would enable, on every
	// deployment, the plugins that were meant to stay off.
	installOnly, err := readInstallOnly(dir)
	if err != nil {
		log.Error("builtin plugins: read "+InstallOnlyFile+"; no built-in plugin is installed", "err", err)
		return err
	}
	paths, err := builtinPackagePaths(dir)
	if err != nil {
		log.Error("builtin plugins: read directory", "dir", dir, "err", err)
		return err
	}
	// Newest version per plugin id.
	latest := map[string]*builtinPkg{}
	scanErr := false
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			log.Error("builtin plugin: read", "path", p, "err", err)
			scanErr = true
			continue
		}
		pk, err := pkg.Open(data, s.Limits())
		if err != nil {
			log.Error("builtin plugin: invalid package", "path", p, "err", err)
			scanErr = true
			continue
		}
		v, err := semver.NewVersion(pk.Manifest.Version)
		if err != nil {
			log.Error("builtin plugin: invalid version", "path", p, "version", pk.Manifest.Version)
			scanErr = true
			continue
		}
		if cur := latest[pk.Manifest.ID()]; cur == nil || v.GreaterThan(cur.version) {
			latest[pk.Manifest.ID()] = &builtinPkg{
				path: p, key: pk.Manifest.ID(), version: v,
				manifest: pk.Manifest, sha256: pk.SHA256, data: data,
			}
		}
	}
	keys := make([]string, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var failures []error
	for _, k := range keys {
		if err := s.ensureBuiltin(withSystem(ctx, latest[k].sha256), latest[k], installOnly[k], log); err != nil {
			log.Error("builtin plugin", "plugin", k, "version", latest[k].version.Original(), "err", err)
			failures = append(failures, fmt.Errorf("%s: %w", k, err))
		}
	}
	if !scanErr && len(keys) > 0 && s.canUnmarkRemovedBuiltins(ctx) {
		res := unmarkRemovedBuiltins(store.G(ctx, s.d.DB.Gorm), keys)
		if res.Error != nil {
			log.Error("builtin plugins: clear removed builtin flag", "err", res.Error)
			failures = append(failures, fmt.Errorf("unmark removed builtins: %w", res.Error))
		} else if res.RowsAffected > 0 {
			log.Info("cleared builtin flag for plugins no longer bundled", "count", res.RowsAffected)
		}
	}
	return errors.Join(failures...)
}

func (s *Service) ensureBuiltin(ctx context.Context, b *builtinPkg, installOnly bool, log *slog.Logger) error {
	version := b.version.Original()
	_, err := s.Upload(ctx, b.data, 0, UploadOptions{ExpectID: b.key, ExpectVersion: version, Source: SourceBuiltin})
	var ce *core.Error
	keptApproved := false
	switch {
	case err == nil:
	case errors.As(err, &ce) && ce.Code == core.ErrConflict.Code && strings.Contains(ce.Message, "different content"):
		// An already-approved version with different content is stored; keep
		// it as-is and never approve under system identity.
		keptApproved = true
		log.Warn("builtin plugin: approved version already stored with other content, keeping the stored one",
			"plugin", b.key, "version", version)
	default:
		return fmt.Errorf("upload %s: %w", filepath.Base(b.path), err)
	}

	g := store.G(ctx, s.d.DB.Gorm)
	if !keptApproved {
		var consent string
		if err := versionRow(g, b.key, version).Select("consent_status").Take(&consent).Error; err != nil {
			return err
		}
		if consent == ConsentAwaiting {
			var req ConsentRequest // new permissions go to their manifest defaults
			for _, hp := range b.manifest.HostPermissions {
				req.Grants = append(req.Grants, GrantInput{Permission: hp.ID})
			}
			if _, err := s.Consent(ctx, b.key, version, req, 0); err != nil {
				return fmt.Errorf("consent: %w", err)
			}
			log.Info("builtin plugin approved", "plugin", b.key, "version", version)
		}
	}
	if err := markBuiltin(g, b.key).Error; err != nil {
		return err
	}

	if s.d.Rollout == nil {
		return nil
	}
	if ro, err := s.d.Rollout.Current(ctx, b.key); err != nil || ro != nil {
		return err // a rollout is already running; the next start re-checks
	}
	var p model.Plugin
	if err := pluginRow(g, b.key).Select("status, active_version").Take(&p).Error; err != nil {
		return err
	}
	status, active := p.Status, p.ActiveVersion
	switch {
	case status == StatusInstalled && active == nil && installOnly:
		// Never enabled and install-only: an operator enables it once it is
		// configured; Enable then picks the newest approved version.
		log.Info("builtin plugin installed, left disabled (install-only)", "plugin", b.key, "version", version)
	case status == StatusInstalled && active == nil:
		// Never enabled: built-in plugins are on by default. A disabled one
		// stays disabled (the operator chose so).
		if _, err := s.d.Rollout.Enable(ctx, b.key, 0); err != nil {
			return fmt.Errorf("enable: %w", err)
		}
		log.Info("builtin plugin enabling", "plugin", b.key, "version", version)
	case status == StatusEnabled && active != nil && *active != version:
		cur, err := semver.NewVersion(*active)
		if err == nil && cur.LessThan(b.version) {
			if _, err := s.d.Rollout.Upgrade(ctx, b.key, version, 0); err != nil {
				return fmt.Errorf("upgrade: %w", err)
			}
			log.Info("builtin plugin upgrading", "plugin", b.key, "from", *active, "to", version)
		}
	}
	return nil
}

// markBuiltin marks key built-in, moving updated_at only when it was not.
func markBuiltin(db *gorm.DB, key string) *gorm.DB {
	return pluginRow(db, key).Where("NOT builtin").
		Updates(map[string]any{"builtin": true, "updated_at": gorm.Expr("now()")})
}

// unmarkRemovedBuiltins clears builtin=true on plugins absent from keys
// (keys must be non-empty), leaving status and active_version untouched.
func unmarkRemovedBuiltins(db *gorm.DB, keys []string) *gorm.DB {
	return db.Model(&model.Plugin{}).Where("builtin AND NOT (key = ANY(?))", store.Strings(keys)).
		Updates(map[string]any{"builtin": false, "updated_at": gorm.Expr("now()")})
}

// removedBuiltinsQuery checks whether any plugin outside keys still has builtin=true.
func removedBuiltinsQuery(db *gorm.DB, keys []string) *gorm.DB {
	return gormpg.ExistsQuery(db, db.Model(&model.Plugin{}).Where("builtin AND NOT (key = ANY(?))", store.Strings(keys)))
}

// canUnmarkRemovedBuiltins reports whether every live core node in the cluster
// runs this node's HostVersion. While any live node runs a different core
// version (older or newer, during upgrade or rollback), skipping unmark
// prevents oscillation between differing bundled sets.
func (s *Service) canUnmarkRemovedBuiltins(ctx context.Context) bool {
	if s.d.Nodes == nil {
		return true
	}
	nodes, err := s.d.Nodes.LiveNodes(ctx)
	if err != nil {
		return false
	}
	for _, n := range nodes {
		if n.HostVersion == "" || n.HostVersion != s.opt.HostVersion {
			return false
		}
	}
	return true
}
