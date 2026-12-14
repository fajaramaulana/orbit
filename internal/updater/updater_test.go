package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseReleaseTag(t *testing.T) {
	cases := []struct {
		raw     string
		wantTag string
		wantVer string
		wantErr bool
	}{
		{"https://github.com/fajaramaulana/orbit/releases/tag/v0.9.0", "v0.9.0", "0.9.0", false},
		{"https://github.com/fajaramaulana/orbit/releases/tag/v1.2.3?utm=1#top", "v1.2.3", "1.2.3", false},
		{"v0.8.5", "v0.8.5", "0.8.5", false},
		{"0.8.5", "v0.8.5", "0.8.5", false},
		{"v1.0.0-rc.1", "v1.0.0-rc.1", "1.0.0-rc.1", false},
		{"", "", "", true},
		{"https://github.com/fajaramaulana/orbit/releases/latest", "", "", true},
		{"v1.2", "", "", true},
		{"not-a-version", "", "", true},
	}
	for _, tc := range cases {
		tag, ver, err := ParseReleaseTag(tc.raw)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseReleaseTag(%q) err=%v, wantErr=%v", tc.raw, err, tc.wantErr)
			continue
		}
		if tag != tc.wantTag || ver != tc.wantVer {
			t.Errorf("ParseReleaseTag(%q) = (%q, %q), want (%q, %q)", tc.raw, tag, ver, tc.wantTag, tc.wantVer)
		}
	}
}

func TestVersionComparisonAndIsNewer(t *testing.T) {
	if got := CompareVersions("v0.8.4", "0.8.4"); got != 0 {
		t.Errorf("expected 0, got %d", got)
	}
	if got := CompareVersions("0.8.4", "0.8.5"); got != -1 {
		t.Errorf("expected -1, got %d", got)
	}
	if got := CompareVersions("1.0.0", "0.9.9"); got != 1 {
		t.Errorf("expected 1, got %d", got)
	}
	if got := CompareVersions("1.0.0-rc.1", "1.0.0"); got != -1 {
		t.Errorf("expected prerelease < release, got %d", got)
	}
	if got := CompareVersions("1.0.0-rc.2", "1.0.0-rc.10"); got != -1 {
		t.Errorf("expected numeric prerelease rc.2 < rc.10, got %d", got)
	}

	newerCases := []struct {
		cur, lat string
		want     bool
	}{
		{"0.8.4", "0.8.5", true},
		{"v0.8.4", "v0.9.0", true},
		{"0.8.4", "0.8.4", false},
		{"0.8.5", "0.8.4", false},
		{"1.0.0-beta.1", "1.0.0", true},
		{"dev", "0.9.0", false},
		{"0.8.4", "dev", false},
	}
	for _, tc := range newerCases {
		if got := IsNewer(tc.cur, tc.lat); got != tc.want {
			t.Errorf("IsNewer(%q, %q) = %v, want %v", tc.cur, tc.lat, got, tc.want)
		}
	}
}

func TestArchiveName(t *testing.T) {
	if got, err := ArchiveName("v0.8.5", "linux", "amd64"); err != nil || got != "orbit_0.8.5_linux_amd64.tar.gz" {
		t.Fatalf("unexpected ArchiveName: %q, err=%v", got, err)
	}
	if got, err := ArchiveName("0.8.5", "darwin", "arm64"); err != nil || got != "orbit_0.8.5_darwin_arm64.tar.gz" {
		t.Fatalf("unexpected ArchiveName: %q, err=%v", got, err)
	}
	if got, err := ArchiveName("0.8.5", "windows", "amd64"); err != nil || got != "orbit_0.8.5_windows_amd64.zip" {
		t.Fatalf("unexpected ArchiveName: %q, err=%v", got, err)
	}
	if got, err := ArchiveName("0.8.5", "windows", "arm64"); err != nil || got != "orbit_0.8.5_windows_arm64.zip" {
		t.Fatalf("unexpected ArchiveName: %q, err=%v", got, err)
	}
	if _, err := ArchiveName("0.8.5", "plan9", "amd64"); err == nil {
		t.Fatal("expected error for unsupported OS")
	}
	if _, err := ArchiveName("0.8.5", "linux", "386"); err == nil {
		t.Fatal("expected error for unsupported arch")
	}
}

func buildTestTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o755,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestVerifySHA256AndExtract(t *testing.T) {
	dir := t.TempDir()
	archiveName := "orbit_0.9.0_linux_amd64.tar.gz"
	tarBytes := buildTestTarGz(t, map[string][]byte{
		"./orbit": []byte("new-orbit-binary"),
	})
	archivePath := filepath.Join(dir, archiveName)
	if err := os.WriteFile(archivePath, tarBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(tarBytes)
	hexSum := hex.EncodeToString(sum[:])
	checksums := hexSum + "  " + archiveName + "\n"

	if err := VerifySHA256(archivePath, checksums, archiveName); err != nil {
		t.Fatalf("VerifySHA256 failed: %v", err)
	}
	if err := VerifySHA256(archivePath, hexSum+"  ./"+archiveName+"\n", archiveName); err != nil {
		t.Fatalf("VerifySHA256 failed with ./ prefix: %v", err)
	}
	if err := VerifySHA256(archivePath, hexSum+" *./"+archiveName+"\n", archiveName); err != nil {
		t.Fatalf("VerifySHA256 failed with *./ prefix: %v", err)
	}
	if err := VerifySHA256(archivePath, strings.Repeat("0", 64)+"  "+archiveName+"\n", archiveName); err == nil {
		t.Fatal("expected checksum mismatch error")
	}
	if err := VerifySHA256(archivePath, hexSum+"  other.tar.gz\n", archiveName); err == nil {
		t.Fatal("expected missing checksum entry error")
	}

	extracted := filepath.Join(dir, "orbit")
	if err := ExtractBinaryFromTarGz(archivePath, "orbit", extracted); err != nil {
		t.Fatalf("ExtractBinaryFromTarGz failed: %v", err)
	}
	got, err := os.ReadFile(extracted)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-orbit-binary" {
		t.Fatalf("extracted content = %q, want %q", string(got), "new-orbit-binary")
	}
}

func TestAtomicReplaceBinaryWithSymlink(t *testing.T) {
	dir := t.TempDir()
	realTarget := filepath.Join(dir, "orbit-real")
	if err := os.WriteFile(realTarget, []byte("old-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(dir, "orbit")
	if err := os.Symlink(realTarget, linkPath); err != nil {
		t.Fatal(err)
	}
	newBin := filepath.Join(dir, "orbit-new")
	if err := os.WriteFile(newBin, []byte("new-bin"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := AtomicReplaceBinary(newBin, linkPath); err != nil {
		t.Fatalf("AtomicReplaceBinary failed: %v", err)
	}
	got, err := os.ReadFile(realTarget)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "new-bin" {
		t.Fatalf("real target = %q, want %q", string(got), "new-bin")
	}
	info, err := os.Stat(realTarget)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable bit set, mode=%v", info.Mode())
	}
}

func TestSelfUpdateEndToEndAndRollbackOnBadChecksum(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "orbit")
	if err := os.WriteFile(exePath, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	archiveName := "orbit_0.9.0_linux_amd64.tar.gz"
	tarBytes := buildTestTarGz(t, map[string][]byte{
		"orbit": []byte("v0.9.0-binary"),
	})
	sum := sha256.Sum256(tarBytes)
	checksums := hex.EncodeToString(sum[:]) + "  " + archiveName + "\n"

	deps := &Deps{
		GOOS:     "linux",
		GOARCH:   "amd64",
		ExecPath: func() (string, error) { return exePath, nil },
		ResolveLatestURL: func(_ context.Context, _ string) (string, error) {
			return "https://github.com/fajaramaulana/orbit/releases/tag/v0.9.0", nil
		},
		DownloadFile: func(_ context.Context, url, dstPath string) error {
			if strings.HasSuffix(url, "checksums.txt") {
				return os.WriteFile(dstPath, []byte(checksums), 0o644)
			}
			if strings.HasSuffix(url, archiveName) {
				return os.WriteFile(dstPath, tarBytes, 0o644)
			}
			return os.ErrNotExist
		},
	}

	// Already latest should be a no-op.
	resAlready, err := SelfUpdate(context.Background(), "0.9.0", "", false, deps)
	if err != nil {
		t.Fatalf("SelfUpdate already latest failed: %v", err)
	}
	if !resAlready.AlreadyLatest {
		t.Fatalf("expected AlreadyLatest=true, got %+v", resAlready)
	}

	// Bad checksum must fail without modifying exePath.
	badDeps := *deps
	badDeps.DownloadFile = func(_ context.Context, url, dstPath string) error {
		if strings.HasSuffix(url, "checksums.txt") {
			return os.WriteFile(dstPath, []byte(strings.Repeat("f", 64)+"  "+archiveName+"\n"), 0o644)
		}
		return os.WriteFile(dstPath, tarBytes, 0o644)
	}
	if _, err := SelfUpdate(context.Background(), "0.8.4", "", false, &badDeps); err == nil {
		t.Fatal("expected error on bad checksum")
	}
	if data, _ := os.ReadFile(exePath); string(data) != "old-binary" {
		t.Fatalf("old binary was modified on failed update: %q", string(data))
	}

	// Valid update must replace exePath atomically.
	res, err := SelfUpdate(context.Background(), "0.8.4", "", false, deps)
	if err != nil {
		t.Fatalf("SelfUpdate failed: %v", err)
	}
	if res.AlreadyLatest || res.NewTag != "v0.9.0" || res.BinaryPath != exePath {
		t.Fatalf("unexpected SelfUpdate result: %+v", res)
	}
	if data, _ := os.ReadFile(exePath); string(data) != "v0.9.0-binary" {
		t.Fatalf("binary content = %q, want %q", string(data), "v0.9.0-binary")
	}
}

func buildTestZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSelfUpdateWindowsZip(t *testing.T) {
	dir := t.TempDir()
	exePath := filepath.Join(dir, "orbit.exe")
	if err := os.WriteFile(exePath, []byte("old-win-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	archiveName := "orbit_0.9.13_windows_amd64.zip"
	zipBytes := buildTestZip(t, map[string][]byte{
		"README.md": []byte("readme"),
		"orbit.exe": []byte("v0.9.13-win-binary"),
	})
	sum := sha256.Sum256(zipBytes)
	checksums := hex.EncodeToString(sum[:]) + "  " + archiveName + "\n"

	deps := &Deps{
		GOOS:     "windows",
		GOARCH:   "amd64",
		ExecPath: func() (string, error) { return exePath, nil },
		ResolveLatestURL: func(_ context.Context, _ string) (string, error) {
			return "https://github.com/fajaramaulana/orbit/releases/tag/v0.9.13", nil
		},
		DownloadFile: func(_ context.Context, url, dstPath string) error {
			if strings.HasSuffix(url, "checksums.txt") {
				return os.WriteFile(dstPath, []byte(checksums), 0o644)
			}
			if strings.HasSuffix(url, archiveName) {
				return os.WriteFile(dstPath, zipBytes, 0o644)
			}
			return os.ErrNotExist
		},
	}

	res, err := SelfUpdate(context.Background(), "0.9.11", "", false, deps)
	if err != nil {
		t.Fatalf("SelfUpdate windows failed: %v", err)
	}
	if res.NewTag != "v0.9.13" || res.BinaryPath != exePath {
		t.Fatalf("unexpected SelfUpdate result: %+v", res)
	}
	if data, _ := os.ReadFile(exePath); string(data) != "v0.9.13-win-binary" {
		t.Fatalf("binary content = %q, want %q", string(data), "v0.9.13-win-binary")
	}
}

func TestReplaceWithBackup(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "orbit.exe")
	tmp := filepath.Join(dir, ".orbit-update-tmp")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tmp, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceWithBackup(tmp, target); err != nil {
		t.Fatalf("replaceWithBackup failed: %v", err)
	}
	if data, _ := os.ReadFile(target); string(data) != "new" {
		t.Fatalf("target content = %q, want %q", string(data), "new")
	}
}
