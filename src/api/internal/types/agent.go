package types

import (
	"fmt"
	"net/url"
	"strings"
)

// Agent represents one run: an agent-container on a node, working a single
// objective. The ID is the run identifier and the pod name; Project is a label
// for grouping, not an identity.
type Agent struct {
	ID      string      `json:"id"`
	Project string      `json:"project"`
	NodeID  string      `json:"nodeId"`
	Status  AgentStatus `json:"status"`
	Expose  string      `json:"expose,omitempty"`
	Owner   string      `json:"owner"`
	// What this run is, for telling several runs on one repo apart.
	Mode      string `json:"mode,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Objective string `json:"objective,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
}

// AgentResources defines CPU, memory, and storage limits for an agent pod.
type AgentResources struct {
	CPURequest    string `json:"cpuRequest,omitempty"`    // e.g. "500m"
	CPULimit      string `json:"cpuLimit,omitempty"`      // e.g. "2"
	MemoryRequest string `json:"memoryRequest,omitempty"` // e.g. "512Mi"
	MemoryLimit   string `json:"memoryLimit,omitempty"`   // e.g. "2Gi"
	StorageSize   string `json:"storageSize,omitempty"`   // e.g. "2Gi"
}

// AgentMount defines a host path mount for an agent pod (admin-only).
type AgentMount struct {
	HostPath  string `json:"hostPath"`
	MountPath string `json:"mountPath"`
	ReadOnly  bool   `json:"readOnly"`
}

// AgentSecurity defines security overrides for an agent pod (admin-only).
type AgentSecurity struct {
	Capabilities     []string     `json:"capabilities,omitempty"`
	DockerAccess     bool         `json:"dockerAccess,omitempty"`
	AdditionalMounts []AgentMount `json:"additionalMounts,omitempty"`
}

// AgentNetwork defines network policy overrides for an agent pod.
type AgentNetwork struct {
	AdditionalEgress []string `json:"additionalEgress,omitempty"` // CIDR or hostname list
}

// CreateAgentRequest represents a request to create an agent-container.
type CreateAgentRequest struct {
	Project     string          `json:"project"`
	NodeID      string          `json:"nodeId"`
	Image       string          `json:"image,omitempty"`
	Command     string          `json:"command,omitempty"`
	ClaudeFlags []string        `json:"claudeFlags,omitempty"`
	Resources   *AgentResources `json:"resources,omitempty"`
	Security    *AgentSecurity  `json:"security,omitempty"` // admin-only
	Network     *AgentNetwork   `json:"network,omitempty"`
	Logging     bool            `json:"logging,omitempty"`
	ClaudeMd    string          `json:"claudeMd,omitempty"`
	// Repo and Branch are what the init container clones. Repo must be an
	// https URL: the pod authenticates with a token through a git credential
	// helper, which is an https mechanism. Branch may be empty for the
	// remote's default.
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Mode is "interactive" (default) or "autonomous". Interactive runs the
	// Claude CLI and waits for someone to type at it; autonomous runs gnhf,
	// which drives the CLI in a loop until Objective is met.
	Mode      string       `json:"mode,omitempty"`
	Objective string       `json:"objective,omitempty"`
	Limits    *AgentLimits `json:"limits,omitempty"`
}

// AgentLimits bounds an unattended run. Zero means unbounded, which gnhf
// accepts but which nobody should want on a loop nobody is watching.
type AgentLimits struct {
	MaxIterations int    `json:"maxIterations,omitempty"`
	MaxTokens     int    `json:"maxTokens,omitempty"`
	StopWhen      string `json:"stopWhen,omitempty"`
}

// Agent modes.
const (
	AgentModeInteractive = "interactive"
	AgentModeAutonomous  = "autonomous"
)

// ValidateMode checks the mode and everything autonomous mode depends on.
//
// An autonomous agent with no objective would sit at a prompt forever looking
// healthy, and one with no repo would have nothing to work on, so both are
// rejected here rather than discovered in a pod log at 3am.
func (r CreateAgentRequest) ValidateMode() error {
	switch r.Mode {
	case "", AgentModeInteractive:
		return nil
	case AgentModeAutonomous:
		if r.Objective == "" {
			return fmt.Errorf("autonomous mode requires an objective")
		}
		if r.Repo == "" {
			return fmt.Errorf("autonomous mode requires a repo to work on")
		}
		if r.Limits != nil {
			if r.Limits.MaxIterations < 0 || r.Limits.MaxTokens < 0 {
				return fmt.Errorf("limits must not be negative")
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown mode %q", r.Mode)
	}
}

// ValidateRepo checks the clone target before a pod is created, so a bad URL
// is a 400 at request time rather than an init container in CrashLoopBackOff.
//
// The agent binary re-validates in its own module before invoking git. That
// duplication is deliberate: this check is a courtesy to the caller, the one in
// the init container is the boundary that actually matters.
func (r CreateAgentRequest) ValidateRepo() error {
	if r.Repo == "" {
		return nil // no repo, no init container
	}
	if strings.HasPrefix(r.Repo, "-") {
		return fmt.Errorf("repo URL may not begin with '-'")
	}
	u, err := url.Parse(r.Repo)
	if err != nil {
		return fmt.Errorf("repo is not a URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("repo must be an https URL, got %q", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("repo URL has no host")
	}
	if u.User != nil {
		return fmt.Errorf("repo URL must not embed credentials")
	}
	if strings.HasPrefix(r.Branch, "-") {
		return fmt.Errorf("branch may not begin with '-'")
	}
	if strings.ContainsAny(r.Branch, " \t\n\\:?*[~^") || strings.Contains(r.Branch, "..") {
		return fmt.Errorf("branch %q is not a valid ref name", r.Branch)
	}
	return nil
}

// ConfigureAgentRequest represents a request to update an agent-container.
type ConfigureAgentRequest struct {
	Project     *string         `json:"project,omitempty"`
	NodeID      *string         `json:"nodeId,omitempty"`
	Expose      *string         `json:"expose,omitempty"`
	ClaudeFlags []string        `json:"claudeFlags,omitempty"`
	Resources   *AgentResources `json:"resources,omitempty"`
	Security    *AgentSecurity  `json:"security,omitempty"` // admin-only
	Network     *AgentNetwork   `json:"network,omitempty"`
	Logging     *bool           `json:"logging,omitempty"`
	ClaudeMd    *string         `json:"claudeMd,omitempty"`
}
