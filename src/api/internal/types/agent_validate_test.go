package types

import "testing"

func TestValidateRepo(t *testing.T) {
	valid := []CreateAgentRequest{
		{},
		{Repo: "https://github.com/acme/widget.git"},
		{Repo: "https://github.com/acme/widget.git", Branch: "main"},
		{Repo: "https://ghe.example.com:8443/acme/widget", Branch: "feat/thing"},
	}
	for _, r := range valid {
		if err := r.ValidateRepo(); err != nil {
			t.Errorf("ValidateRepo(%+v) = %v, want nil", r, err)
		}
	}

	invalid := map[string]CreateAgentRequest{
		"ssh scp syntax":  {Repo: "git@github.com:acme/widget.git"},
		"ssh scheme":      {Repo: "ssh://git@github.com/acme/widget.git"},
		"file scheme":     {Repo: "file:///etc/passwd"},
		"no host":         {Repo: "https:///acme/widget"},
		"embedded creds":  {Repo: "https://u:p@github.com/acme/widget.git"},
		"flag-shaped":     {Repo: "--upload-pack=touch /tmp/pwned"},
		"branch flag":     {Repo: "https://github.com/a/b.git", Branch: "--upload-pack=x"},
		"branch spaces":   {Repo: "https://github.com/a/b.git", Branch: "a b"},
		"branch dotdot":   {Repo: "https://github.com/a/b.git", Branch: "a..b"},
		"branch wildcard": {Repo: "https://github.com/a/b.git", Branch: "a*"},
	}
	for name, r := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := r.ValidateRepo(); err == nil {
				t.Fatalf("ValidateRepo(%+v) = nil, want an error", r)
			}
		})
	}
}

func TestValidateMode(t *testing.T) {
	repo := "https://github.com/acme/widget.git"

	valid := []CreateAgentRequest{
		{},
		{Mode: AgentModeInteractive},
		{Mode: AgentModeAutonomous, Objective: "do the thing", Repo: repo},
		{Mode: AgentModeAutonomous, Objective: "x", Repo: repo,
			Limits: &AgentLimits{MaxIterations: 5, MaxTokens: 100, StopWhen: "green"}},
	}
	for _, r := range valid {
		if err := r.ValidateMode(); err != nil {
			t.Errorf("ValidateMode(%+v) = %v, want nil", r, err)
		}
	}

	invalid := map[string]CreateAgentRequest{
		// An autonomous agent with no objective would sit at a prompt looking
		// healthy and do nothing.
		"autonomous without objective": {Mode: AgentModeAutonomous, Repo: repo},
		"autonomous without repo":      {Mode: AgentModeAutonomous, Objective: "x"},
		"unknown mode":                 {Mode: "batch"},
		"wrong case":                   {Mode: "Autonomous", Objective: "x", Repo: repo},
		"negative iterations": {Mode: AgentModeAutonomous, Objective: "x", Repo: repo,
			Limits: &AgentLimits{MaxIterations: -1}},
		"negative tokens": {Mode: AgentModeAutonomous, Objective: "x", Repo: repo,
			Limits: &AgentLimits{MaxTokens: -1}},
	}
	for name, r := range invalid {
		t.Run(name, func(t *testing.T) {
			if err := r.ValidateMode(); err == nil {
				t.Fatalf("ValidateMode(%+v) = nil, want an error", r)
			}
		})
	}
}
