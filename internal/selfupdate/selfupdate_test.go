package selfupdate

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const oldTag = "v0.5.99"
const newTag = "v0.5.100"
const installerName = "AHA2-Setup-User-x64.exe"

func TestVersionOrder(t *testing.T) {
	for _, pair := range [][2]string{
		{newTag, oldTag}, {"v2.0.0", "1.9999999999999999.0"}, {"1.0.0", "1.0.0-rc.1"},
		{"1.0.0-rc.10", "1.0.0-rc.2"}, {"1.0.0-alpha.beta", "1.0.0-alpha.1"}, {"1.0.0-alpha.1", "1.0.0-alpha"},
	} {
		if got, ok := compareVersions(pair[0], pair[1]); !ok || got <= 0 {
			t.Errorf("%q should sort after %q, got (%d, %t)", pair[0], pair[1], got, ok)
		}
	}
	if got, ok := compareVersions("v1.0.0+first", "1.0.0+other"); got != 0 || !ok {
		t.Fatalf("build metadata changed precedence: %d, %t", got, ok)
	}
	for _, invalid := range []string{"dev", "v1.0", "1.0.00", "1.0.0-01", "1.0.0-", "1.0.0+", "1.2.3/../../tmp"} {
		if _, ok := compareVersions(invalid, newTag); ok {
			t.Errorf("accepted %q", invalid)
		}
	}
}

type githubFixture struct {
	base         string
	checks       atomic.Int32
	checkStatus  int
	body         string
	shaBody      string
	redirect     string
	releaseHook  func()
	downloadHook func()
}

func newGithubFixture(t *testing.T, fixture *githubFixture) github {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(fixture.serve))
	fixture.base = server.URL
	t.Cleanup(server.Close)
	return github{api: server.URL, web: server.URL}
}

func (f *githubFixture) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/repos" + repository + "/latest":
		f.checks.Add(1)
		if f.releaseHook != nil {
			f.releaseHook()
		}
		if f.checkStatus != 0 {
			w.WriteHeader(f.checkStatus)
			return
		}
		published := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
		_ = json.NewEncoder(w).Encode(release{
			Tag: newTag, URL: f.base + repository + "/tag/" + newTag, PublishedAt: &published,
			Notes: "Update notes",
			Assets: []asset{
				{Name: installerName, URL: f.base + repository + "/download/" + newTag + "/" + installerName, Size: int64(len(f.body))},
				{Name: checksumName, URL: f.base + repository + "/download/" + newTag + "/" + checksumName},
			},
		})
	case repository + "/latest":
		http.Redirect(w, r, repository+"/tag/"+newTag, http.StatusFound)
	case repository + "/tag/" + newTag:
		fmt.Fprint(w, `<relative-time datetime="2026-12-06T12:00:00Z"></relative-time><div class="markdown-body"><p>Update notes</p></div>`)
	case repository + "/expanded_assets/" + newTag:
		for _, name := range []string{installerName, checksumName} {
			fmt.Fprintf(w, `<a href="%s/download/%s/%s">download</a>`, repository, newTag, name)
		}
		fmt.Fprint(w, `<a href="https://evil.example/asset.exe">untrusted</a>`)
	case repository + "/download/" + newTag + "/" + checksumName:
		fmt.Fprint(w, f.shaBody)
	case repository + "/download/" + newTag + "/" + installerName:
		if f.downloadHook != nil {
			f.downloadHook()
		}
		if f.redirect != "" {
			http.Redirect(w, r, f.redirect, http.StatusFound)
			return
		}
		fmt.Fprint(w, f.body)
	default:
		http.NotFound(w, r)
	}
}

func TestGitHubReleaseDiscovery(t *testing.T) {
	for _, status := range []int{0, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			source := newGithubFixture(t, &githubFixture{checkStatus: status})
			got, err := source.discover(t.Context())
			if err != nil || got.Tag != newTag || got.PublishedAt == nil || got.asset(installerName).URL == "" || len(got.Assets) != 2 {
				t.Fatalf("discover: %+v %v", got, err)
			}
			if got.Notes != "Update notes" {
				t.Errorf("release notes %q", got.Notes)
			}
		})
	}
}

func TestGitHubDownloadBoundary(t *testing.T) {
	source := github{web: "https://github.com"}
	for _, test := range []struct {
		address string
		want    bool
	}{
		{"https://github.com/file", true}, {"https://release-assets.githubusercontent.com/signed", true},
		{"https://objects.githubusercontent.com/file", true}, {"http://objects.githubusercontent.com/file", false},
		{"https://objects.githubusercontent.com:443/file", false}, {"https://github.com.attacker.invalid/file", false},
		{"https://github.com@attacker.invalid/file", false}, {"https://user@github.com/file", false},
		{"http://127.0.0.1:8080/file", false}, {"https://api.github.com/file", false},
	} {
		endpoint, err := url.Parse(test.address)
		if err != nil || source.allowedDownload(endpoint) != test.want {
			t.Errorf("allowlist for %s, want %v", test.address, test.want)
		}
	}
	for _, filename := range []string{"/other/repo/releases/download/" + newTag + "/" + installerName, repository + "/download/" + oldTag + "/" + installerName} {
		if source.validAsset(newTag, asset{Name: installerName, URL: source.web + filename}) {
			t.Errorf("accepted cross-release asset: %s", filename)
		}
	}
}

func TestVerifiedDownload(t *testing.T) {
	body := "official installer fixture"
	sum := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), installerName)
	for _, test := range []struct {
		name, content, sums, redirect, want string
	}{
		{name: "verified", content: body, sums: sum},
		{name: "tampered", content: body + "!", sums: sum, want: "SHA-256 校验失败"},
		{name: "missing", content: body, sums: strings.ReplaceAll(sum, installerName, "another.exe"), want: "缺少"},
		{name: "duplicate", content: body, sums: sum + sum, want: "重复"},
		{name: "redirect", content: body, sums: sum, redirect: "http://127.0.0.1:1/private?secret=hidden", want: "跳转"},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := newGithubFixture(t, &githubFixture{body: test.content, shaBody: test.sums, redirect: test.redirect})
			rel, err := source.discover(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			var verified bool
			var last int64
			file, err := source.download(t.Context(), rel, rel.asset(installerName), dir,
				func(n, _ int64) { last = n }, func() error { verified = true; return nil })
			if test.want != "" {
				entries, readErr := os.ReadDir(dir)
				if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), "hidden") || len(entries) != 0 || readErr != nil {
					t.Fatalf("download = %q %v, files = %v, %v", file, err, entries, readErr)
				}
				return
			}
			data, readErr := os.ReadFile(file)
			if err != nil || readErr != nil || string(data) != body || !verified || last != int64(len(body)) {
				t.Fatalf("download = %q %v, body = %q %v, verification = %t, bytes = %d", file, err, data, readErr, verified, last)
			}
		})
	}
}

func TestExtractPackage(t *testing.T) {
	for _, test := range []struct {
		name, member string
		kind         byte
		wantError    bool
	}{
		{"valid", "bundle/bin/aha2", tar.TypeReg, false},
		{"traversal", "bundle/../escape", tar.TypeReg, true},
		{"absolute", "/bundle/evil", tar.TypeReg, true},
		{"backslash", "bundle/..\\outside", tar.TypeReg, true},
		{"symlink", "bundle/link", tar.TypeSymlink, true},
		{"hardlink", "bundle/link", tar.TypeLink, true},
		{"duplicate", "bundle/install.sh", tar.TypeReg, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			filename := filepath.Join(dir, "bundle.tar.gz")
			file, err := os.Create(filename)
			if err != nil {
				t.Fatal(err)
			}
			zipped := gzip.NewWriter(file)
			writer := tar.NewWriter(zipped)
			addEntry := func(name string, flag byte) {
				t.Helper()
				head := &tar.Header{Name: name, Typeflag: flag, Mode: 0755}
				if flag == tar.TypeReg {
					head.Size = 1
				} else {
					head.Linkname = "../outside"
				}
				if err := writer.WriteHeader(head); err != nil {
					t.Fatal(err)
				}
				if flag == tar.TypeReg {
					if _, err := writer.Write([]byte("!")); err != nil {
						t.Fatal(err)
					}
				}
			}
			addEntry("bundle/install.sh", tar.TypeReg)
			addEntry(test.member, test.kind)
			if err := errors.Join(writer.Close(), zipped.Close(), file.Close()); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "out")
			script, err := extractPackage(filename, out, "bundle")
			if test.wantError {
				if err == nil {
					t.Fatal("unsafe archive accepted")
				}
				return
			}
			if err != nil || script != filepath.Join(out, "bundle", "install.sh") {
				t.Fatalf("extract: %q %v", script, err)
			}
		})
	}
}

type installerFunc func(installJob) error

func (f installerFunc) launch(job installJob) error { return f(job) }

func TestApplyConcurrencyAndReconciliation(t *testing.T) {
	body := "verified asset"
	downloadStarted, finishDownload := make(chan struct{}), make(chan struct{})
	g := newGithubFixture(t, &githubFixture{
		body: body, shaBody: fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), installerName),
		downloadHook: func() { close(downloadStarted); <-finishDownload },
	})
	defer func() {
		select {
		case <-finishDownload:
		default:
			close(finishDownload)
		}
	}()
	var tasks atomic.Int32
	tasks.Store(3)
	config := Config{Version: oldTag, DataDir: t.TempDir(),
		ActiveTasks: func(context.Context) (int, error) { return int(tasks.Load()), nil }}
	service, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	installed := make(chan installJob, 1)
	service.source, service.assetName, service.runtimeReason = g, installerName, ""
	service.installer = installerFunc(func(job installJob) error {
		content, err := os.ReadFile(job.asset)
		if err != nil || string(content) != body {
			return fmt.Errorf("installer received a bad asset: %q, %w", content, err)
		}
		installed <- job
		return writeAtomic(job.receipt+".started", []byte("1"))
	})
	var conflict *ActiveTasksError
	if _, err := service.Apply(t.Context(), newTag, false); !errors.As(err, &conflict) || conflict.Count != 3 {
		t.Fatalf("active tasks result: %v", err)
	}
	initial, err := service.Apply(t.Context(), newTag, true)
	if err != nil || initial.Status.State != Downloading {
		t.Fatalf("apply = %+v %v", initial, err)
	}
	select {
	case <-downloadStarted:
	case <-time.After(4 * time.Second):
		t.Fatal("download not started")
	}
	if _, err := service.Apply(t.Context(), newTag, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent apply = %v", err)
	}
	close(finishDownload)
	var job installJob
	select {
	case job = <-installed:
	case <-time.After(4 * time.Second):
		t.Fatal("installer not launched")
	}
	waitForState(t, service, Restarting)
	old, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	waitForState(t, old, Restarting)
	if err := writeAtomic(job.receipt, []byte("installer exited 17")); err != nil {
		t.Fatal(err)
	}
	failed := waitForState(t, old, Failed)
	if failed.Error != "installer exited 17" || failed.LogPath != initial.Status.LogPath {
		t.Fatalf("failed state = %+v", failed)
	}

	// The old process cannot undo a newer failure, even for the same job.
	if err := service.persist(service.status, job.id); !errors.Is(err, ErrBusy) {
		t.Fatalf("late write = %v", err)
	}
	// Use a separate handoff to test a running version ahead of the target.
	id, err := newJobID()
	if err != nil {
		t.Fatal(err)
	}
	if err := old.persist(Status{State: Restarting, TargetVersion: newTag, FromVersion: oldTag}, id); err != nil {
		t.Fatal(err)
	}
	config.Version = "v0.5.101"
	recovered, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	waitForState(t, recovered, Succeeded)
	var onDisk savedStatus
	data, err := os.ReadFile(filepath.Join(service.root, "status.json"))
	if err != nil || json.Unmarshal(data, &onDisk) != nil || onDisk.State != Succeeded {
		t.Fatalf("persisted state = %s, %v", data, err)
	}
}

func TestInstallerLaunchFailurePersistsAndAllowsRetry(t *testing.T) {
	body := "verified asset"
	source := newGithubFixture(t, &githubFixture{
		body: body, shaBody: fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), installerName),
	})
	config := Config{Version: oldTag, DataDir: t.TempDir()}
	service, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	service.source, service.assetName, service.runtimeReason = source, installerName, ""
	jobs := make(chan installJob, 2)
	var attempts atomic.Int32
	launchErr := errors.New("Windows 安装启动器未能启动安装进程")
	service.installer = installerFunc(func(job installJob) error {
		jobs <- job
		if attempts.Add(1) == 1 {
			return launchErr
		}
		return writeAtomic(job.receipt+".started", []byte("1"))
	})
	if _, err := service.Apply(t.Context(), newTag, false); err != nil {
		t.Fatal(err)
	}
	failed := waitForState(t, service, Failed)
	if failed.Error != launchErr.Error() {
		t.Fatalf("failed state = %+v", failed)
	}
	first := <-jobs
	if _, err := os.Stat(first.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed job directory should be removed: %v", err)
	}
	log, err := os.ReadFile(failed.LogPath)
	if err != nil || !strings.Contains(string(log), launchErr.Error()) {
		t.Fatalf("launch failure log = %q, %v", log, err)
	}
	restored, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	if status := waitForState(t, restored, Failed); status.Error != failed.Error || status.LogPath != failed.LogPath {
		t.Fatalf("restored failure = %+v", status)
	}
	if _, err := service.Apply(t.Context(), newTag, false); err != nil {
		t.Fatal(err)
	}
	status := waitForState(t, service, Restarting)
	if retry := <-jobs; retry.id == first.id || status.Error != "" {
		t.Fatalf("retry = %q, status = %+v", retry.id, status)
	}
}

func waitForState(t *testing.T, service *Service, state string) Status {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		view, err := service.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if view.Status.State == state {
			return view.Status
		}
		time.Sleep(10 * time.Millisecond)
	}
	view, _ := service.Snapshot(t.Context())
	t.Fatalf("waiting for %s, got %+v", state, view.Status)
	return Status{}
}

func TestOnDemandCacheAndDevelopmentBuild(t *testing.T) {
	fixture := &githubFixture{}
	source := newGithubFixture(t, fixture)
	s, err := New(Config{Version: "dev", DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	s.source = source
	if _, err := s.Snapshot(t.Context()); err != nil || fixture.checks.Load() != 0 {
		t.Fatalf("snapshot fetched GitHub: %v", err)
	}
	for _, force := range []bool{false, false, true} {
		result, err := s.Check(t.Context(), force)
		if err != nil || result.HasUpdate || result.CanUpgrade || result.LatestVersion != newTag || result.ReasonCode != "development" {
			t.Fatalf("check: %+v %v", result, err)
		}
	}
	if count := fixture.checks.Load(); count != 2 {
		t.Fatalf("GitHub requested %d times, want 2", count)
	}
}

func TestInstallerArguments(t *testing.T) {
	for _, platform := range []struct{ os, arch, asset string }{
		{"windows", "amd64", installerName}, {"linux", "amd64", "AHA2-linux-amd64.tar.gz"},
		{"linux", "arm64", "AHA2-linux-arm64.tar.gz"}, {"darwin", "amd64", "AHA2-macos-amd64.tar.gz"},
		{"darwin", "arm64", "AHA2-macos-arm64.tar.gz"}, {"freebsd", "amd64", ""}, {"windows", "arm64", ""},
	} {
		if got := platformAsset(platform.os, platform.arch); got != platform.asset {
			t.Errorf("platform %s/%s = %q", platform.os, platform.arch, got)
		}
	}
	win := windowsInstallArgs("C:/AHA 2", "D:/Data Dir", "C:/Log Path")
	want := []string{"/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/CLOSEAPPLICATIONS", "/DIR=C:/AHA 2", "/DATADIR=D:/Data Dir", "/LOG=C:/Log Path"}
	if !slices.Equal(win, want) {
		t.Fatal(win)
	}
	paths := map[string]string{"CONFIG_DIR": "/config", "SYSTEMD_USER_DIR": "/systemd", "LAUNCH_AGENTS_DIR": "/Launch Agents"}
	common := []string{"/asset/install.sh", "--bin-dir", "/bin dir", "--data-dir", "/data dir", "--listen", "127.0.0.1:8000"}
	for platform, extra := range map[string][]string{
		"linux":  {"--config-dir", "/config", "--systemd-dir", "/systemd"},
		"darwin": {"--launch-agents-dir", "/Launch Agents"},
	} {
		got := unixInstallArgs(platform, "/asset/install.sh", "/bin dir", "/data dir", "127.0.0.1:8000", paths)
		if !slices.Equal(got, append(slices.Clone(common), extra...)) {
			t.Errorf("%s args = %v", platform, got)
		}
	}
}

func TestProxyClientCannotDropDownloadRedirectPolicy(t *testing.T) {
	var requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, "unexpected redirect")
	}))
	defer target.Close()
	body := "verified asset"
	source := newGithubFixture(t, &githubFixture{
		body: body, shaBody: fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), installerName),
		redirect: target.URL,
	})
	source.client = func(_ context.Context, base *http.Client) (*http.Client, error) {
		// Mirrors the shared external proxy factory's brand-new client.
		return &http.Client{Timeout: base.Timeout}, nil
	}
	rel, err := source.discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, err = source.download(t.Context(), rel, rel.asset(installerName), t.TempDir(),
		func(int64, int64) {}, func() error { return nil })
	if err == nil || requests.Load() != 0 {
		t.Fatalf("redirect policy was bypassed: %v, unexpected requests=%d", err, requests.Load())
	}
}

func TestTaskStartingDuringDownloadRequiresConfirmation(t *testing.T) {
	body := "verified asset"
	var activeTasks atomic.Int32
	source := newGithubFixture(t, &githubFixture{
		body: body, shaBody: fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(body)), installerName),
		downloadHook: func() { activeTasks.Store(1) },
	})
	service, err := New(Config{Version: oldTag, DataDir: t.TempDir(),
		ActiveTasks: func(context.Context) (int, error) { return int(activeTasks.Load()), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	service.source, service.assetName, service.runtimeReason = source, installerName, ""
	service.installer = installerFunc(func(installJob) error { return errors.New("installer should never run") })
	if _, err := service.Apply(t.Context(), newTag, false); err != nil {
		t.Fatal(err)
	}
	if state := waitForState(t, service, Failed); !strings.Contains(state.Error, "1 个任务") {
		t.Fatal(state)
	}
}
