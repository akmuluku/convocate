package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{
		"":             ModeInteractive,
		"interactive":  ModeInteractive,
		"autonomous":   ModeAutonomous,
		"  autonomous": ModeAutonomous,
	} {
		got, err := parseMode(in)
		if err != nil {
			t.Errorf("parseMode(%q) = %v", in, err)
		}
		if got != want {
			t.Errorf("parseMode(%q) = %q, want %q", in, got, want)
		}
	}
	for _, in := range []string{"auto", "AUTONOMOUS", "batch", "-"} {
		if _, err := parseMode(in); err == nil {
			t.Errorf("parseMode(%q) = nil error, want a rejection", in)
		}
	}
}

func TestArgvInteractive(t *testing.T) {
	spec := commandSpec{mode: ModeInteractive, claudeFlags: []string{"--model", "opus"}}
	name, args := spec.argv()

	// Never a shell. The historical form was bash -c "claude " + join(flags).
	if name != "claude" {
		t.Fatalf("command = %q, want claude", name)
	}
	if len(args) != 2 || args[0] != "--model" || args[1] != "opus" {
		t.Fatalf("args = %v", args)
	}
}

// The previous implementation concatenated flags into a bash -c string, so
// anything that could set claudeFlags could run commands in a pod holding a
// subscription token. Shell metacharacters must now survive as inert argv.
func TestArgvDoesNotInterpretShellMetacharacters(t *testing.T) {
	evil := "; touch /tmp/pwned"
	spec := commandSpec{mode: ModeInteractive, claudeFlags: []string{"--model", evil}}
	_, args := spec.argv()

	if len(args) != 2 {
		t.Fatalf("flag was word-split into %v", args)
	}
	if args[1] != evil {
		t.Fatalf("args[1] = %q, want the literal string", args[1])
	}
}

func TestArgvAutonomous(t *testing.T) {
	spec := commandSpec{
		mode:          ModeAutonomous,
		objective:     "refactor the auth layer to use the new token store",
		maxIterations: 10,
		maxTokens:     5_000_000,
		stopWhen:      "tests pass",
		workDir:       t.TempDir(),
	}
	name, args := spec.argv()

	if name != "gnhf" {
		t.Fatalf("command = %q, want gnhf", name)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--push", "--max-iterations 10", "--max-tokens 5000000", "--stop-when tests pass",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %v missing %q", args, want)
		}
	}
	// The objective is prose. It must arrive as exactly one argument.
	if args[len(args)-1] != spec.objective {
		t.Fatalf("objective is not the final single argument: %v", args)
	}
}

func TestArgvAutonomousOmitsUnsetLimits(t *testing.T) {
	spec := commandSpec{mode: ModeAutonomous, objective: "do the thing", workDir: t.TempDir()}
	_, args := spec.argv()

	for _, unwanted := range []string{"--max-iterations", "--max-tokens", "--stop-when"} {
		if strings.Contains(strings.Join(args, " "), unwanted) {
			t.Errorf("args %v carry %s with no value set", args, unwanted)
		}
	}
	if args[0] != "--push" || len(args) != 2 {
		t.Fatalf("args = %v, want --push plus the objective", args)
	}
}

func TestValidateSpec(t *testing.T) {
	if err := (commandSpec{mode: ModeAutonomous}).validate(); err == nil {
		t.Fatal("autonomous with no objective should be rejected")
	}
	if err := (commandSpec{mode: ModeInteractive}).validate(); err != nil {
		t.Fatalf("interactive needs no objective: %v", err)
	}
	if err := (commandSpec{mode: ModeAutonomous, objective: "x"}).validate(); err != nil {
		t.Fatalf("autonomous with an objective: %v", err)
	}
}

// gitRepoOn creates a repository whose checked-out branch is the given name.
func gitRepoOn(t *testing.T, branch string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", branch)
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "test")
	os.WriteFile(filepath.Join(dir, "f"), []byte("x\n"), 0o644)
	run("add", ".")
	run("commit", "-qm", "init")
	return dir
}

func TestResumingDetectsRunBranch(t *testing.T) {
	if resuming(gitRepoOn(t, "main")) {
		t.Error("main should not look like a resume")
	}
	if !resuming(gitRepoOn(t, "gnhf/refactor-auth")) {
		t.Error("a gnhf/ branch should be treated as a resume")
	}
	// Not a repository at all, and no workDir: neither should panic or claim a
	// resume.
	if resuming(t.TempDir()) {
		t.Error("a non-repository should not look like a resume")
	}
	if resuming("") {
		t.Error("an empty workDir should not look like a resume")
	}
}

// A restarted pod finds its previous run on the workspace PVC. Passing the
// objective again makes gnhf ask, on a terminal that does not exist, whether to
// continue or branch — so it must not be passed.
func TestArgvAutonomousResumesWithoutPrompting(t *testing.T) {
	spec := commandSpec{
		mode:      ModeAutonomous,
		objective: "refactor the auth layer",
		workDir:   gitRepoOn(t, "gnhf/refactor-auth"),
	}
	name, args := spec.argv()
	if name != "gnhf" {
		t.Fatalf("command = %q", name)
	}
	if len(args) != 0 {
		t.Fatalf("resume should pass no arguments, got %v", args)
	}
}

func TestParseCommandSpecFromEnv(t *testing.T) {
	t.Setenv("AGENT_MODE", "autonomous")
	t.Setenv("AGENT_OBJECTIVE", "do the thing")
	t.Setenv("AGENT_MAX_ITERATIONS", "12")
	t.Setenv("AGENT_MAX_TOKENS", "900")
	t.Setenv("AGENT_STOP_WHEN", "green")
	t.Setenv("CLAUDE_FLAGS", "--model opus")

	spec := parseCommandSpec()
	if spec.mode != ModeAutonomous || spec.objective != "do the thing" ||
		spec.maxIterations != 12 || spec.maxTokens != 900 || spec.stopWhen != "green" {
		t.Fatalf("spec = %+v", spec)
	}
	if len(spec.claudeFlags) != 2 {
		t.Fatalf("claudeFlags = %v", spec.claudeFlags)
	}
}

func TestEnvIntTreatsJunkAsUnset(t *testing.T) {
	for _, v := range []string{"", "abc", "-5", "1.5"} {
		t.Setenv("SOME_LIMIT", v)
		if got := envInt("SOME_LIMIT"); got != 0 {
			t.Errorf("envInt(%q) = %d, want 0", v, got)
		}
	}
	t.Setenv("SOME_LIMIT", "42")
	if got := envInt("SOME_LIMIT"); got != 42 {
		t.Errorf("envInt = %d, want 42", got)
	}
}

func TestNewProcessRejectsInvalidSpec(t *testing.T) {
	if _, err := NewProcess(commandSpec{mode: ModeAutonomous}, t.TempDir(), NewMetrics()); err == nil {
		t.Fatal("expected autonomous with no objective to be refused")
	}
}
