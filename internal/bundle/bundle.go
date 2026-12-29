package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Container format constants.
const (
	FormatVersion = 1
	SchemaVersion = 1
	FileExtension = ".apxbundle"

	// MaxPayloadBytes caps both the encrypted payload and the decompressed
	// archive so a malicious file cannot force unbounded memory or CPU use.
	MaxPayloadBytes = 512 << 20
)

// Typed errors returned by bundle operations.
var (
	ErrInvalidBundle      = errors.New("invalid bundle")
	ErrWrongPassphrase    = errors.New("wrong passphrase")
	ErrUnsupportedVersion = errors.New("unsupported bundle version")
	ErrEmptyPassphrase    = errors.New("empty passphrase")
	ErrPayloadTooLarge    = errors.New("bundle payload too large")
)

const (
	manifestName   = "manifest.json"
	maxTarEntries  = 10_000
	filePerms      = 0o600
	maxTarNameSize = 4096
)

// Bundle is the high-level in-memory representation of a bundle.
type Bundle struct {
	Manifest Manifest
	Files    map[string][]byte
}

type bundleLimits struct {
	maxPayload      int64
	maxUncompressed int64
	maxEntries      int
}

func defaultLimits() bundleLimits {
	return bundleLimits{
		maxPayload:      MaxPayloadBytes,
		maxUncompressed: MaxPayloadBytes,
		maxEntries:      maxTarEntries,
	}
}

// Encode validates b, serializes it as a gzipped tar and encrypts it.
func Encode(b *Bundle, passphrase string) ([]byte, error) {
	if passphrase == "" {
		return nil, ErrEmptyPassphrase
	}
	if b == nil {
		return nil, fmt.Errorf("%w: nil bundle", ErrInvalidBundle)
	}
	payload, err := encodePayload(b, defaultLimits())
	if err != nil {
		return nil, err
	}
	return Seal(payload, passphrase)
}

// Decode decrypts raw and parses the encrypted manifest and files.
func Decode(raw []byte, passphrase string) (*Bundle, error) {
	return decodeWithLimits(raw, passphrase, defaultLimits())
}

func encodePayload(b *Bundle, lim bundleLimits) ([]byte, error) {
	if err := b.Manifest.Validate(); err != nil {
		return nil, err
	}
	if len(b.Files) != len(b.Manifest.Files) {
		return nil, fmt.Errorf("%w: file map has %d entries, manifest has %d", ErrInvalidBundle, len(b.Files), len(b.Manifest.Files))
	}
	if len(b.Manifest.Files)+1 > lim.maxEntries {
		return nil, fmt.Errorf("%w: too many entries", ErrPayloadTooLarge)
	}

	manifestJSON, err := json.Marshal(b.Manifest)
	if err != nil {
		return nil, fmt.Errorf("%w: encode manifest: %v", ErrInvalidBundle, err)
	}

	entries := make([]FileEntry, len(b.Manifest.Files))
	copy(entries, b.Manifest.Files)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })

	var total int64 = int64(len(manifestJSON))
	if total > lim.maxUncompressed {
		return nil, fmt.Errorf("%w: payload exceeds size limit", ErrPayloadTooLarge)
	}
	for i := range entries {
		f := &entries[i]
		data, ok := b.Files[f.Path]
		if !ok {
			return nil, fmt.Errorf("%w: missing content for %q", ErrInvalidBundle, f.Path)
		}
		if int64(len(data)) != f.Size {
			return nil, fmt.Errorf("%w: size mismatch for %q", ErrInvalidBundle, f.Path)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.SHA256 {
			return nil, fmt.Errorf("%w: sha256 mismatch for %q", ErrInvalidBundle, f.Path)
		}
		if f.Size > lim.maxUncompressed || total > lim.maxUncompressed-f.Size {
			return nil, fmt.Errorf("%w: payload exceeds size limit", ErrPayloadTooLarge)
		}
		total += f.Size
	}

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	if err := writeTarFile(tw, manifestName, 0o600, b.Manifest.CreatedAt.Unix(), manifestJSON); err != nil {
		return nil, err
	}
	for i := range entries {
		f := &entries[i]
		if err := writeTarFile(tw, f.Path, int64(f.Mode), b.Manifest.CreatedAt.Unix(), b.Files[f.Path]); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, fmt.Errorf("%w: close tar: %v", ErrInvalidBundle, err)
	}
	if err := gz.Close(); err != nil {
		return nil, fmt.Errorf("%w: close gzip: %v", ErrInvalidBundle, err)
	}
	return buf.Bytes(), nil
}

func writeTarFile(tw *tar.Writer, name string, mode int64, modTime int64, data []byte) error {
	hdr := &tar.Header{
		Name:     name,
		Typeflag: tar.TypeReg,
		Mode:     mode,
		Size:     int64(len(data)),
		ModTime:  time.Unix(modTime, 0),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("%w: write tar header %q: %v", ErrInvalidBundle, name, err)
	}
	if _, err := tw.Write(data); err != nil {
		return fmt.Errorf("%w: write tar data %q: %v", ErrInvalidBundle, name, err)
	}
	return nil
}

func decodeWithLimits(raw []byte, passphrase string, lim bundleLimits) (*Bundle, error) {
	payload, err := openWithLimit(raw, passphrase, lim.maxPayload)
	if err != nil {
		return nil, err
	}
	return decodePayload(payload, lim)
}

func decodePayload(payload []byte, lim bundleLimits) (*Bundle, error) {
	if lim.maxPayload <= 0 || lim.maxUncompressed <= 0 || lim.maxEntries <= 0 {
		return nil, fmt.Errorf("%w: invalid limits", ErrInvalidBundle)
	}

	br := bytes.NewReader(payload)
	gz, err := gzip.NewReader(br)
	if err != nil {
		return nil, fmt.Errorf("%w: open gzip: %v", ErrInvalidBundle, err)
	}
	defer gz.Close()
	gz.Multistream(false)

	limited := &io.LimitedReader{R: gz, N: lim.maxUncompressed + 1}
	tr := tar.NewReader(limited)

	var (
		manifestJSON []byte
		files        = make(map[string][]byte)
		modes        = make(map[string]uint32)
		total        int64
		entryCount   int
	)

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if limited.N == 0 {
				return nil, fmt.Errorf("%w: uncompressed payload exceeds limit", ErrPayloadTooLarge)
			}
			return nil, fmt.Errorf("%w: read tar: %v", ErrInvalidBundle, err)
		}
		entryCount++
		if entryCount > lim.maxEntries {
			return nil, fmt.Errorf("%w: too many tar entries", ErrInvalidBundle)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
			return nil, fmt.Errorf("%w: unsupported tar entry type %q for %q", ErrInvalidBundle, hdr.Typeflag, hdr.Name)
		}
		if hdr.Size < 0 {
			return nil, fmt.Errorf("%w: negative tar entry size for %q", ErrInvalidBundle, hdr.Name)
		}
		if len(hdr.Name) > maxTarNameSize {
			return nil, fmt.Errorf("%w: tar entry name too long", ErrInvalidBundle)
		}
		if hdr.Size > lim.maxUncompressed || total > lim.maxUncompressed-hdr.Size {
			return nil, fmt.Errorf("%w: uncompressed payload exceeds limit", ErrPayloadTooLarge)
		}

		data := make([]byte, int(hdr.Size))
		if _, err := io.ReadFull(tr, data); err != nil {
			if limited.N == 0 {
				return nil, fmt.Errorf("%w: uncompressed payload exceeds limit", ErrPayloadTooLarge)
			}
			return nil, fmt.Errorf("%w: read tar entry %q: %v", ErrInvalidBundle, hdr.Name, err)
		}
		total += hdr.Size

		if hdr.Name == manifestName {
			if manifestJSON != nil {
				return nil, fmt.Errorf("%w: duplicate manifest", ErrInvalidBundle)
			}
			manifestJSON = data
			continue
		}
		if err := validateLogicalPath("tar entry", hdr.Name); err != nil {
			return nil, err
		}
		if _, exists := files[hdr.Name]; exists {
			return nil, fmt.Errorf("%w: duplicate tar entry %q", ErrInvalidBundle, hdr.Name)
		}
		if hdr.Mode < 0 || hdr.Mode > 0o7777 {
			return nil, fmt.Errorf("%w: invalid mode %#o for %q", ErrInvalidBundle, hdr.Mode, hdr.Name)
		}
		files[hdr.Name] = data
		modes[hdr.Name] = uint32(hdr.Mode)
	}

	// Drain the gzip stream so its checksum is verified and check for trailing
	// bytes after the gzip member.
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return nil, fmt.Errorf("%w: read gzip trailer: %v", ErrInvalidBundle, err)
	}
	if limited.N == 0 {
		return nil, fmt.Errorf("%w: uncompressed payload exceeds limit", ErrPayloadTooLarge)
	}
	if br.Len() != 0 {
		return nil, fmt.Errorf("%w: trailing data after gzip stream", ErrInvalidBundle)
	}

	if manifestJSON == nil {
		return nil, fmt.Errorf("%w: missing manifest.json", ErrInvalidBundle)
	}
	var m Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return nil, fmt.Errorf("%w: decode manifest: %v", ErrInvalidBundle, err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if len(files) != len(m.Files) {
		return nil, fmt.Errorf("%w: tar has %d files, manifest lists %d", ErrInvalidBundle, len(files), len(m.Files))
	}

	for i := range m.Files {
		f := &m.Files[i]
		data, ok := files[f.Path]
		if !ok {
			return nil, fmt.Errorf("%w: manifest file %q missing from archive", ErrInvalidBundle, f.Path)
		}
		if int64(len(data)) != f.Size {
			return nil, fmt.Errorf("%w: size mismatch for %q", ErrInvalidBundle, f.Path)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != f.SHA256 {
			return nil, fmt.Errorf("%w: sha256 mismatch for %q", ErrInvalidBundle, f.Path)
		}
		if modes[f.Path] != f.Mode {
			return nil, fmt.Errorf("%w: mode mismatch for %q", ErrInvalidBundle, f.Path)
		}
	}

	return &Bundle{Manifest: m, Files: files}, nil
}

// WriteFile atomically writes an encoded bundle to path with 0600 permissions.
func WriteFile(path string, b *Bundle, passphrase string) error {
	data, err := Encode(b, passphrase)
	if err != nil {
		return err
	}
	return WriteEncryptedFile(path, data)
}

// WriteEncryptedFile atomically writes already-encrypted bundle bytes to path
// with 0600 permissions. It is used when saving a bundle pulled from another
// apx server without re-encrypting it.
func WriteEncryptedFile(path string, data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("%w: empty encrypted bundle", ErrInvalidBundle)
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".apxbundle-*")
	if err != nil {
		return fmt.Errorf("create temporary bundle: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(filePerms); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set bundle permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary bundle: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temporary bundle: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary bundle: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace bundle: %w", err)
	}
	cleanup = false
	return nil
}

// ReadFile reads and decodes a bundle from path.
func ReadFile(path, passphrase string) (*Bundle, error) {
	return readFileWithLimit(path, passphrase, MaxPayloadBytes)
}

func readFileWithLimit(path, passphrase string, maxPayload int64) (*Bundle, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read bundle: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read bundle: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: bundle is not a regular file", ErrInvalidBundle)
	}
	limit := int64(headerSize) + maxPayload
	if info.Size() > limit {
		return nil, fmt.Errorf("%w: bundle file exceeds size limit", ErrPayloadTooLarge)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read bundle: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: bundle file exceeds size limit", ErrPayloadTooLarge)
	}
	return Decode(data, passphrase)
}
