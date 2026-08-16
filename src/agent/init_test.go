package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRepoURL(t *testing.T) {
	valid := []string{
		"https://github.com/acme/widget.git",
		"https://github.example.com:8443/acme/widget",
	}
	for _, u := range valid {
		if err := validateRepoURL(u); err != nil {
			t.Errorf("validateRepoURL(%q) = %v, want nil", u, err)
		}
	}

	invalid := map[string]string{
		"empty":            "",
		"ssh":              "git@github.com:acme/widget.git",
		"ssh scheme":       "ssh://git@github.com/acme/widget.git",
		"local file":       "file:///etc/passwd",
		"no host":          "https:///acme/widget",
		"embedded creds":   "https://user:pass@github.com/acme/widget.git",
		"leading dash":     "--upload-pack=touch /tmp/pwned",
		"ext cmd":          "ext::sh -c touch% /tmp/pwned",
		"scheme-less path": "/etc/passwd",
	}
	for name, u := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := validateRepoURL(u); err == nil {
				t.Fatalf("validateRepoURL(%q) = nil, want an error", u)
			}
		})
	}
}

func TestValidateBranch(t *testing.T) {
	for _, b := range []string{"", "main", "feat/thing", "release-1.2"} {
		if err := validateBranch(b); err != nil {
			t.Errorf("validateBranch(%q) = %v, want nil", b, err)
		}
	}
	for _, b := range []string{"--upload-pack=x", "-x", "has space", "a..b", "with\ttab",
		"star*", "q?", "br[x]", "ca^ret", "ti~lde", "co:lon"} {
		if err := validateBranch(b); err == nil {
			t.Errorf("validateBranch(%q) = nil, want an error", b)
		}
	}
}

func TestRunInitRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	if err := runInit(initConfig{repoURL: "git@github.com:a/b.git", workDir: dir, home: dir}); err == nil {
		t.Fatal("expected an ssh URL to be rejected")
	}
	if err := runInit(initConfig{
		repoURL: "https://example.com/a/b.git", branch: "--upload-pack=x",
		workDir: dir, home: dir,
	}); err == nil {
		t.Fatal("expected a flag-shaped branch to be rejected")
	}
}

func TestSkillsPluginDir(t *testing.T) {
	work := t.TempDir()
	if got := skillsPluginDir(work); got != "" {
		t.Fatalf("a repo without a pack returned %q", got)
	}

	pack := filepath.Join(work, ".cursor", ".claude-plugin")
	if err := os.MkdirAll(pack, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pack, "plugin.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := skillsPluginDir(work); got != filepath.Join(work, ".cursor") {
		t.Fatalf("skillsPluginDir = %q", got)
	}
}

func TestWriteGnhfConfig(t *testing.T) {
	work, home := t.TempDir(), t.TempDir()

	if err := writeGnhfConfig(initConfig{workDir: work, home: home}); err != nil {
		t.Fatalf("writeGnhfConfig: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(home, ".gnhf", "config.yml"))
	if err != nil {
		t.Fatalf("config not written: %v", err)
	}
	got := string(raw)
	if !strings.Contains(got, "agent: claude") {
		t.Errorf("config does not select the claude agent:\n%s", got)
	}
	// Keeping the machine awake is meaningless in a container and gnhf's
	// default is on.
	if !strings.Contains(got, "preventSleep: false") {
		t.Errorf("preventSleep not disabled:\n%s", got)
	}
	// A repo with no pack must not get --plugin-dir: the flag errors on a
	// missing directory rather than being ignored.
	if strings.Contains(got, "plugin-dir") {
		t.Errorf("plugin-dir set for a repo with no pack:\n%s", got)
	}
}

func TestWriteGnhfConfigWithSkillsPack(t *testing.T) {
	work, home := t.TempDir(), t.TempDir()
	pack := filepath.Join(work, ".cursor", ".claude-plugin")
	os.MkdirAll(pack, 0o755)
	os.WriteFile(filepath.Join(pack, "plugin.json"), []byte("{}"), 0o644)

	if err := writeGnhfConfig(initConfig{workDir: work, home: home}); err != nil {
		t.Fatalf("writeGnhfConfig: %v", err)
	}
	raw, _ := os.ReadFile(filepath.Join(home, ".gnhf", "config.yml"))
	got := string(raw)

	// gnhf takes agentArgsOverride as a YAML list; a joined string would be
	// passed to claude as one argument and fail.
	want := "agentArgsOverride:\n  claude:\n    - --plugin-dir\n    - " +
		filepath.Join(work, ".cursor") + "\n"
	if !strings.Contains(got, want) {
		t.Errorf("plugin-dir not wired as a list:\ngot:\n%s\nwant to contain:\n%s", got, want)
	}
}

func TestWriteGnhfConfigUnwritableHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(home, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := writeGnhfConfig(initConfig{workDir: t.TempDir(), home: home}); err == nil {
		t.Fatal("expected an error writing into an unwritable HOME")
	}
}

// gitAvailable skips a test when git is not on PATH, so the suite still runs on
// a machine without it.
func gitAvailable(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
}

// localOrigin creates a repository with one commit on "main" and returns a path
// usable as a clone source.
func localOrigin(t *testing.T) string {
	t.Helper()
	origin := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "test"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = origin
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	os.WriteFile(filepath.Join(origin, "README.md"), []byte("hi\n"), 0o644)
	for _, args := range [][]string{{"add", "."}, {"commit", "-qm", "init"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = origin
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return origin
}

func TestSyncRepoClonesThenUpdatesInPlace(t *testing.T) {
	gitAvailable(t)
	origin := localOrigin(t)
	work := filepath.Join(t.TempDir(), "workspace")

	cfg := initConfig{repoURL: origin, branch: "main", workDir: work}
	if err := syncRepo(cfg); err != nil {
		t.Fatalf("clone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "README.md")); err != nil {
		t.Fatalf("clone did not produce the tree: %v", err)
	}

	// The workspace is a PVC, so a restarted pod re-runs init against an
	// existing clone. That must update rather than fail on a non-empty dir —
	// and must not discard work the previous run committed but could not push.
	local := filepath.Join(work, "LOCAL.md")
	os.WriteFile(local, []byte("uncommitted\n"), 0o644)

	if err := syncRepo(cfg); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if _, err := os.Stat(local); err != nil {
		t.Fatalf("second sync destroyed local work: %v", err)
	}
}

func TestSyncRepoCloneFailureSurfaces(t *testing.T) {
	gitAvailable(t)
	work := filepath.Join(t.TempDir(), "workspace")
	err := syncRepo(initConfig{repoURL: filepath.Join(t.TempDir(), "nope"), workDir: work})
	if err == nil {
		t.Fatal("expected an error cloning a nonexistent origin")
	}
}

func TestParseInitConfigDefaults(t *testing.T) {
	t.Setenv("REPO_URL", "https://example.com/a/b.git")
	t.Setenv("REPO_BRANCH", "")
	t.Setenv("WORK_DIR", "")
	t.Setenv("HOME", "")

	cfg := parseInitConfig()
	if cfg.workDir != "/home/claude/workspace" {
		t.Errorf("workDir = %q", cfg.workDir)
	}
	if cfg.home != "/home/claude/state" {
		t.Errorf("home = %q", cfg.home)
	}
	if cfg.repoURL != "https://example.com/a/b.git" {
		t.Errorf("repoURL = %q", cfg.repoURL)
	}
}

func TestRunInitEndToEnd(t *testing.T) {
	gitAvailable(t)
	origin := localOrigin(t)
	home := t.TempDir()
	work := filepath.Join(t.TempDir(), "workspace")

	// runInit validates https, so drive the two halves it composes instead —
	// this is the same sequence with a local origin standing in for a remote.
	cfg := initConfig{repoURL: origin, branch: "main", workDir: work, home: home}
	if err := syncRepo(cfg); err != nil {
		t.Fatalf("syncRepo: %v", err)
	}
	if err := writeGnhfConfig(cfg); err != nil {
		t.Fatalf("writeGnhfConfig: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gnhf", "config.yml")); err != nil {
		t.Fatalf("config not written: %v", err)
	}
}

// httpsOrigin serves a bare repository over TLS using git's dumb HTTP
// protocol, so runInit can be exercised against a real https URL rather than
// having its validation stubbed out.
func httpsOrigin(t *testing.T) string {
	t.Helper()
	src := localOrigin(t)
	root := t.TempDir()
	bare := filepath.Join(root, "repo.git")

	for _, c := range [][]string{
		{"clone", "--bare", "-q", src, bare},
		{"-C", bare, "update-server-info"},
	} {
		cmd := exec.Command("git", c...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", c, err, out)
		}
	}

	srv := httptest.NewTLSServer(http.FileServer(http.Dir(root)))
	t.Cleanup(srv.Close)
	// The test server's certificate is self-signed; git has no way to trust it.
	t.Setenv("GIT_SSL_NO_VERIFY", "true")
	return srv.URL + "/repo.git"
}

func TestRunInitOverHTTPS(t *testing.T) {
	gitAvailable(t)
	origin := httpsOrigin(t)
	home := t.TempDir()
	work := filepath.Join(t.TempDir(), "workspace")

	if err := runInit(initConfig{repoURL: origin, workDir: work, home: home}); err != nil {
		t.Fatalf("runInit: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "README.md")); err != nil {
		t.Fatalf("clone did not produce the tree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gnhf", "config.yml")); err != nil {
		t.Fatalf("gnhf config not written: %v", err)
	}

	// Re-running against the same PVC must update rather than fail.
	if err := runInit(initConfig{repoURL: origin, workDir: work, home: home}); err != nil {
		t.Fatalf("second runInit: %v", err)
	}
}

func TestRunInitReportsCloneFailure(t *testing.T) {
	gitAvailable(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	defer srv.Close()
	t.Setenv("GIT_SSL_NO_VERIFY", "true")

	err := runInit(initConfig{
		repoURL: srv.URL + "/missing.git",
		workDir: filepath.Join(t.TempDir(), "workspace"),
		home:    t.TempDir(),
	})
	if err == nil {
		t.Fatal("expected a clone failure to surface")
	}
}

func TestUpdateRepoSurfacesFailures(t *testing.T) {
	gitAvailable(t)
	origin := localOrigin(t)
	work := filepath.Join(t.TempDir(), "workspace")
	cfg := initConfig{repoURL: origin, branch: "main", workDir: work}
	if err := syncRepo(cfg); err != nil {
		t.Fatalf("clone: %v", err)
	}

	// Origin has gone away between runs.
	gone := cfg
	gone.repoURL = filepath.Join(t.TempDir(), "vanished")
	if err := syncRepo(gone); err == nil {
		t.Fatal("expected fetch against a missing origin to fail")
	}

	// The requested branch does not exist on the remote.
	missing := cfg
	missing.branch = "no-such-branch"
	if err := syncRepo(missing); err == nil {
		t.Fatal("expected checkout of a missing branch to fail")
	}
}

func TestWriteGnhfConfigUnwritableTarget(t *testing.T) {
	home := t.TempDir()
	// A directory where the config file belongs makes the write itself fail,
	// which is a different path from failing to create the directory.
	if err := os.MkdirAll(filepath.Join(home, ".gnhf", "config.yml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeGnhfConfig(initConfig{workDir: t.TempDir(), home: home}); err == nil {
		t.Fatal("expected an error when config.yml is not a file")
	}
}

func TestUpdateRepoOnBrokenCheckout(t *testing.T) {
	gitAvailable(t)
	// A .git that is not a repository: syncRepo takes the update path because
	// the directory exists, and the first git call fails.
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := syncRepo(initConfig{repoURL: "https://example.com/a/b.git", workDir: work})
	if err == nil {
		t.Fatal("expected a broken checkout to surface an error")
	}
}

func TestMaybeRunInit(t *testing.T) {
	for _, args := range [][]string{
		{"convocate-agent-wrapper"},
		{"convocate-agent-wrapper", "serve"},
		{"convocate-agent-wrapper", "--init"},
	} {
		if maybeRunInit(args) {
			t.Fatalf("%v was treated as init mode", args)
		}
	}
}

func TestMaybeRunInitHandlesInit(t *testing.T) {
	gitAvailable(t)
	origin := httpsOrigin(t)
	home := t.TempDir()
	work := filepath.Join(t.TempDir(), "workspace")

	t.Setenv("REPO_URL", origin)
	t.Setenv("REPO_BRANCH", "main")
	t.Setenv("WORK_DIR", work)
	t.Setenv("HOME", home)

	if !maybeRunInit([]string{"convocate-agent-wrapper", "init"}) {
		t.Fatal("init subcommand was not handled")
	}
	if _, err := os.Stat(filepath.Join(work, "README.md")); err != nil {
		t.Fatalf("init did not clone: %v", err)
	}
}
