package k8s

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

// An agent is one run: one objective, one branch, disposable. It is not one
// long-lived container per project.
//
// The pod name is the run identifier, and every dependent resource derives from
// it — "pvc-", "cm-", "tls-", "tokens-". Keying that on the project was what
// enforced one-agent-per-project: the names simply collided. Keying it on a run
// is what allows several agents on one repo at once.

const (
	// podNamePrefix is prepended to every agent pod name.
	podNamePrefix = "agent-"
	// slugMaxLen bounds the human-readable half of the name. A K8s object name
	// is limited to 63 characters and dependent resources add up to 7 more, so
	// this leaves generous headroom.
	slugMaxLen = 30
	// runSuffixBytes is the random half. Four bytes is eight hex characters —
	// enough that a person launching runs all day will not see a collision, and
	// short enough to retype.
	runSuffixBytes = 4
)

// slugify reduces arbitrary text to something usable in a K8s object name:
// lowercase alphanumerics and single dashes, not starting or ending with one.
// It returns "" when nothing usable survives, which callers must handle rather
// than splicing an empty segment into a name.
func slugify(s string, max int) string {
	var b strings.Builder
	lastDash := true // suppress a leading dash
	for _, r := range strings.ToLower(s) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case !lastDash && b.Len() > 0:
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= max {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// newPodName builds the run identifier. The project half is a convenience for
// anyone reading `kubectl get pods`; the exact project is carried in a label,
// so nothing depends on the slug round-tripping.
func newPodName(project string) (string, error) {
	buf := make([]byte, runSuffixBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate run id: %w", err)
	}
	suffix := hex.EncodeToString(buf)

	if slug := slugify(project, slugMaxLen); slug != "" {
		return podNamePrefix + slug + "-" + suffix, nil
	}
	return podNamePrefix + suffix, nil
}

// labelValue makes a string safe as a K8s label value: 63 characters of
// alphanumerics, dashes, underscores and dots, starting and ending
// alphanumeric. An unusable input yields "", which is a legal label value.
func labelValue(s string) string {
	return slugify(s, 63)
}
