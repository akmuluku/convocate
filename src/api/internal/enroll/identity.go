package enroll

import (
	"fmt"
	"regexp"
)

// ownerPattern is what may appear in an OpenBao secret path segment.
//
// This is a security boundary, not tidiness. The owner comes from the OpenBao
// entity name and is interpolated into "agents/<owner>" — both here and in the
// ExternalSecret the agent pod is built from. An entity named "../admin" would
// otherwise read or overwrite somebody else's secret.
var ownerPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._@-]{0,62}$`)

// ValidateOwner rejects an identity that cannot safely be used as a secret path
// segment. Callers must check this before building any OpenBao path.
func ValidateOwner(owner string) error {
	if owner == "" {
		return fmt.Errorf("empty owner")
	}
	if !ownerPattern.MatchString(owner) {
		return fmt.Errorf("owner %q is not a valid secret path segment", owner)
	}
	return nil
}

// SecretPath is the KV v2 data path holding one user's agent tokens.
func SecretPath(owner string) string {
	return "agents/" + owner
}
