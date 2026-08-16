package k8s

import (
	"regexp"
	"strings"
	"testing"
)

// rfc1123 is what Kubernetes accepts for an object name.
var rfc1123 = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

func TestSlugify(t *testing.T) {
	cases := map[string]string{
		"widget":           "widget",
		"Widget":           "widget",
		"my widget":        "my-widget",
		"my  widget":       "my-widget",
		"my--widget":       "my-widget",
		"-leading":         "leading",
		"trailing-":        "trailing",
		"acme/widget":      "acme-widget",
		"café":             "caf",
		"...":              "",
		"":                 "",
		"UPPER_Case.Thing": "upper-case-thing",
	}
	for in, want := range cases {
		if got := slugify(in, 30); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSlugifyBounds(t *testing.T) {
	got := slugify(strings.Repeat("a", 200), 30)
	if len(got) > 30 {
		t.Fatalf("slug is %d characters, want <= 30", len(got))
	}
}

func TestNewPodNameIsUniqueAndValid(t *testing.T) {
	// The whole point of run-scoping: the same project twice must not collide,
	// because the name collision is what enforced one-agent-per-project.
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		name, err := newPodName("widget")
		if err != nil {
			t.Fatalf("newPodName: %v", err)
		}
		if seen[name] {
			t.Fatalf("duplicate pod name %q", name)
		}
		seen[name] = true

		if !rfc1123.MatchString(name) {
			t.Fatalf("pod name %q is not a valid K8s name", name)
		}
		// Dependent resources prefix this name; the longest is "tokens-".
		if len("tokens-")+len(name) > 63 {
			t.Fatalf("derived resource name would exceed 63 characters: %q", name)
		}
		if !strings.HasPrefix(name, "agent-widget-") {
			t.Fatalf("pod name %q does not carry the project for legibility", name)
		}
	}
}

func TestNewPodNameHandlesUnusableProjects(t *testing.T) {
	// A project that slugifies to nothing must not produce "agent--abcd1234"
	// or a name ending in a dash.
	for _, project := range []string{"", "...", "---", "语言"} {
		name, err := newPodName(project)
		if err != nil {
			t.Fatalf("newPodName(%q): %v", project, err)
		}
		if !rfc1123.MatchString(name) {
			t.Fatalf("newPodName(%q) = %q, not a valid K8s name", project, name)
		}
		if strings.Contains(name, "--") {
			t.Fatalf("newPodName(%q) = %q has an empty segment", project, name)
		}
	}
}

func TestLabelValue(t *testing.T) {
	if got := labelValue("acme/widget"); got != "acme-widget" {
		t.Errorf("labelValue = %q", got)
	}
	if got := labelValue(strings.Repeat("a", 100)); len(got) > 63 {
		t.Errorf("label value is %d characters, want <= 63", len(got))
	}
}
