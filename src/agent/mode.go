// Agent modes — what the wrapper actually supervises.
//
// interactive (the default, and the historical behaviour) runs the Claude CLI
// and waits for someone to type at it through the relay.
//
// autonomous runs gnhf, which drives the Claude CLI in a loop until the
// objective is met. Nobody is attached; the point is that the laptop is shut.

package main

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// Mode selects what the wrapper supervises.
type Mode string

const (
	ModeInteractive Mode = "interactive"
	ModeAutonomous  Mode = "autonomous"
)

// parseMode resolves the AGENT_MODE value. An empty value is interactive, which
// is what every pod created before this existed will send.
func parseMode(v string) (Mode, error) {
	switch Mode(strings.TrimSpace(v)) {
	case "", ModeInteractive:
		return ModeInteractive, nil
	case ModeAutonomous:
		return ModeAutonomous, nil
	default:
		return "", fmt.Errorf("unknown agent mode %q", v)
	}
}

// commandSpec is everything needed to build the child process argument vector.
type commandSpec struct {
	mode          Mode
	claudeFlags   []string
	objective     string
	maxIterations int
	maxTokens     int
	stopWhen      string
	workDir       string
}

// validate rejects a spec that would start a process guaranteed to fail.
func (s commandSpec) validate() error {
	if s.mode == ModeAutonomous && s.objective == "" {
		return fmt.Errorf("autonomous mode requires an objective")
	}
	return nil
}

// argv builds the command to run.
//
// Nothing goes through a shell. The previous implementation concatenated flags
// into `bash -c "claude ..."`, which made any caller who could set CLAUDE_FLAGS
// able to run arbitrary commands in a pod holding a subscription token. Flags
// are already a []string by the time they reach here, so passing them straight
// to exec is both safer and simpler.
func (s commandSpec) argv() (string, []string) {
	if s.mode == ModeAutonomous {
		return "gnhf", s.gnhfArgs()
	}
	return "claude", append([]string(nil), s.claudeFlags...)
}

// gnhfArgs assembles the loop invocation.
func (s commandSpec) gnhfArgs() []string {
	// A pod that restarts finds its previous run on the workspace PVC. Passing
	// the objective again would make gnhf ask — on a terminal that does not
	// exist — whether to continue or branch. Bare gnhf resumes instead.
	if resuming(s.workDir) {
		return []string{}
	}

	args := []string{"--push"}
	if s.maxIterations > 0 {
		args = append(args, "--max-iterations", strconv.Itoa(s.maxIterations))
	}
	if s.maxTokens > 0 {
		args = append(args, "--max-tokens", strconv.Itoa(s.maxTokens))
	}
	if s.stopWhen != "" {
		args = append(args, "--stop-when", s.stopWhen)
	}
	// The objective is a single argument. It is user prose and will contain
	// spaces and quotes; it must never be word-split.
	return append(args, s.objective)
}

// resuming reports whether the workspace is already on a gnhf run branch.
func resuming(workDir string) bool {
	if workDir == "" {
		return false
	}
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = workDir
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(string(out)), "gnhf/")
}
