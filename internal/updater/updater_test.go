package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"1.0.1", "1.0.0", true},
		{"v1.1.0", "1.0.9", true},
		{"2.0", "1.9.9", true},
		{"1.0.10", "1.0.9", true},
		{"1.0.0", "1.0.0", false},
		{"1.0.0", "1.0.1", false},
		{"0.9.0", "1.0.0", false},
		{"1.0.1-beta", "1.0.0", true},
		{"garbage", "1.0.0", false},
		{"1.0.0", "", false},
	}
	for _, c := range cases {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestAssetName(t *testing.T) {
	cases := map[string]string{
		AssetName("amd64", true):  "NetCombine-Setup.exe",
		AssetName("amd64", false): "NetCombine.exe",
		AssetName("arm64", true):  "NetCombine-Setup-arm64.exe",
		AssetName("arm64", false): "NetCombine-arm64.exe",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// fakeGitHub serves a release API answer and its download, like GitHub does.
func fakeGitHub(t *testing.T, tag string, payload []byte, digest string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/latest":
			name := AssetName(runtime.GOARCH, true)
			fmt.Fprintf(w, `{"tag_name":%q,"html_url":"https://example/rel","assets":[
				{"name":"other.exe","browser_download_url":"%s/dl/other.exe","size":1,"digest":"sha256:%064d"},
				{"name":%q,"browser_download_url":"%s/dl/%s","size":%d,"digest":"sha256:%s"}]}`,
				tag, srv.URL, 0, name, srv.URL, name, len(payload), digest)
		case strings.HasPrefix(r.URL.Path, "/dl/"):
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	oldLatest, oldPrefix := latestURL, downloadPrefix
	latestURL, downloadPrefix = srv.URL+"/latest", srv.URL+"/dl/"
	t.Cleanup(func() { latestURL, downloadPrefix = oldLatest, oldPrefix })
	return srv
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestCheckAndDownload(t *testing.T) {
	payload := []byte(strings.Repeat("NetCombine update payload ", 50000))
	fakeGitHub(t, "v1.2.0", payload, sha(payload))

	rel, err := Check(context.Background(), "1.0.0", true)
	if err != nil || rel == nil {
		t.Fatalf("Check = %v, %v; want a release", rel, err)
	}
	if rel.Version != "1.2.0" || rel.Asset.Name != AssetName(runtime.GOARCH, true) {
		t.Fatalf("got %+v", rel)
	}

	var last float64
	path, err := Download(context.Background(), rel, t.TempDir(), func(p float64) { last = p })
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if sha(got) != sha(payload) || last != 1 {
		t.Fatalf("downloaded file wrong (progress %v)", last)
	}

	if rel, err := Check(context.Background(), "1.2.0", true); err != nil || rel != nil {
		t.Fatalf("same version: Check = %v, %v; want nil, nil", rel, err)
	}
	if rel, err := Check(context.Background(), "1.3.0", true); err != nil || rel != nil {
		t.Fatalf("newer local version: Check = %v, %v; want nil, nil", rel, err)
	}
}

func TestDownloadRejectsTamperedFile(t *testing.T) {
	payload := []byte("the real installer")
	fakeGitHub(t, "v1.2.0", []byte("a tampered installer"), sha(payload))
	rel, err := Check(context.Background(), "1.0.0", true)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, err := Download(context.Background(), rel, dir, nil); err == nil {
		t.Fatal("tampered download was accepted")
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("tampered download left files behind: %v", left)
	}
}

func TestCheckRejectsForeignDownloadURL(t *testing.T) {
	payload := []byte("x")
	fakeGitHub(t, "v9.0.0", payload, sha(payload))
	downloadPrefix = "https://github.com/" + Repo + "/releases/download/"
	if _, err := Check(context.Background(), "1.0.0", true); err == nil {
		t.Fatal("a download outside the NetCombine releases was accepted")
	}
}

func TestApplyPortableSwapsExe(t *testing.T) {
	sys := filepath.Join(os.Getenv("SystemRoot"), "System32")
	dir := t.TempDir()
	exe := filepath.Join(dir, "NetCombine.exe")
	newExe := filepath.Join(dir, "download", "NetCombine.exe")
	mustCopy(t, filepath.Join(sys, "whoami.exe"), exe)
	mustCopy(t, filepath.Join(sys, "hostname.exe"), newExe)
	want, _ := os.ReadFile(newExe)
	oldBytes, _ := os.ReadFile(exe)

	if err := Apply(newExe, exe, false); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(exe)
	if sha(got) != sha(want) {
		t.Fatal("exe was not replaced with the new version")
	}
	old, err := os.ReadFile(exe + ".old")
	if err != nil || sha(old) != sha(oldBytes) {
		t.Fatal("previous version was not kept as .old")
	}
	CleanupOld(exe)
	if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
		t.Fatal(".old was not cleaned up")
	}
}

func TestIsInstalled(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "NetCombine.exe")
	if IsInstalled(exe) {
		t.Fatal("portable folder reported as installed")
	}
	_ = os.WriteFile(filepath.Join(dir, "Uninstall.exe"), []byte("x"), 0o644)
	if !IsInstalled(exe) {
		t.Fatal("installed folder not detected")
	}
}

// TestLiveGitHubRelease checks the real release feed (skipped with -short or offline).
func TestLiveGitHubRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("network test")
	}
	rel, err := Check(context.Background(), "0.0.1", true)
	if err != nil {
		t.Skipf("GitHub not reachable: %v", err)
	}
	if rel == nil || rel.Asset.Name != AssetName(runtime.GOARCH, true) || len(rel.Asset.SHA256) != 64 {
		t.Fatalf("unexpected live release: %+v", rel)
	}
	t.Logf("latest release %s: %s (%d bytes, sha256 %s)", rel.Version, rel.Asset.Name, rel.Asset.Size, rel.Asset.SHA256[:12])
}

func mustCopy(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatal(err)
	}
}
