// Package enroll stores the long-lived tokens an autonomous agent runs on.
//
// A user enrolls once: `claude setup-token` mints an OAuth token against their
// Claude subscription, and a GitHub token lets the run push its branch. Both go
// to OpenBao at secret/agents/<owner>, from where an ExternalSecret projects
// them into the agent pod as 0400 files.
//
// Every call here acts as the caller, using the OpenBao token they already
// authenticated with. The API holds no privileged token for this and cannot
// read or write one user's tokens on behalf of another — that is enforced by
// OpenBao policy, not by this code.
package enroll

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// Field names under the KV v2 secret. oauthTokenField is what the agent's
// ExternalSecret reads to produce the Claude CLI's .oauth_token file.
const (
	oauthTokenField  = "oauth_token"
	githubTokenField = "github_token"
)

// openbaoAddr returns the OpenBao server address from env or default.
func openbaoAddr() string {
	if addr := os.Getenv("OPENBAO_ADDR"); addr != "" {
		return strings.TrimRight(addr, "/")
	}
	return "http://openbao.security.svc:8200"
}

var httpClient = &http.Client{Timeout: 10 * time.Second}

// Status reports which tokens a user has enrolled. It never carries a value.
type Status struct {
	Owner       string `json:"owner"`
	HasOAuth    bool   `json:"hasOauthToken"`
	HasGitHub   bool   `json:"hasGithubToken"`
	Version     int    `json:"version,omitempty"`
	LastUpdated string `json:"lastUpdated,omitempty"`
}

// kvRead is the KV v2 read response shape.
type kvRead struct {
	Data struct {
		Data     map[string]string `json:"data"`
		Metadata struct {
			Version   int    `json:"version"`
			CreatedAt string `json:"created_time"`
		} `json:"metadata"`
	} `json:"data"`
}

// read fetches the caller's current secret. A 404 is not an error — it is the
// ordinary "not enrolled yet" case and yields a zero version and empty map.
func read(token, owner string) (map[string]string, int, string, error) {
	url := fmt.Sprintf("%s/v1/secret/data/%s", openbaoAddr(), SecretPath(owner))
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, "", err
	}
	req.Header.Set("X-Vault-Token", token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, 0, "", fmt.Errorf("openbao read: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return map[string]string{}, 0, "", nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, 0, "", fmt.Errorf("openbao read returned %d: %s", resp.StatusCode, body)
	}

	var out kvRead
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, 0, "", fmt.Errorf("openbao read decode: %w", err)
	}
	if out.Data.Data == nil {
		out.Data.Data = map[string]string{}
	}
	return out.Data.Data, out.Data.Metadata.Version, out.Data.Metadata.CreatedAt, nil
}

// GetStatus reports what the caller has enrolled, without returning any value.
func GetStatus(token, owner string) (*Status, error) {
	if err := ValidateOwner(owner); err != nil {
		return nil, err
	}
	data, version, updated, err := read(token, owner)
	if err != nil {
		return nil, err
	}
	return &Status{
		Owner:       owner,
		HasOAuth:    data[oauthTokenField] != "",
		HasGitHub:   data[githubTokenField] != "",
		Version:     version,
		LastUpdated: updated,
	}, nil
}

// Put writes the supplied tokens, leaving any field the caller omitted intact.
//
// The write is guarded by check-and-set against the version that was read, so
// two concurrent enrollments cannot silently clobber one another — the loser
// gets a conflict rather than a lost token.
func Put(token, owner string, oauth, github string) (*Status, error) {
	if err := ValidateOwner(owner); err != nil {
		return nil, err
	}
	if oauth == "" && github == "" {
		return nil, fmt.Errorf("no tokens supplied")
	}
	if err := validateTokenValue("oauth token", oauth); err != nil {
		return nil, err
	}
	if err := validateTokenValue("github token", github); err != nil {
		return nil, err
	}

	current, version, _, err := read(token, owner)
	if err != nil {
		return nil, err
	}
	if oauth != "" {
		current[oauthTokenField] = oauth
	}
	if github != "" {
		current[githubTokenField] = github
	}

	if err := write(token, owner, current, version); err != nil {
		return nil, err
	}
	return GetStatus(token, owner)
}

// Delete removes the caller's enrolled tokens entirely.
func Delete(token, owner string) error {
	if err := ValidateOwner(owner); err != nil {
		return err
	}
	url := fmt.Sprintf("%s/v1/secret/metadata/%s", openbaoAddr(), SecretPath(owner))
	req, err := http.NewRequest(http.MethodDelete, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("openbao delete: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK &&
		resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("openbao delete returned %d: %s", resp.StatusCode, body)
	}
	return nil
}

// write stores the merged secret with a check-and-set on version.
func write(token, owner string, data map[string]string, version int) error {
	payload := map[string]any{
		"data":    data,
		"options": map[string]any{"cas": version},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	url := fmt.Sprintf("%s/v1/secret/data/%s", openbaoAddr(), SecretPath(owner))
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("openbao write: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusBadRequest {
		// KV v2 reports a failed check-and-set as 400.
		return fmt.Errorf("enrollment changed concurrently — retry")
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("openbao write returned %d: %s", resp.StatusCode, raw)
	}
	return nil
}

// validateTokenValue catches the paste errors that produce a token which looks
// stored but fails at 3am inside a pod nobody is watching. It deliberately does
// not check for a provider-specific prefix: those change, and a rejected valid
// token is worse than an accepted invalid one, which fails loudly on first use.
func validateTokenValue(label, v string) error {
	if v == "" {
		return nil
	}
	if strings.TrimSpace(v) != v {
		return fmt.Errorf("%s has leading or trailing whitespace", label)
	}
	if strings.ContainsAny(v, " \t\r\n") {
		return fmt.Errorf("%s contains whitespace", label)
	}
	if len(v) < 20 {
		return fmt.Errorf("%s is implausibly short", label)
	}
	return nil
}
