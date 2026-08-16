package enroll

import "testing"

func TestValidateOwner(t *testing.T) {
	valid := []string{"alice", "a", "alice.smith", "alice-smith", "alice_smith",
		"alice@example.com", "user123"}
	for _, o := range valid {
		if err := ValidateOwner(o); err != nil {
			t.Errorf("ValidateOwner(%q) = %v, want nil", o, err)
		}
	}

	// Anything that could escape the "agents/<owner>" path segment, plus the
	// shapes an attacker would reach for first.
	invalid := []string{
		"", "..", "../admin", "alice/../bob", "alice/bob", "a/b",
		"alice bob", "alice\nbob", "alice\tbob", "*", "alice*", "+alice",
		".alice", "-alice", "alice%2f", "alice#", "alice?x=1",
	}
	for _, o := range invalid {
		if err := ValidateOwner(o); err == nil {
			t.Errorf("ValidateOwner(%q) = nil, want an error", o)
		}
	}

	long := make([]byte, 64)
	for i := range long {
		long[i] = 'a'
	}
	if err := ValidateOwner(string(long)); err == nil {
		t.Error("expected an over-length owner to be rejected")
	}
}

func TestSecretPath(t *testing.T) {
	if got := SecretPath("alice"); got != "agents/alice" {
		t.Errorf("SecretPath = %q, want agents/alice", got)
	}
}
