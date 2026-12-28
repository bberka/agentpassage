package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testFileEntry(path, section string, mode uint32, data []byte) FileEntry {
	sum := sha256.Sum256(data)
	return FileEntry{
		Path:    path,
		Size:    int64(len(data)),
		Mode:    mode,
		SHA256:  hex.EncodeToString(sum[:]),
		Section: section,
	}
}

func testBundle() *Bundle {
	dataFile := []byte("gateway config contents")
	homeFile := []byte("preferences contents")
	m := Manifest{
		SchemaVersion: SchemaVersion,
		CreatedAt:     time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC),
		APXVersion:    "1.2.3",
		Source: SourceInfo{
			OS:          "linux",
			Arch:        "amd64",
			DataDirKind: "xdg",
		},
		Sections: []string{"config", "usage"},
		Files: []FileEntry{
			testFileEntry("config/config.toml", "config", 0o600, dataFile),
			testFileEntry("usage/settings.json", "usage", 0o644, homeFile),
		},
		Symlinks: []SymlinkEntry{
			{Link: "usage/current", Target: "usage/settings.json", DereferencedFrom: "usage/link"},
		},
		MachinePaths: []MachinePath{
			{Field: "data_dir", Account: "default", Value: "/home/someone/.local/share/agentpassage", Note: "rewrite on import"},
		},
		AuthItems: []AuthItem{
			{Account: "work", Backend: "api", Kind: "portable_api_key"},
			{Account: "personal", Backend: "claude", Kind: "file_login"},
		},
	}
	return &Bundle{
		Manifest: m,
		Files: map[string][]byte{
			"config/config.toml":  dataFile,
			"usage/settings.json": homeFile,
		},
	}
}

func fastSeal(t *testing.T, payload []byte, passphrase string) []byte {
	t.Helper()
	raw, err := sealWithIterations(payload, passphrase, minIterations)
	if err != nil {
		t.Fatalf("fastSeal: %v", err)
	}
	return raw
}

func buildRawTar(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Mode:     e.mode,
			Size:     int64(len(e.data)),
			Linkname: e.linkname,
			ModTime:  time.Unix(0, 0),
		}
		if e.typeflag != tar.TypeReg && e.typeflag != 0 {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", e.name, err)
		}
		if hdr.Size > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatalf("write tar data %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

type tarEntry struct {
	name     string
	typeflag byte
	mode     int64
	data     []byte
	linkname string
}

func manifestTarEntry(t *testing.T, m Manifest) tarEntry {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	return tarEntry{name: manifestName, typeflag: tar.TypeReg, mode: 0o600, data: data}
}

func rawTarWithManifest(t *testing.T, m Manifest, extras ...tarEntry) []byte {
	t.Helper()
	entries := []tarEntry{manifestTarEntry(t, m)}
	entries = append(entries, extras...)
	return fastSeal(t, buildRawTar(t, entries), "correct horse battery staple")
}

func TestRoundTripEncodeDecode(t *testing.T) {
	in := testBundle()
	raw, err := Encode(in, "a strong passphrase")
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if bytes.Contains(raw, []byte("gateway config contents")) {
		t.Fatal("plaintext leaked into encoded bundle")
	}
	out, err := Decode(raw, "a strong passphrase")
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if out.Manifest.SchemaVersion != SchemaVersion || out.Manifest.APXVersion != in.Manifest.APXVersion {
		t.Fatalf("manifest mismatch: %+v", out.Manifest)
	}
	if len(out.Files) != len(in.Files) {
		t.Fatalf("file count = %d, want %d", len(out.Files), len(in.Files))
	}
	for path, want := range in.Files {
		if got := out.Files[path]; !bytes.Equal(got, want) {
			t.Fatalf("file %q = %q, want %q", path, got, want)
		}
	}
	if len(out.Manifest.Symlinks) != 1 || out.Manifest.Symlinks[0].Link != "usage/current" {
		t.Fatalf("symlinks mismatch: %+v", out.Manifest.Symlinks)
	}
	if len(out.Manifest.AuthItems) != 2 || out.Manifest.AuthItems[0].Kind != "portable_api_key" {
		t.Fatalf("auth items mismatch: %+v", out.Manifest.AuthItems)
	}
}

func TestWriteReadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backup"+FileExtension)
	in := testBundle()

	if err := WriteFile(path, in, "file passphrase"); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("unexpected directory contents: %v", entries)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("Stat: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("mode = %#o, want 0600", perm)
		}
	}

	out, err := ReadFile(path, "file passphrase")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if len(out.Files) != len(in.Files) {
		t.Fatalf("file count = %d, want %d", len(out.Files), len(in.Files))
	}

	if _, err := ReadFile(path, "wrong passphrase"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("ReadFile wrong passphrase error = %v, want ErrWrongPassphrase", err)
	}
}

func TestReadFileRejectsOversizedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "oversized"+FileExtension)
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	const maxPayload = 1024
	if err := f.Truncate(int64(headerSize) + maxPayload + 1); err != nil {
		_ = f.Close()
		t.Fatalf("Truncate: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := readFileWithLimit(path, "passphrase", maxPayload); !errors.Is(err, ErrPayloadTooLarge) {
		t.Fatalf("readFileWithLimit error = %v, want ErrPayloadTooLarge", err)
	}
}

func TestWriteFileFailureLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad"+FileExtension)
	in := testBundle()
	in.Manifest.Files[0].SHA256 = strings.Repeat("0", 64)
	if err := WriteFile(path, in, "passphrase"); err == nil {
		t.Fatal("WriteFile with mismatched hash succeeded")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestWrongPassphrase(t *testing.T) {
	raw, err := sealWithIterations([]byte("secret payload"), "right passphrase", minIterations)
	if err != nil {
		t.Fatalf("sealWithIterations: %v", err)
	}
	if _, err := Open(raw, "wrong passphrase"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("Open wrong passphrase error = %v, want ErrWrongPassphrase", err)
	}
	if _, err := Decode(raw, "wrong passphrase"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("Decode wrong passphrase error = %v, want ErrWrongPassphrase", err)
	}
}

func TestEmptyPassphrase(t *testing.T) {
	if _, err := Seal([]byte("payload"), ""); !errors.Is(err, ErrEmptyPassphrase) {
		t.Fatalf("Seal empty passphrase error = %v, want ErrEmptyPassphrase", err)
	}
	if _, err := Encode(testBundle(), ""); !errors.Is(err, ErrEmptyPassphrase) {
		t.Fatalf("Encode empty passphrase error = %v, want ErrEmptyPassphrase", err)
	}
	raw := fastSeal(t, []byte("payload"), "passphrase")
	if _, err := Open(raw, ""); !errors.Is(err, ErrEmptyPassphrase) {
		t.Fatalf("Open empty passphrase error = %v, want ErrEmptyPassphrase", err)
	}
	if _, err := Decode(raw, ""); !errors.Is(err, ErrEmptyPassphrase) {
		t.Fatalf("Decode empty passphrase error = %v, want ErrEmptyPassphrase", err)
	}
}

func TestTamperedInputs(t *testing.T) {
	payload := []byte("binary payload that will be encrypted")
	raw := fastSeal(t, payload, "passphrase")
	if got, err := Open(raw, "passphrase"); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("Open valid = %q, %v", got, err)
	}

	cases := []struct {
		name    string
		mutate  func([]byte) []byte
		wantErr error
	}{
		{
			name: "bad magic",
			mutate: func(b []byte) []byte {
				b[0] ^= 0xff
				return b
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "unsupported version",
			mutate: func(b []byte) []byte {
				binary.BigEndian.PutUint16(b[8:10], formatVersion+1)
				return b
			},
			wantErr: ErrUnsupportedVersion,
		},
		{
			name: "unsupported cipher",
			mutate: func(b []byte) []byte {
				b[10] ^= 0xff
				return b
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "unsupported kdf",
			mutate: func(b []byte) []byte {
				b[12] ^= 0xff
				return b
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "iterations too low",
			mutate: func(b []byte) []byte {
				binary.BigEndian.PutUint32(b[14:18], 1000)
				return b
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "iterations too high",
			mutate: func(b []byte) []byte {
				binary.BigEndian.PutUint32(b[14:18], maxIterations+1)
				return b
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "payload length tampered",
			mutate: func(b []byte) []byte {
				b[headerSize-1] ^= 0x01
				return b
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "tampered salt",
			mutate: func(b []byte) []byte {
				b[18] ^= 0x01
				return b
			},
		},
		{
			name: "tampered nonce",
			mutate: func(b []byte) []byte {
				b[18+saltSize] ^= 0x01
				return b
			},
		},
		{
			name: "tampered ciphertext",
			mutate: func(b []byte) []byte {
				b[len(b)-1] ^= 0x01
				return b
			},
		},
		{
			name: "tampered header byte",
			mutate: func(b []byte) []byte {
				b[17] ^= 0x01
				return b
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := append([]byte(nil), raw...)
			mutated := tc.mutate(buf)
			_, err := Open(mutated, "passphrase")
			if err == nil {
				t.Fatal("Open succeeded on mutated input")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("Open error = %v, want %v", err, tc.wantErr)
			}
		})
	}

	t.Run("truncated header", func(t *testing.T) {
		if _, err := Open(raw[:headerSize-1], "passphrase"); !errors.Is(err, ErrInvalidBundle) {
			t.Fatalf("error = %v, want ErrInvalidBundle", err)
		}
	})
	t.Run("truncated ciphertext", func(t *testing.T) {
		if _, err := Open(raw[:len(raw)-1], "passphrase"); !errors.Is(err, ErrInvalidBundle) {
			t.Fatalf("error = %v, want ErrInvalidBundle", err)
		}
	})
	t.Run("trailing garbage", func(t *testing.T) {
		withGarbage := append(append([]byte(nil), raw...), 0x42)
		if _, err := Open(withGarbage, "passphrase"); !errors.Is(err, ErrInvalidBundle) {
			t.Fatalf("error = %v, want ErrInvalidBundle", err)
		}
	})
}

func TestSealIterationBounds(t *testing.T) {
	if _, err := sealWithIterations([]byte("x"), "passphrase", minIterations-1); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("low iteration error = %v, want ErrInvalidBundle", err)
	}
	if _, err := sealWithIterations([]byte("x"), "passphrase", maxIterations+1); !errors.Is(err, ErrInvalidBundle) {
		t.Fatalf("high iteration error = %v, want ErrInvalidBundle", err)
	}
}

func TestManifestValidation(t *testing.T) {
	valid := testBundle().Manifest
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}

	clone := func() Manifest {
		m := valid
		m.Sections = append([]string(nil), valid.Sections...)
		m.Files = append([]FileEntry(nil), valid.Files...)
		m.Symlinks = append([]SymlinkEntry(nil), valid.Symlinks...)
		m.MachinePaths = append([]MachinePath(nil), valid.MachinePaths...)
		m.AuthItems = append([]AuthItem(nil), valid.AuthItems...)
		return m
	}

	cases := []struct {
		name    string
		mutate  func(*Manifest)
		wantErr error
	}{
		{
			name: "traversal path",
			mutate: func(m *Manifest) {
				m.Files[0].Path = "../x"
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "nested traversal path",
			mutate: func(m *Manifest) {
				m.Files[0].Path = "config/../x"
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "absolute path",
			mutate: func(m *Manifest) {
				m.Files[0].Path = "/x"
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "windows drive path",
			mutate: func(m *Manifest) {
				m.Files[0].Path = `C:\x`
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "windows drive slash path",
			mutate: func(m *Manifest) {
				m.Files[0].Path = "C:/x"
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "backslash path",
			mutate: func(m *Manifest) {
				m.Files[0].Path = `data\config.toml`
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "nul byte path",
			mutate: func(m *Manifest) {
				m.Files[0].Path = "config/bad\x00name"
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "path outside section",
			mutate: func(m *Manifest) {
				m.Files[0].Path = "usage/config.toml"
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "duplicate file path",
			mutate: func(m *Manifest) {
				m.Files = append(m.Files, m.Files[0])
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "unsupported schema version",
			mutate: func(m *Manifest) {
				m.SchemaVersion = SchemaVersion + 1
			},
			wantErr: ErrUnsupportedVersion,
		},
		{
			name: "invalid section",
			mutate: func(m *Manifest) {
				m.Sections = append(m.Sections, "legacy")
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "negative size",
			mutate: func(m *Manifest) {
				m.Files[0].Size = -1
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "invalid sha256",
			mutate: func(m *Manifest) {
				m.Files[0].SHA256 = "nothex"
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "symlink traversal target",
			mutate: func(m *Manifest) {
				m.Symlinks[0].Target = "../outside"
			},
			wantErr: ErrInvalidBundle,
		},
		{
			name: "absolute symlink target",
			mutate: func(m *Manifest) {
				m.Symlinks[0].Target = "/etc/passwd"
			},
			wantErr: ErrInvalidBundle,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := clone()
			tc.mutate(&m)
			err := m.Validate()
			if err == nil {
				t.Fatal("Validate succeeded, want error")
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("Validate error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestDecodeRejectsMismatchedManifest(t *testing.T) {
	base := testBundle()
	data := base.Files["config/config.toml"]

	t.Run("size mismatch", func(t *testing.T) {
		m := base.Manifest
		m.Files = append([]FileEntry(nil), base.Manifest.Files...)
		m.Files[0].Size++
		raw := rawTarWithManifest(t, m,
			tarEntry{name: "config/config.toml", typeflag: tar.TypeReg, mode: 0o600, data: data},
			tarEntry{name: "usage/settings.json", typeflag: tar.TypeReg, mode: 0o644, data: base.Files["usage/settings.json"]},
		)
		if _, err := Decode(raw, "correct horse battery staple"); err == nil {
			t.Fatal("Decode accepted manifest size mismatch")
		}
	})

	t.Run("sha256 mismatch", func(t *testing.T) {
		m := base.Manifest
		m.Files = append([]FileEntry(nil), base.Manifest.Files...)
		m.Files[0].SHA256 = strings.Repeat("0", 64)
		raw := rawTarWithManifest(t, m,
			tarEntry{name: "config/config.toml", typeflag: tar.TypeReg, mode: 0o600, data: data},
			tarEntry{name: "usage/settings.json", typeflag: tar.TypeReg, mode: 0o644, data: base.Files["usage/settings.json"]},
		)
		if _, err := Decode(raw, "correct horse battery staple"); err == nil {
			t.Fatal("Decode accepted manifest sha256 mismatch")
		}
	})

	t.Run("missing file", func(t *testing.T) {
		raw := rawTarWithManifest(t, base.Manifest,
			tarEntry{name: "config/config.toml", typeflag: tar.TypeReg, mode: 0o600, data: data},
		)
		if _, err := Decode(raw, "correct horse battery staple"); err == nil {
			t.Fatal("Decode accepted missing file")
		}
	})

	t.Run("extra file", func(t *testing.T) {
		raw := rawTarWithManifest(t, base.Manifest,
			tarEntry{name: "config/config.toml", typeflag: tar.TypeReg, mode: 0o600, data: data},
			tarEntry{name: "usage/settings.json", typeflag: tar.TypeReg, mode: 0o644, data: base.Files["usage/settings.json"]},
			tarEntry{name: "config/extra", typeflag: tar.TypeReg, mode: 0o600, data: []byte("extra")},
		)
		if _, err := Decode(raw, "correct horse battery staple"); err == nil {
			t.Fatal("Decode accepted extra file")
		}
	})
}

func TestDecodeRejectsUnsafeTarEntries(t *testing.T) {
	base := testBundle()
	data := base.Files["config/config.toml"]
	home := base.Files["usage/settings.json"]

	validEntries := []tarEntry{
		{name: "config/config.toml", typeflag: tar.TypeReg, mode: 0o600, data: data},
		{name: "usage/settings.json", typeflag: tar.TypeReg, mode: 0o644, data: home},
	}

	cases := []struct {
		name  string
		extra tarEntry
	}{
		{
			name:  "symlink entry",
			extra: tarEntry{name: "config/link", typeflag: tar.TypeSymlink, mode: 0o777, linkname: "config/config.toml"},
		},
		{
			name:  "hardlink entry",
			extra: tarEntry{name: "config/hardlink", typeflag: tar.TypeLink, mode: 0o600, linkname: "config/config.toml"},
		},
		{
			name:  "char device entry",
			extra: tarEntry{name: "config/devchar", typeflag: tar.TypeChar, mode: 0o600},
		},
		{
			name:  "block device entry",
			extra: tarEntry{name: "config/devblock", typeflag: tar.TypeBlock, mode: 0o600},
		},
		{
			name:  "unsafe traversal path",
			extra: tarEntry{name: "../evil", typeflag: tar.TypeReg, mode: 0o600, data: []byte("evil")},
		},
		{
			name:  "absolute tar path",
			extra: tarEntry{name: "/etc/evil", typeflag: tar.TypeReg, mode: 0o600, data: []byte("evil")},
		},
		{
			name:  "windows drive tar path",
			extra: tarEntry{name: `C:\evil`, typeflag: tar.TypeReg, mode: 0o600, data: []byte("evil")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entries := append([]tarEntry{manifestTarEntry(t, base.Manifest)}, validEntries...)
			entries = append(entries, tc.extra)
			raw := fastSeal(t, buildRawTar(t, entries), "correct horse battery staple")
			if _, err := Decode(raw, "correct horse battery staple"); err == nil {
				t.Fatal("Decode accepted unsafe tar entry")
			}
		})
	}
}

func TestSizeAndCountLimits(t *testing.T) {
	b := testBundle()
	payload, err := encodePayload(b, defaultLimits())
	if err != nil {
		t.Fatalf("encodePayload: %v", err)
	}
	raw := fastSeal(t, payload, "passphrase")
	if _, err := decodeWithLimits(raw, "passphrase", defaultLimits()); err != nil {
		t.Fatalf("decodeWithLimits default: %v", err)
	}

	t.Run("payload cap", func(t *testing.T) {
		lim := defaultLimits()
		lim.maxPayload = int64(len(raw)-headerSize) - 1
		if _, err := decodeWithLimits(raw, "passphrase", lim); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("error = %v, want ErrPayloadTooLarge", err)
		}
	})

	t.Run("uncompressed cap", func(t *testing.T) {
		lim := defaultLimits()
		lim.maxUncompressed = 16
		if _, err := decodeWithLimits(raw, "passphrase", lim); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("error = %v, want ErrPayloadTooLarge", err)
		}
	})

	t.Run("entry cap", func(t *testing.T) {
		lim := defaultLimits()
		lim.maxEntries = 1
		if _, err := decodeWithLimits(raw, "passphrase", lim); err == nil {
			t.Fatal("decodeWithLimits accepted too many entries")
		}
	})

	t.Run("encode entry cap", func(t *testing.T) {
		lim := defaultLimits()
		lim.maxEntries = 1
		if _, err := encodePayload(b, lim); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("error = %v, want ErrPayloadTooLarge", err)
		}
	})

	t.Run("open declared payload cap", func(t *testing.T) {
		buf := append([]byte(nil), raw...)
		binary.BigEndian.PutUint64(buf[headerSize-8:headerSize], uint64(MaxPayloadBytes)+1)
		if _, err := Open(buf, "passphrase"); !errors.Is(err, ErrPayloadTooLarge) {
			t.Fatalf("error = %v, want ErrPayloadTooLarge", err)
		}
	})
}

func TestPassphraseHelpers(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		t.Setenv("APX_TEST_BUNDLE_PASS", "env secret\r\n")
		got, err := ReadPassphraseFromEnv("APX_TEST_BUNDLE_PASS")
		if err != nil || got != "env secret" {
			t.Fatalf("ReadPassphraseFromEnv = %q, %v", got, err)
		}
	})

	t.Run("env empty", func(t *testing.T) {
		t.Setenv("APX_TEST_BUNDLE_PASS_EMPTY", "")
		if _, err := ReadPassphraseFromEnv("APX_TEST_BUNDLE_PASS_EMPTY"); !errors.Is(err, ErrEmptyPassphrase) {
			t.Fatalf("error = %v, want ErrEmptyPassphrase", err)
		}
	})

	t.Run("env missing", func(t *testing.T) {
		const name = "APX_TEST_BUNDLE_PASS_MISSING"
		old, had := os.LookupEnv(name)
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("Unsetenv: %v", err)
		}
		t.Cleanup(func() {
			if had {
				_ = os.Setenv(name, old)
			}
		})
		if _, err := ReadPassphraseFromEnv(name); !errors.Is(err, ErrEmptyPassphrase) {
			t.Fatalf("error = %v, want ErrEmptyPassphrase", err)
		}
	})

	t.Run("file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "pass.txt")
		if err := os.WriteFile(path, []byte("file secret\r\n"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		got, err := ReadPassphraseFromFile(path)
		if err != nil || got != "file secret" {
			t.Fatalf("ReadPassphraseFromFile = %q, %v", got, err)
		}
	})

	t.Run("file empty", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "empty.txt")
		if err := os.WriteFile(path, []byte("\r\n"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		if _, err := ReadPassphraseFromFile(path); !errors.Is(err, ErrEmptyPassphrase) {
			t.Fatalf("error = %v, want ErrEmptyPassphrase", err)
		}
	})

	t.Run("file missing", func(t *testing.T) {
		if _, err := ReadPassphraseFromFile(filepath.Join(t.TempDir(), "nope")); err == nil {
			t.Fatal("ReadPassphraseFromFile succeeded on missing file")
		}
	})
}
