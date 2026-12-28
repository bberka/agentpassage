package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// ValidSections lists the logical top-level sections that may appear in a
// bundle manifest.
var ValidSections = []string{"docs", "skills", "mcp", "config", "secrets", "logins", "sessions", "usage"}

// SourceInfo describes where a bundle was exported from without storing
// machine-specific user or home directory details.
type SourceInfo struct {
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	DataDirKind string `json:"data_dir_kind"`
}

// FileEntry describes one regular file stored in a bundle.
type FileEntry struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Mode    uint32 `json:"mode"`
	SHA256  string `json:"sha256"`
	Section string `json:"section"`
}

// SymlinkEntry records a symlink using logical relative paths only.
type SymlinkEntry struct {
	Link             string `json:"link"`
	Target           string `json:"target"`
	DereferencedFrom string `json:"dereferenced_from,omitempty"`
}

// MachinePath records a value that is specific to the source machine and may
// need rewriting on import.
type MachinePath struct {
	Field   string `json:"field"`
	Account string `json:"account,omitempty"`
	Value   string `json:"value"`
	Note    string `json:"note,omitempty"`
}

// AuthItem records how an account authenticates so the importer knows whether
// it can move or must be re-established.
type AuthItem struct {
	Account string `json:"account"`
	Backend string `json:"backend"`
	Kind    string `json:"kind"`
}

// Manifest is the versioned metadata stored alongside bundle files.
type Manifest struct {
	SchemaVersion int            `json:"schema_version"`
	CreatedAt     time.Time      `json:"created_at"`
	APXVersion    string         `json:"apx_version"`
	Source        SourceInfo     `json:"source"`
	Sections      []string       `json:"sections"`
	Files         []FileEntry    `json:"files"`
	Symlinks      []SymlinkEntry `json:"symlinks"`
	MachinePaths  []MachinePath  `json:"machine_paths"`
	AuthItems     []AuthItem     `json:"auth_items"`
}

// Validate checks the manifest structure, logical paths, sizes, hashes and
// uniqueness constraints.
func (m *Manifest) Validate() error {
	if m == nil {
		return fmt.Errorf("%w: nil manifest", ErrInvalidBundle)
	}
	if m.SchemaVersion != SchemaVersion {
		return fmt.Errorf("%w: schema version %d", ErrUnsupportedVersion, m.SchemaVersion)
	}
	if m.CreatedAt.IsZero() {
		return fmt.Errorf("%w: created_at is required", ErrInvalidBundle)
	}
	if !utf8.ValidString(m.APXVersion) {
		return fmt.Errorf("%w: apx_version is not valid UTF-8", ErrInvalidBundle)
	}
	if !utf8.ValidString(m.Source.OS) || !utf8.ValidString(m.Source.Arch) || !utf8.ValidString(m.Source.DataDirKind) {
		return fmt.Errorf("%w: source info is not valid UTF-8", ErrInvalidBundle)
	}

	validSections := make(map[string]bool, len(ValidSections))
	for _, s := range ValidSections {
		validSections[s] = true
	}
	seenSection := make(map[string]bool, len(m.Sections))
	for _, s := range m.Sections {
		if !validSections[s] {
			return fmt.Errorf("%w: invalid section %q", ErrInvalidBundle, s)
		}
		if seenSection[s] {
			return fmt.Errorf("%w: duplicate section %q", ErrInvalidBundle, s)
		}
		seenSection[s] = true
	}

	seenFiles := make(map[string]bool, len(m.Files))
	for i := range m.Files {
		f := &m.Files[i]
		if !validSections[f.Section] {
			return fmt.Errorf("%w: file %q has invalid section %q", ErrInvalidBundle, f.Path, f.Section)
		}
		if err := validateLogicalPath("file path", f.Path); err != nil {
			return err
		}
		first, _, ok := strings.Cut(f.Path, "/")
		if !ok || first != f.Section {
			return fmt.Errorf("%w: file %q must be under section %q/", ErrInvalidBundle, f.Path, f.Section)
		}
		if f.Size < 0 {
			return fmt.Errorf("%w: file %q has negative size", ErrInvalidBundle, f.Path)
		}
		if f.Mode > 0o7777 {
			return fmt.Errorf("%w: file %q has invalid mode %#o", ErrInvalidBundle, f.Path, f.Mode)
		}
		decoded, err := hex.DecodeString(f.SHA256)
		if err != nil || len(decoded) != sha256.Size || f.SHA256 != strings.ToLower(f.SHA256) {
			return fmt.Errorf("%w: file %q has invalid sha256", ErrInvalidBundle, f.Path)
		}
		if seenFiles[f.Path] {
			return fmt.Errorf("%w: duplicate file path %q", ErrInvalidBundle, f.Path)
		}
		seenFiles[f.Path] = true
	}

	seenLinks := make(map[string]bool, len(m.Symlinks))
	for i := range m.Symlinks {
		s := &m.Symlinks[i]
		if err := validateLogicalPath("symlink link", s.Link); err != nil {
			return err
		}
		if err := validateLogicalPath("symlink target", s.Target); err != nil {
			return err
		}
		if s.DereferencedFrom != "" {
			if err := validateLogicalPath("symlink dereferenced_from", s.DereferencedFrom); err != nil {
				return err
			}
		}
		if seenLinks[s.Link] {
			return fmt.Errorf("%w: duplicate symlink %q", ErrInvalidBundle, s.Link)
		}
		if seenFiles[s.Link] && !(s.DereferencedFrom == s.Link && s.Target == s.Link) {
			return fmt.Errorf("%w: symlink %q collides with file path", ErrInvalidBundle, s.Link)
		}
		seenLinks[s.Link] = true
	}

	for i := range m.MachinePaths {
		mp := &m.MachinePaths[i]
		if mp.Field == "" {
			return fmt.Errorf("%w: machine path %d is missing field", ErrInvalidBundle, i)
		}
		if strings.ContainsRune(mp.Field, 0) || strings.ContainsRune(mp.Value, 0) || strings.ContainsRune(mp.Note, 0) || strings.ContainsRune(mp.Account, 0) {
			return fmt.Errorf("%w: machine path %d contains NUL", ErrInvalidBundle, i)
		}
	}

	for i := range m.AuthItems {
		item := &m.AuthItems[i]
		if item.Kind == "" {
			return fmt.Errorf("%w: auth item %d is missing kind", ErrInvalidBundle, i)
		}
		if strings.ContainsRune(item.Account, 0) || strings.ContainsRune(item.Backend, 0) || strings.ContainsRune(item.Kind, 0) {
			return fmt.Errorf("%w: auth item %d contains NUL", ErrInvalidBundle, i)
		}
	}

	return nil
}

// validateLogicalPath validates a slash-separated relative path that must stay
// inside the logical bundle tree.
func validateLogicalPath(label, p string) error {
	if p == "" {
		return fmt.Errorf("%w: %s is empty", ErrInvalidBundle, label)
	}
	if !utf8.ValidString(p) {
		return fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalidBundle, label)
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("%w: %s contains NUL", ErrInvalidBundle, label)
	}
	if strings.ContainsRune(p, '\\') {
		return fmt.Errorf("%w: %s %q must use forward slashes", ErrInvalidBundle, label, p)
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("%w: %s %q must be relative", ErrInvalidBundle, label, p)
	}
	if len(p) >= 2 && p[1] == ':' && isASCIIAlpha(p[0]) {
		return fmt.Errorf("%w: %s %q must not contain a drive letter", ErrInvalidBundle, label, p)
	}
	if path.Clean(p) != p {
		return fmt.Errorf("%w: %s %q is not clean", ErrInvalidBundle, label, p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("%w: %s %q contains invalid component %q", ErrInvalidBundle, label, p, part)
		}
	}
	if !filepath.IsLocal(filepath.FromSlash(p)) {
		return fmt.Errorf("%w: %s %q is not a local path", ErrInvalidBundle, label, p)
	}
	return nil
}

func isASCIIAlpha(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
