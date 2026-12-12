// Package updater keeps NetCombine on the latest GitHub release.
//
// On every launch the app asks GitHub for the latest release. When it is newer than the
// running version, the matching file for this PC (installer or portable build, x64 or
// ARM64) is downloaded, checked against the SHA-256 digest GitHub publishes for it, and
// installed, and NetCombine restarts on the new version.
package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Repo is the GitHub repository NetCombine releases are published to.
const Repo = "jaisinghdeol17/Net-Combine"

// Overridable in tests.
var (
	latestURL      = "https://api.github.com/repos/" + Repo + "/releases/latest"
	downloadPrefix = "https://github.com/" + Repo + "/releases/download/"
	httpClient     = &http.Client{Timeout: 10 * time.Minute}
)

// Asset is one downloadable file of a release.
type Asset struct {
	Name   string
	URL    string
	Size   int64
	SHA256 string // lowercase hex
}

// Release is a newer NetCombine release with the file to install on this PC.
type Release struct {
	Version string // e.g. "1.0.1"
	PageURL string
	Asset   Asset
}

type ghRelease struct {
	TagName    string `json:"tag_name"`
	HTMLURL    string `json:"html_url"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Size               int64  `json:"size"`
		Digest             string `json:"digest"`
	} `json:"assets"`
}

// AssetName returns the release file NetCombine updates itself with: the installer for an
// installed copy, the portable exe otherwise.
func AssetName(goarch string, installed bool) string {
	suffix := ""
	if goarch == "arm64" {
		suffix = "-arm64"
	}
	if installed {
		return "NetCombine-Setup" + suffix + ".exe"
	}
	return "NetCombine" + suffix + ".exe"
}

// IsInstalled reports whether exePath belongs to an installed copy (Setup puts
// Uninstall.exe next to NetCombine.exe; the portable build has none).
func IsInstalled(exePath string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(exePath), "Uninstall.exe"))
	return err == nil
}

// Check asks GitHub for the latest release. It returns nil, nil when current is up to date.
func Check(ctx context.Context, current string, installed bool) (*Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "NetCombine/"+current)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub answered %s", resp.Status)
	}
	var gr ghRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&gr); err != nil {
		return nil, fmt.Errorf("read release info: %w", err)
	}
	if gr.Draft || gr.Prerelease {
		return nil, nil
	}
	latest := strings.TrimPrefix(strings.TrimSpace(gr.TagName), "v")
	if !Newer(latest, current) {
		return nil, nil
	}
	want := AssetName(runtime.GOARCH, installed)
	for _, a := range gr.Assets {
		if a.Name != want {
			continue
		}
		sum := strings.ToLower(strings.TrimPrefix(a.Digest, "sha256:"))
		if len(sum) != 64 {
			return nil, fmt.Errorf("release %s has no SHA-256 for %s", latest, want)
		}
		if !strings.HasPrefix(a.BrowserDownloadURL, downloadPrefix) {
			return nil, fmt.Errorf("unexpected download address for %s", want)
		}
		return &Release{
			Version: latest,
			PageURL: gr.HTMLURL,
			Asset:   Asset{Name: a.Name, URL: a.BrowserDownloadURL, Size: a.Size, SHA256: sum},
		}, nil
	}
	return nil, fmt.Errorf("release %s has no %s", latest, want)
}

// Newer reports whether version a is newer than b (dotted numeric versions, "v" optional).
func Newer(a, b string) bool {
	pa, okA := parseVersion(a)
	pb, okB := parseVersion(b)
	if !okA || !okB {
		return false
	}
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func parseVersion(s string) ([3]int, bool) {
	var v [3]int
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// DownloadDir is where updates are downloaded to.
func DownloadDir() string {
	return filepath.Join(os.TempDir(), "NetCombine-update")
}

// Download fetches the release file into dir and verifies its size and SHA-256.
// progress (optional) receives the fraction downloaded, 0..1.
func Download(ctx context.Context, rel *Release, dir string, progress func(float64)) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, rel.Asset.Name)
	tmp := dst + ".part"
	_ = os.Remove(tmp)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.Asset.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "NetCombine-updater")
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download answered %s", resp.Status)
	}

	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	total := rel.Asset.Size
	var done int64
	buf := make([]byte, 256<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(tmp)
				return "", werr
			}
			h.Write(buf[:n])
			done += int64(n)
			if total > 0 && done > total {
				f.Close()
				os.Remove(tmp)
				return "", errors.New("download is larger than expected")
			}
			if progress != nil && total > 0 {
				progress(float64(done) / float64(total))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(tmp)
			return "", rerr
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	if total > 0 && done != total {
		os.Remove(tmp)
		return "", fmt.Errorf("download incomplete (%d of %d bytes)", done, total)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != rel.Asset.SHA256 {
		os.Remove(tmp)
		return "", errors.New("downloaded file failed its SHA-256 check")
	}
	_ = os.Remove(dst)
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return dst, nil
}

// Apply installs a downloaded update. The caller must exit right after a nil return.
//
// Installed copy: runs the new Setup silently with --update; it replaces the files in the
// install folder and starts the new NetCombine. NetCombine runs as administrator, so Setup
// inherits that and no second UAC prompt appears.
//
// Portable copy: the running exe is renamed to <name>.old (Windows allows renaming a
// running exe), the new one takes its place, and it is started. CleanupOld removes the
// .old file on the next launch.
func Apply(downloaded, exePath string, installed bool) error {
	if installed {
		cmd := exec.Command(downloaded, "--quiet", "--update", "--dir", filepath.Dir(exePath))
		cmd.Dir = filepath.Dir(downloaded)
		return cmd.Start()
	}
	old := exePath + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exePath, old); err != nil {
		return fmt.Errorf("replace %s: %w", filepath.Base(exePath), err)
	}
	if err := copyFile(downloaded, exePath); err != nil {
		_ = os.Remove(exePath)
		_ = os.Rename(old, exePath)
		return fmt.Errorf("replace %s: %w", filepath.Base(exePath), err)
	}
	cmd := exec.Command(exePath)
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err != nil {
		_ = os.Remove(exePath)
		_ = os.Rename(old, exePath)
		return err
	}
	_ = os.Remove(downloaded)
	return nil
}

// CleanupOld removes what a previous update left behind: the portable build's
// <exe>.old and the downloaded files. Safe to call on every launch.
func CleanupOld(exePath string) {
	if exePath != "" {
		_ = os.Remove(exePath + ".old")
	}
	_ = os.RemoveAll(DownloadDir())
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
