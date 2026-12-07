package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
)

var requiredCapabilities = []string{
	"whole-catalog", "support-and-attribution", "both-user-indices", "explicit-home",
	"independent-copies", "managed-refresh-drop", "neutral-content",
	"refuse-collisions-redirects", "preserve-unmanaged-state", "inspect-recover-retry",
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func validDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && s == strings.ToLower(s)
}

func safeRef(s string) bool {
	if len(s) == 0 || len(s) > 160 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._:/-", c)) {
			return false
		}
	}
	return !strings.Contains(s, "://") && !strings.Contains(s, "..")
}

func validIdentity(i Identity) bool {
	u, err := url.Parse(i.Source.Repository)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return false
	}
	if strings.ContainsAny(i.Source.Repository, "\r\n\t") {
		return false
	}
	revision, err := hex.DecodeString(i.Source.Revision)
	return err == nil && (len(revision) == 20 || len(revision) == 32) &&
		validDigest(i.Digest) && safeRef(i.ArtifactRef) && safeRef(i.ApprovalRef) &&
		i.Scope == "catalog-index-content" && i.Protocol == Protocol
}

func compatible(c Compatibility, targets map[string]string) bool {
	if c.Protocol != Protocol || c.Runtime != runtime.GOOS+"/"+runtime.GOARCH ||
		!safeRef(c.InspectionRef) || !safeRef(c.RetryRef) {
		return false
	}
	for _, agent := range []string{"claude", "codex"} {
		if targets[agent] == "" || !slices.Contains(c.Agents, agent) {
			return false
		}
	}
	for _, required := range requiredCapabilities {
		if !slices.Contains(c.Capabilities, required) {
			return false
		}
	}
	return true
}

func readArtifact(path string, i Identity) (Artifact, error) {
	var a Artifact
	if !filepath.IsAbs(path) || noRedirect(path) != nil {
		return a, errors.New("unsafe acquisition path")
	}
	f, err := os.Open(path)
	if err != nil {
		return a, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		return a, errors.New("artifact is not a file")
	}
	b, err := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if err != nil || len(b) > 4<<20 || digest(b) != i.Digest {
		return a, errors.New("artifact integrity mismatch")
	}
	if err := decode(b, &a); err != nil {
		return a, err
	}
	if a.Protocol != Protocol || a.Source != i.Source || len(a.Catalog) == 0 || len(a.Entries) == 0 || !safeRef(a.InspectionRef) || !safeRef(a.RetryRef) {
		return a, errors.New("artifact source or catalog mismatch")
	}
	seen := map[string]bool{}
	for _, item := range a.Catalog {
		if !safeRef(item) || seen[item] {
			return a, errors.New("invalid catalog")
		}
		seen[item] = true
	}
	paths := map[string]bool{}
	coverage := map[string]bool{}
	for _, e := range a.Entries {
		if !safeManagedPath(e.Path) || !validDigest(e.Digest) || paths[e.Path] {
			return a, errors.New("invalid mapping")
		}
		paths[e.Path] = true
		if e.Agent != "claude" && e.Agent != "codex" && e.Agent != "shared" {
			return a, errors.New("invalid agent")
		}
		switch e.Kind {
		case "skill", "resource", "attribution":
			if !seen[e.Catalog] {
				return a, errors.New("missing catalog owner")
			}
		case "index":
			if e.Catalog != "" || e.Agent == "shared" {
				return a, errors.New("invalid index")
			}
		default:
			return a, errors.New("unsupported entry kind")
		}
		coverage[e.Catalog+"/"+e.Kind+"/"+e.Agent] = true
	}
	for _, item := range a.Catalog {
		for _, agent := range []string{"claude", "codex"} {
			if !coverage[item+"/skill/"+agent] {
				return a, errors.New("incomplete curated catalog")
			}
		}
		if !coverage[item+"/attribution/shared"] || !coverage[item+"/resource/shared"] {
			return a, errors.New("missing supporting resources or attribution")
		}
	}
	for _, agent := range []string{"claude", "codex"} {
		if !coverage["/index/"+agent] {
			return a, errors.New("missing user index")
		}
	}
	for p := range paths {
		for parent := filepath.Dir(p); parent != "."; parent = filepath.Dir(parent) {
			if paths[parent] {
				return a, errors.New("overlapping destinations")
			}
		}
	}
	return a, nil
}

func safeManagedPath(p string) bool {
	if p == "." || !filepath.IsLocal(p) || filepath.Clean(p) != p || strings.ContainsAny(p, "\\\r\n\x00") {
		return false
	}
	parts := strings.Split(p, string(filepath.Separator))
	if strings.HasPrefix(parts[0], ".") {
		switch parts[0] {
		case ".claude", ".codex", ".agents":
			index := parts[0] == ".claude" && p == ".claude/CLAUDE.md" || parts[0] == ".codex" && p == ".codex/AGENTS.md"
			if !index && (len(parts) < 3 || parts[1] != "skills") {
				return false
			}
		default:
			return false
		}
	}
	for _, part := range parts {
		switch strings.ToLower(part) {
		case "notes", "note", "sessions", "session", "auth.json", ".credentials.json",
			".claude.json", "settings.json", "settings.local.json", "config.toml", ".gitconfig",
			".ssh", ".gnupg", ".docker", ".config", ".local", ".cache", "cache", "caches", ".kitchen-env":
			return false
		}
	}
	return true
}

func noRedirect(path string) error {
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err == nil && (info.Mode()&os.ModeSymlink != 0 || current != path && !info.IsDir()) {
			return errors.New("redirected destination")
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if current == filepath.Dir(current) {
			return nil
		}
	}
}

func fileMatches(home string, e Entry) bool {
	path := filepath.Join(home, e.Path)
	if noRedirect(path) != nil {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return false
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return false
	}
	return hex.EncodeToString(hash.Sum(nil)) == e.Digest
}

func ownership(previous *Installation, recovered []Entry) map[string]Entry {
	owned := map[string]Entry{}
	if previous != nil {
		for _, e := range previous.Entries {
			owned[e.Path] = e
		}
	}
	for _, e := range recovered {
		owned[e.Path] = e
	}
	return owned
}

func preflight(home string, a Artifact, owned map[string]Entry) bool {
	for _, e := range a.Entries {
		path := filepath.Join(home, e.Path)
		if noRedirect(path) != nil {
			return false
		}
		_, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		prior, ok := owned[e.Path]
		if err != nil || !ok || !fileMatches(home, prior) {
			return false
		}
	}
	for _, e := range owned {
		if !safeManagedPath(e.Path) || noRedirect(filepath.Join(home, e.Path)) != nil {
			return false
		}
		if _, err := os.Lstat(filepath.Join(home, e.Path)); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !fileMatches(home, e) {
			return false
		}
	}
	return true
}

func validateInstallation(inv Invocation, result SyncResult, owned map[string]Entry) bool {
	i := result.Installation
	if result.Status != "complete" || i == nil || i.Attempt != inv.Attempt ||
		i.Home != inv.Home || i.Identity != inv.Identity || !reflect.DeepEqual(i.Entries, inv.Artifact.Entries) {
		return false
	}
	desired := map[string]bool{}
	for _, e := range i.Entries {
		if !fileMatches(inv.Home, e) {
			return false
		}
		desired[e.Path] = true
	}
	for p := range owned {
		if !desired[p] {
			if noRedirect(filepath.Join(inv.Home, p)) != nil {
				return false
			}
			if _, err := os.Lstat(filepath.Join(inv.Home, p)); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
	}
	return true
}
