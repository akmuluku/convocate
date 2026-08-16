// Init mode — the work an init container does before the loop starts.
//
// Clones the target repository into the workspace and writes the gnhf config
// that points the Claude CLI at the repo's own skills pack. Runs as
// `convocate-agent-wrapper init` and exits; it never serves anything.

package main

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// initConfig is the environment an init container runs with.
type initConfig struct {
	repoURL string
	branch  string
	workDir string
	home    string
}

func parseInitConfig() initConfig {
	return initConfig{
		repoURL: os.Getenv("REPO_URL"),
		branch:  os.Getenv("REPO_BRANCH"),
		workDir: envOr("WORK_DIR", "/home/claude/workspace"),
		home:    envOr("HOME", "/home/claude/state"),
	}
}

// validateRepoURL accepts only what we can actually authenticate to and that
// git will not mistake for something else.
//
// https only: the credential helper supplies a username and password, which is
// an https mechanism. An ssh remote would need a deploy key that the token
// chain deliberately does not provision, and would fail at push time rather
// than here.
func validateRepoURL(raw string) error {
	if raw == "" {
		return fmt.Errorf("REPO_URL is empty")
	}
	// A URL beginning with "-" would be read as a flag by git rather than as a
	// remote, whatever the argument order.
	if strings.HasPrefix(raw, "-") {
		return fmt.Errorf("repo URL may not begin with '-'")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("repo URL is not a URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("repo URL must be https, got %q", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("repo URL has no host")
	}
	// Credentials in the URL would end up in .git/config on the PVC, which is
	// exactly what the 0400 token file exists to avoid.
	if u.User != nil {
		return fmt.Errorf("repo URL must not embed credentials")
	}
	return nil
}

// validateBranch rejects a ref that git would read as a flag or that would not
// be a valid ref name. Left empty, the remote's default branch is used.
func validateBranch(b string) error {
	if b == "" {
		return nil
	}
	if strings.HasPrefix(b, "-") {
		return fmt.Errorf("branch may not begin with '-'")
	}
	if strings.ContainsAny(b, " \t\n\\:?*[~^") || strings.Contains(b, "..") {
		return fmt.Errorf("branch %q is not a valid ref name", b)
	}
	return nil
}

// runInit performs the clone and writes the gnhf config. It is idempotent: the
// workspace is a PersistentVolumeClaim, so a restarted pod finds the previous
// clone and updates it rather than failing on a non-empty directory.
func runInit(cfg initConfig) error {
	if err := validateRepoURL(cfg.repoURL); err != nil {
		return err
	}
	if err := validateBranch(cfg.branch); err != nil {
		return err
	}

	if err := syncRepo(cfg); err != nil {
		return err
	}
	return writeGnhfConfig(cfg)
}

// syncRepo clones the repository, or refreshes an existing clone in place.
func syncRepo(cfg initConfig) error {
	gitDir := filepath.Join(cfg.workDir, ".git")
	if _, err := os.Stat(gitDir); err == nil {
		log.Printf("[init] Existing clone found in %s — updating", cfg.workDir)
		return updateRepo(cfg)
	}

	log.Printf("[init] Cloning %s into %s", cfg.repoURL, cfg.workDir)
	args := []string{"clone", "--recurse-submodules"}
	if cfg.branch != "" {
		args = append(args, "--branch", cfg.branch)
	}
	// "--" stops git reading the URL as an option even if validation is ever
	// loosened.
	args = append(args, "--", cfg.repoURL, cfg.workDir)
	return runGit(cfg.workDir, args...)
}

// updateRepo brings an existing clone up to date without discarding anything
// the previous run committed but could not push.
func updateRepo(cfg initConfig) error {
	if err := runGit(cfg.workDir, "remote", "set-url", "origin", cfg.repoURL); err != nil {
		return err
	}
	if err := runGit(cfg.workDir, "fetch", "--recurse-submodules", "origin"); err != nil {
		return err
	}
	if cfg.branch != "" {
		if err := runGit(cfg.workDir, "checkout", cfg.branch); err != nil {
			return err
		}
	}
	return runGit(cfg.workDir, "submodule", "update", "--init", "--recursive")
}

// runGit executes git with an explicit argument vector — never through a shell,
// so a repo URL or branch cannot become a command.
func runGit(dir string, args ...string) error {
	cmd := exec.Command("git", args...)
	// A clone creates its own target, so run from the parent until it exists.
	if _, err := os.Stat(dir); err == nil {
		cmd.Dir = dir
	} else {
		cmd.Dir = filepath.Dir(dir)
	}
	cmd.Env = os.Environ()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// skillsPluginDir returns the repo's skills pack directory, or "" when the repo
// does not ship one. The pack is a git submodule mounted at .cursor that
// carries a .claude-plugin/plugin.json; passing --plugin-dir for a repo without
// one would be an error rather than a no-op.
func skillsPluginDir(workDir string) string {
	dir := filepath.Join(workDir, ".cursor")
	if _, err := os.Stat(filepath.Join(dir, ".claude-plugin", "plugin.json")); err != nil {
		return ""
	}
	return dir
}

// writeGnhfConfig writes ~/.gnhf/config.yml.
//
// gnhf creates this file itself on first run, but only with defaults — the
// repo's skills have to be wired in before the loop starts, and preventSleep
// means nothing in a container.
func writeGnhfConfig(cfg initConfig) error {
	dir := filepath.Join(cfg.home, ".gnhf")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	var b strings.Builder
	b.WriteString("# Written by convocate-agent-wrapper init. Edits are overwritten\n")
	b.WriteString("# on the next pod start.\n")
	b.WriteString("agent: claude\n")
	b.WriteString("preventSleep: false\n")

	if pluginDir := skillsPluginDir(cfg.workDir); pluginDir != "" {
		log.Printf("[init] Skills pack found at %s", pluginDir)
		b.WriteString("agentArgsOverride:\n")
		b.WriteString("  claude:\n")
		b.WriteString("    - --plugin-dir\n")
		fmt.Fprintf(&b, "    - %s\n", pluginDir)
	} else {
		log.Printf("[init] No skills pack in this repo — skipping --plugin-dir")
	}

	path := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	log.Printf("[init] Wrote %s", path)
	return nil
}
