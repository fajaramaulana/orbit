// Package updater implements non-blocking GitHub Release version checking,
// SHA-256 verification, tar.gz extraction, and atomic binary replacement.
package updater

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

const (
	// DefaultRepo is the upstream GitHub repository for orbit releases.
	DefaultRepo = "fajaramaulana/orbit"
	// BinaryName is the executable name inside release archives.
	BinaryName = "orbit"

	maxBinaryBytes = 256 << 20 // 256 MiB safety cap on extracted binary
)

// CheckResult holds the outcome of checking for a newer orbit release.
type CheckResult struct {
	CurrentVersion  string `json:"current_version"`
	LatestVersion   string `json:"latest_version"`
	LatestTag       string `json:"latest_tag"`
	UpdateAvailable bool   `json:"update_available"`
}

// UpdateResult holds the outcome of a self-update operation.
type UpdateResult struct {
	PreviousVersion string `json:"previous_version"`
	NewVersion      string `json:"new_version"`
	NewTag          string `json:"new_tag"`
	BinaryPath      string `json:"binary_path"`
	AlreadyLatest   bool   `json:"already_latest"`
}

// Deps injects external side-effects (network via curl, OS/Arch, executable path)
// so all updater logic can be unit-tested deterministically without network access.
type Deps struct {
	Repo             string
	GOOS             string
	GOARCH           string
	ExecPath         func() (string, error)
	ResolveLatestURL func(ctx context.Context, latestURL string) (string, error)
	DownloadFile     func(ctx context.Context, url, dstPath string) error
}

func withDefaults(deps *Deps) Deps {
	var d Deps
	if deps != nil {
		d = *deps
	}
	if d.Repo == "" {
		d.Repo = DefaultRepo
	}
	if d.GOOS == "" {
		d.GOOS = runtime.GOOS
	}
	if d.GOARCH == "" {
		d.GOARCH = runtime.GOARCH
	}
	if d.ExecPath == nil {
		d.ExecPath = os.Executable
	}
	if d.ResolveLatestURL == nil {
		d.ResolveLatestURL = defaultResolveLatestURL
	}
	if d.DownloadFile == nil {
		d.DownloadFile = defaultDownloadFile
	}
	return d
}

func defaultResolveLatestURL(ctx context.Context, latestURL string) (string, error) {
	cmd := exec.CommandContext(ctx, "curl", "-fsSLI", "-o", os.DevNull, "-w", "%{url_effective}",
		"--connect-timeout", "5", "--max-time", "10", latestURL)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("resolve latest release URL: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func defaultDownloadFile(ctx context.Context, url, dstPath string) error {
	cmd := exec.CommandContext(ctx, "curl", "-fsSL",
		"--connect-timeout", "10", "--max-time", "120", url, "-o", dstPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("download %s: %w (%s)", url, err, msg)
		}
		return fmt.Errorf("download %s: %w", url, err)
	}
	return nil
}

// ParseReleaseTag extracts a canonical release tag ("vX.Y.Z") and bare version
// ("X.Y.Z") from either a GitHub release URL or a raw tag/version string.
func ParseReleaseTag(raw string) (tag, ver string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", errors.New("empty release tag")
	}
	if idx := strings.LastIndex(s, "/tag/"); idx >= 0 {
		s = s[idx+len("/tag/"):]
	}
	if idx := strings.IndexAny(s, "?#/"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", "", fmt.Errorf("could not extract tag from %q", raw)
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if _, ok := parseSemver(s); !ok {
		return "", "", fmt.Errorf("invalid release version %q", raw)
	}
	return "v" + s, s, nil
}

type semver struct {
	major, minor, patch int
	pre                 string
}

func parseSemver(raw string) (semver, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	if s == "" {
		return semver{}, false
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
		if pre == "" {
			return semver{}, false
		}
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return semver{}, false
	}
	return semver{major: maj, minor: min, patch: pat, pre: pre}, true
}

func compareParsed(a, b semver) int {
	if a.major != b.major {
		if a.major < b.major {
			return -1
		}
		return 1
	}
	if a.minor != b.minor {
		if a.minor < b.minor {
			return -1
		}
		return 1
	}
	if a.patch != b.patch {
		if a.patch < b.patch {
			return -1
		}
		return 1
	}
	// Release without prerelease is newer than one with prerelease.
	if a.pre == "" && b.pre == "" {
		return 0
	}
	if a.pre == "" {
		return 1
	}
	if b.pre == "" {
		return -1
	}
	ap := strings.Split(a.pre, ".")
	bp := strings.Split(b.pre, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		if ap[i] == bp[i] {
			continue
		}
		an, errA := strconv.Atoi(ap[i])
		bn, errB := strconv.Atoi(bp[i])
		switch {
		case errA == nil && errB == nil:
			if an < bn {
				return -1
			}
			return 1
		case errA == nil:
			return -1 // numeric < non-numeric per semver
		case errB == nil:
			return 1
		default:
			if ap[i] < bp[i] {
				return -1
			}
			return 1
		}
	}
	if len(ap) < len(bp) {
		return -1
	}
	if len(ap) > len(bp) {
		return 1
	}
	return 0
}

// CompareVersions compares two semver strings (-1 if a < b, 0 if a == b, 1 if a > b).
func CompareVersions(a, b string) int {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if okA && okB {
		return compareParsed(pa, pb)
	}
	sa := strings.TrimPrefix(strings.TrimSpace(a), "v")
	sb := strings.TrimPrefix(strings.TrimSpace(b), "v")
	if sa < sb {
		return -1
	}
	if sa > sb {
		return 1
	}
	return 0
}

// IsNewer reports whether latest is strictly newer than current.
// Unparseable versions (such as "dev") return false.
func IsNewer(current, latest string) bool {
	pc, okC := parseSemver(current)
	pl, okL := parseSemver(latest)
	if !okC || !okL {
		return false
	}
	return compareParsed(pc, pl) < 0
}

// ArchiveName returns the release archive filename matching GoReleaser conventions.
func ArchiveName(ver, goos, goarch string) (string, error) {
	v := strings.TrimPrefix(strings.TrimSpace(ver), "v")
	if v == "" {
		return "", errors.New("empty version for archive name")
	}
	ext := ".tar.gz"
	switch goos {
	case "linux", "darwin":
	case "windows":
		ext = ".zip"
	default:
		return "", fmt.Errorf("unsupported OS %q (supported: linux, darwin, windows)", goos)
	}
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", fmt.Errorf("unsupported architecture %q (supported: amd64, arm64)", goarch)
	}
	return fmt.Sprintf("%s_%s_%s_%s%s", BinaryName, v, goos, goarch, ext), nil
}

func binaryNameForOS(goos string) string {
	if goos == "windows" {
		return BinaryName + ".exe"
	}
	return BinaryName
}

// ParseChecksums parses a sha256sum / checksums.txt file into filename -> lowercase hex digest.
func ParseChecksums(content string) map[string]string {
	out := make(map[string]string)
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := filepath.Base(strings.TrimPrefix(fields[1], "*"))
		out[name] = sum
	}
	return out
}

// VerifySHA256 verifies filePath against archiveName's entry in checksumsContent.
func VerifySHA256(filePath, checksumsContent, archiveName string) error {
	sums := ParseChecksums(checksumsContent)
	expected, ok := sums[archiveName]
	if !ok {
		expected, ok = sums[filepath.Base(archiveName)]
	}
	if !ok {
		return fmt.Errorf("checksum entry for %s not found in checksums.txt", archiveName)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("open archive for checksum: %w", err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash archive: %w", err)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != expected {
		return fmt.Errorf("checksum mismatch for %s (expected %s, got %s)", archiveName, expected, actual)
	}
	return nil
}

func writeExtractedBinary(r io.Reader, binName, dstPath string) error {
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return fmt.Errorf("create extracted binary: %w", err)
	}
	n, copyErr := io.Copy(out, io.LimitReader(r, maxBinaryBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("extract binary %s: %w", binName, copyErr)
	}
	if n > maxBinaryBytes {
		return fmt.Errorf("extracted binary %s exceeds %d bytes", binName, maxBinaryBytes)
	}
	if closeErr != nil {
		return fmt.Errorf("close extracted binary: %w", closeErr)
	}
	return nil
}

// ExtractBinaryFromTarGz extracts the named regular file from tarGzPath into dstPath.
func ExtractBinaryFromTarGz(tarGzPath, binName, dstPath string) error {
	f, err := os.Open(tarGzPath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("read gzip stream: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar entry: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg || path.Base(filepath.ToSlash(hdr.Name)) != binName {
			continue
		}
		return writeExtractedBinary(tr, binName, dstPath)
	}
	return fmt.Errorf("binary %q not found in archive", binName)
}

// ExtractBinaryFromZip extracts the named regular file from zipPath into dstPath.
func ExtractBinaryFromZip(zipPath, binName, dstPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open zip archive: %w", err)
	}
	defer func() { _ = zr.Close() }()

	for _, f := range zr.File {
		if !f.Mode().IsRegular() || path.Base(filepath.ToSlash(f.Name)) != binName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("open zip entry %s: %w", binName, err)
		}
		writeErr := writeExtractedBinary(rc, binName, dstPath)
		closeErr := rc.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return fmt.Errorf("close zip entry %s: %w", binName, closeErr)
		}
		return nil
	}
	return fmt.Errorf("binary %q not found in archive", binName)
}

// AtomicReplaceBinary replaces targetPath (resolving symlinks) using a temporary
// file created in the same directory followed by os.Rename.
func AtomicReplaceBinary(newBinPath, targetPath string) error {
	resolved := targetPath
	if r, err := filepath.EvalSymlinks(targetPath); err == nil {
		resolved = r
	}
	dir := filepath.Dir(resolved)

	mode := os.FileMode(0o755)
	if info, err := os.Stat(resolved); err == nil {
		mode = info.Mode().Perm() | 0o111
	}

	src, err := os.Open(newBinPath)
	if err != nil {
		return fmt.Errorf("open new binary: %w", err)
	}
	defer func() { _ = src.Close() }()

	tmp, err := os.CreateTemp(dir, ".orbit-update-*")
	if err != nil {
		if os.IsPermission(err) {
			return fmt.Errorf("permission denied writing to %s (try running with sudo): %w", dir, err)
		}
		return fmt.Errorf("create staging file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, src); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("stage new binary: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync staged binary: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod staged binary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close staged binary: %w", err)
	}
	if err := os.Rename(tmpPath, resolved); err != nil {
		// On Windows, a running executable cannot be overwritten directly,
		// but it can be renamed aside to .old before moving the new binary in.
		if runtime.GOOS == "windows" || strings.EqualFold(filepath.Ext(resolved), ".exe") {
			if backupErr := replaceWithBackup(tmpPath, resolved); backupErr == nil {
				cleanup = false
				return nil
			}
		}
		if os.IsPermission(err) {
			return fmt.Errorf("permission denied replacing %s (try running with sudo): %w", resolved, err)
		}
		return fmt.Errorf("replace binary %s: %w", resolved, err)
	}
	cleanup = false
	return nil
}

func replaceWithBackup(tmpPath, targetPath string) error {
	backupPath := targetPath + ".old"
	_ = os.Remove(backupPath)
	if err := os.Rename(targetPath, backupPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		_ = os.Rename(backupPath, targetPath)
		return err
	}
	// Best-effort cleanup; on Windows the running process still holds backupPath until exit.
	_ = os.Remove(backupPath)
	return nil
}

// CheckLatest resolves the latest GitHub release tag and compares it against currentVersion.
func CheckLatest(ctx context.Context, currentVersion string, deps *Deps) (CheckResult, error) {
	d := withDefaults(deps)
	latestURL := fmt.Sprintf("https://github.com/%s/releases/latest", d.Repo)
	effURL, err := d.ResolveLatestURL(ctx, latestURL)
	if err != nil {
		return CheckResult{}, err
	}
	tag, ver, err := ParseReleaseTag(effURL)
	if err != nil {
		return CheckResult{}, err
	}
	return CheckResult{
		CurrentVersion:  strings.TrimPrefix(strings.TrimSpace(currentVersion), "v"),
		LatestVersion:   ver,
		LatestTag:       tag,
		UpdateAvailable: IsNewer(currentVersion, ver),
	}, nil
}

// SelfUpdate downloads, verifies, extracts, and atomically installs the target
// (or latest) release binary in place of the current executable.
func SelfUpdate(ctx context.Context, currentVersion, targetTag string, force bool, deps *Deps) (UpdateResult, error) {
	d := withDefaults(deps)
	curVer := strings.TrimPrefix(strings.TrimSpace(currentVersion), "v")

	var tag, ver string
	if strings.TrimSpace(targetTag) != "" {
		var err error
		tag, ver, err = ParseReleaseTag(targetTag)
		if err != nil {
			return UpdateResult{}, err
		}
		if !force && CompareVersions(curVer, ver) == 0 {
			return UpdateResult{
				PreviousVersion: curVer,
				NewVersion:      ver,
				NewTag:          tag,
				AlreadyLatest:   true,
			}, nil
		}
	} else {
		chk, err := CheckLatest(ctx, currentVersion, &d)
		if err != nil {
			return UpdateResult{}, err
		}
		tag, ver = chk.LatestTag, chk.LatestVersion
		if !force && !chk.UpdateAvailable {
			return UpdateResult{
				PreviousVersion: curVer,
				NewVersion:      ver,
				NewTag:          tag,
				AlreadyLatest:   true,
			}, nil
		}
	}

	archiveName, err := ArchiveName(ver, d.GOOS, d.GOARCH)
	if err != nil {
		return UpdateResult{}, err
	}
	exePath, err := d.ExecPath()
	if err != nil {
		return UpdateResult{}, fmt.Errorf("locate current executable: %w", err)
	}

	tmpDir, err := os.MkdirTemp("", "orbit-selfupdate-*")
	if err != nil {
		return UpdateResult{}, fmt.Errorf("create temp directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	baseURL := fmt.Sprintf("https://github.com/%s/releases/download/%s", d.Repo, tag)
	archivePath := filepath.Join(tmpDir, archiveName)
	checksumsPath := filepath.Join(tmpDir, "checksums.txt")

	if err := d.DownloadFile(ctx, baseURL+"/"+archiveName, archivePath); err != nil {
		return UpdateResult{}, err
	}
	if err := d.DownloadFile(ctx, baseURL+"/checksums.txt", checksumsPath); err != nil {
		return UpdateResult{}, err
	}
	checksumBytes, err := os.ReadFile(checksumsPath)
	if err != nil {
		return UpdateResult{}, fmt.Errorf("read checksums.txt: %w", err)
	}
	if err := VerifySHA256(archivePath, string(checksumBytes), archiveName); err != nil {
		return UpdateResult{}, err
	}

	binName := binaryNameForOS(d.GOOS)
	extractedPath := filepath.Join(tmpDir, binName)
	var extractErr error
	if strings.HasSuffix(archiveName, ".zip") {
		extractErr = ExtractBinaryFromZip(archivePath, binName, extractedPath)
	} else {
		extractErr = ExtractBinaryFromTarGz(archivePath, binName, extractedPath)
	}
	if extractErr != nil {
		return UpdateResult{}, extractErr
	}
	if err := AtomicReplaceBinary(extractedPath, exePath); err != nil {
		return UpdateResult{}, err
	}

	return UpdateResult{
		PreviousVersion: curVer,
		NewVersion:      ver,
		NewTag:          tag,
		BinaryPath:      exePath,
	}, nil
}
