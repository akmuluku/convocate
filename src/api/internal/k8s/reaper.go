// Garbage collection for agent runs.
//
// When an agent was one long-lived container per project, the number of them
// was bounded by the project list and nothing needed collecting. Run-scoped
// agents are disposable and each holds a PersistentVolumeClaim, so a week of
// nightly runs is a week of volumes nobody asked for.
//
// Two leaks, not one. A finished pod keeps its whole resource set until someone
// deletes the agent. And StopAgentPod deliberately removes only the pod, so a
// stopped run leaves its PVC, ConfigMap and token Secret behind with no pod to
// find them by — invisible to anything that lists agents.

package k8s

import (
	"context"
	"log"
	"os"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ReaperConfig bounds how long finished work sticks around.
type ReaperConfig struct {
	// TTL is how long after a run finishes its resources are kept, so there is
	// time to read the logs and pull anything off the workspace.
	TTL time.Duration
	// MaxRestarts stops a pod that is crash-looping rather than restarting
	// forever. Zero disables the check.
	MaxRestarts int32
	// Interval is how often to sweep.
	Interval time.Duration
}

// DefaultReaperConfig reads the knobs from the environment.
func DefaultReaperConfig() ReaperConfig {
	return ReaperConfig{
		TTL:         envDuration("CONVOCATE_AGENT_TTL", 24*time.Hour),
		MaxRestarts: int32(envInt("CONVOCATE_AGENT_MAX_RESTARTS", 10)),
		Interval:    envDuration("CONVOCATE_REAP_INTERVAL", 10*time.Minute),
	}
}

// reapAction is what to do with one run.
type reapAction int

const (
	reapNone reapAction = iota
	// reapDelete removes the pod and everything derived from it.
	reapDelete
	// reapStop removes only the pod, keeping the workspace for inspection.
	// A crash-looping run is a bug someone will want to look at, and its PVC
	// is collected later by the orphan rule.
	reapStop
)

// reapDecision is one planned action, with the reason for the log line.
type reapDecision struct {
	Name   string
	Action reapAction
	Reason string
}

// orphan is an agent resource set with no pod.
type orphan struct {
	Agent   string
	Created time.Time
}

// planReap decides what to collect. It is pure so the rules can be tested
// without a cluster: deleting the wrong thing here destroys a night's work.
func planReap(pods []corev1.Pod, orphans []orphan, now time.Time, cfg ReaperConfig) []reapDecision {
	var out []reapDecision

	for i := range pods {
		p := &pods[i]
		switch p.Status.Phase {
		case corev1.PodSucceeded, corev1.PodFailed:
			age := now.Sub(finishedAt(p))
			if age >= cfg.TTL {
				out = append(out, reapDecision{
					Name:   p.Name,
					Action: reapDelete,
					Reason: "finished " + age.Round(time.Minute).String() + " ago",
				})
			}
		default:
			// A running pod is doing work and is never collected on age. The
			// only reason to touch one is a restart loop that will never
			// settle, which OnFailure makes possible.
			if cfg.MaxRestarts > 0 && restartCount(p) >= cfg.MaxRestarts {
				out = append(out, reapDecision{
					Name:   p.Name,
					Action: reapStop,
					Reason: "restarted " + strconv.Itoa(int(restartCount(p))) + " times",
				})
			}
		}
	}

	for _, o := range orphans {
		if age := now.Sub(o.Created); age >= cfg.TTL {
			out = append(out, reapDecision{
				Name:   o.Agent,
				Action: reapDelete,
				Reason: "no pod for " + age.Round(time.Minute).String(),
			})
		}
	}
	return out
}

// finishedAt is when a terminal pod stopped doing anything.
//
// Falls back to the creation timestamp: a pod that failed before any container
// reported a termination time still has to age out, and treating an unknown
// finish time as "now" would keep it forever.
func finishedAt(p *corev1.Pod) time.Time {
	latest := time.Time{}
	for _, cs := range p.Status.ContainerStatuses {
		if t := cs.State.Terminated; t != nil && t.FinishedAt.Time.After(latest) {
			latest = t.FinishedAt.Time
		}
	}
	if latest.IsZero() {
		return p.CreationTimestamp.Time
	}
	return latest
}

// restartCount is the highest restart count across the pod's containers.
func restartCount(p *corev1.Pod) int32 {
	var most int32
	for _, cs := range p.Status.ContainerStatuses {
		if cs.RestartCount > most {
			most = cs.RestartCount
		}
	}
	return most
}

// findOrphans lists agent resource sets whose pod no longer exists.
//
// Keyed on the PVC because that is the expensive one and the one StopAgentPod
// leaves behind.
func findOrphans(ctx context.Context, live map[string]bool) ([]orphan, error) {
	pvcs, err := Client.CoreV1().PersistentVolumeClaims(AgentNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "convocate.io/type=agent-pvc",
	})
	if err != nil {
		return nil, err
	}
	var out []orphan
	for i := range pvcs.Items {
		pvc := &pvcs.Items[i]
		name := pvc.Labels["convocate.io/agent"]
		if name == "" || live[name] {
			continue
		}
		out = append(out, orphan{Agent: name, Created: pvc.CreationTimestamp.Time})
	}
	return out, nil
}

// ReapOnce performs a single sweep and returns what it did.
func ReapOnce(ctx context.Context, cfg ReaperConfig, now time.Time) ([]reapDecision, error) {
	pods, err := Client.CoreV1().Pods(AgentNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "convocate.io/type=agent",
	})
	if err != nil {
		return nil, err
	}

	live := make(map[string]bool, len(pods.Items))
	for i := range pods.Items {
		live[pods.Items[i].Name] = true
	}
	orphans, err := findOrphans(ctx, live)
	if err != nil {
		return nil, err
	}

	decisions := planReap(pods.Items, orphans, now, cfg)
	for _, d := range decisions {
		switch d.Action {
		case reapDelete:
			log.Printf("[reaper] deleting agent %s (%s)", d.Name, d.Reason)
			if err := DeleteAgentPod(ctx, d.Name); err != nil {
				log.Printf("[reaper] delete %s: %v", d.Name, err)
			}
		case reapStop:
			log.Printf("[reaper] stopping agent %s (%s) — workspace kept", d.Name, d.Reason)
			if err := StopAgentPod(ctx, d.Name); err != nil {
				log.Printf("[reaper] stop %s: %v", d.Name, err)
			}
		}
	}
	return decisions, nil
}

// StartReaper sweeps on an interval until the context is cancelled.
func StartReaper(ctx context.Context, cfg ReaperConfig) {
	if cfg.Interval <= 0 {
		log.Printf("[reaper] disabled")
		return
	}
	log.Printf("[reaper] sweeping every %s, TTL %s", cfg.Interval, cfg.TTL)

	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := ReapOnce(ctx, cfg, time.Now()); err != nil {
				log.Printf("[reaper] sweep failed: %v", err)
			}
		}
	}
}

// envDuration reads a Go duration, falling back rather than failing: a typo in
// an operator's environment should not stop the API from starting.
func envDuration(key string, fallback time.Duration) time.Duration {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		log.Printf("[reaper] ignoring %s=%q: %v", key, raw, err)
		return fallback
	}
	return d
}

// envInt reads a non-negative integer with the same forgiving behaviour.
func envInt(key string, fallback int) int {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		log.Printf("[reaper] ignoring %s=%q", key, raw)
		return fallback
	}
	return n
}
