package k8s

import (
	"context"
	"fmt"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

var reapNow = time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC)

func testReaperConfig() ReaperConfig {
	return ReaperConfig{TTL: 24 * time.Hour, MaxRestarts: 10, Interval: time.Minute}
}

// agentPod builds a pod in the given phase, finished the given duration ago.
func agentPod(name string, phase corev1.PodPhase, finishedAgo time.Duration, restarts int32) corev1.Pod {
	p := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         AgentNamespace,
			Labels:            map[string]string{"convocate.io/type": "agent"},
			CreationTimestamp: metav1.NewTime(reapNow.Add(-finishedAgo)),
		},
		Status: corev1.PodStatus{Phase: phase},
	}
	cs := corev1.ContainerStatus{Name: "agent", RestartCount: restarts}
	if phase == corev1.PodSucceeded || phase == corev1.PodFailed {
		cs.State.Terminated = &corev1.ContainerStateTerminated{
			FinishedAt: metav1.NewTime(reapNow.Add(-finishedAgo)),
		}
	}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{cs}
	return p
}

func decisionFor(decisions []reapDecision, name string) *reapDecision {
	for i := range decisions {
		if decisions[i].Name == name {
			return &decisions[i]
		}
	}
	return nil
}

// A running agent is doing work. Nothing about its age may collect it — that
// would delete the run the user is waiting on.
func TestPlanReapNeverCollectsRunningWork(t *testing.T) {
	pods := []corev1.Pod{
		agentPod("agent-old-running", corev1.PodRunning, 30*24*time.Hour, 0),
		agentPod("agent-pending", corev1.PodPending, 30*24*time.Hour, 0),
	}
	got := planReap(pods, nil, reapNow, testReaperConfig())
	if len(got) != 0 {
		t.Fatalf("running work was scheduled for collection: %+v", got)
	}
}

func TestPlanReapCollectsFinishedRunsPastTTL(t *testing.T) {
	pods := []corev1.Pod{
		agentPod("agent-done-old", corev1.PodSucceeded, 48*time.Hour, 0),
		agentPod("agent-failed-old", corev1.PodFailed, 25*time.Hour, 0),
		// Inside the TTL: there is still time to read the logs and pull work
		// off the workspace.
		agentPod("agent-done-recent", corev1.PodSucceeded, time.Hour, 0),
	}
	got := planReap(pods, nil, reapNow, testReaperConfig())

	for _, name := range []string{"agent-done-old", "agent-failed-old"} {
		d := decisionFor(got, name)
		if d == nil || d.Action != reapDelete {
			t.Errorf("%s was not collected: %+v", name, d)
		}
	}
	if d := decisionFor(got, "agent-done-recent"); d != nil {
		t.Errorf("a run that finished an hour ago was collected: %+v", d)
	}
}

// Exactly at the TTL counts as expired, so a sweep interval cannot let a run
// sit forever by always arriving a moment early.
func TestPlanReapBoundaryIsInclusive(t *testing.T) {
	pods := []corev1.Pod{agentPod("agent-exact", corev1.PodSucceeded, 24*time.Hour, 0)}
	if got := planReap(pods, nil, reapNow, testReaperConfig()); len(got) != 1 {
		t.Fatalf("a run exactly at the TTL was not collected: %+v", got)
	}
}

// A pod that failed before any container reported a finish time still has to
// age out. Treating an unknown finish time as "now" would keep it forever.
func TestPlanReapFallsBackToCreationTime(t *testing.T) {
	p := agentPod("agent-no-finish", corev1.PodFailed, 48*time.Hour, 0)
	p.Status.ContainerStatuses = nil
	if got := planReap([]corev1.Pod{p}, nil, reapNow, testReaperConfig()); len(got) != 1 {
		t.Fatalf("a pod with no termination time was never collected: %+v", got)
	}
}

// OnFailure makes an unbounded restart loop possible. Stop it — but keep the
// workspace, because a crash loop is a bug somebody will want to look at.
func TestPlanReapStopsCrashLoops(t *testing.T) {
	pods := []corev1.Pod{
		agentPod("agent-looping", corev1.PodRunning, time.Hour, 12),
		agentPod("agent-restarted-a-bit", corev1.PodRunning, time.Hour, 3),
	}
	got := planReap(pods, nil, reapNow, testReaperConfig())

	d := decisionFor(got, "agent-looping")
	if d == nil || d.Action != reapStop {
		t.Fatalf("crash loop not stopped: %+v", d)
	}
	if d := decisionFor(got, "agent-restarted-a-bit"); d != nil {
		t.Fatalf("a few restarts is not a crash loop: %+v", d)
	}
}

func TestPlanReapCrashLoopCheckCanBeDisabled(t *testing.T) {
	cfg := testReaperConfig()
	cfg.MaxRestarts = 0
	pods := []corev1.Pod{agentPod("agent-looping", corev1.PodRunning, time.Hour, 500)}
	if got := planReap(pods, nil, reapNow, cfg); len(got) != 0 {
		t.Fatalf("MaxRestarts=0 should disable the check: %+v", got)
	}
}

// StopAgentPod removes only the pod, so a stopped run leaves a PVC with
// nothing pointing at it. That is invisible to anything that lists agents and
// is the leak most likely to go unnoticed.
func TestPlanReapCollectsOrphanedVolumes(t *testing.T) {
	orphans := []orphan{
		{Agent: "agent-stopped-long-ago", Created: reapNow.Add(-48 * time.Hour)},
		{Agent: "agent-stopped-recently", Created: reapNow.Add(-time.Hour)},
	}
	got := planReap(nil, orphans, reapNow, testReaperConfig())

	d := decisionFor(got, "agent-stopped-long-ago")
	if d == nil || d.Action != reapDelete {
		t.Fatalf("orphaned volume not collected: %+v", d)
	}
	if d := decisionFor(got, "agent-stopped-recently"); d != nil {
		t.Fatalf("a recently stopped run was collected: %+v", d)
	}
}

func TestFinishedAtPrefersTheLatestContainer(t *testing.T) {
	p := agentPod("agent-x", corev1.PodFailed, time.Hour, 0)
	p.Status.ContainerStatuses = []corev1.ContainerStatus{
		{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			FinishedAt: metav1.NewTime(reapNow.Add(-5 * time.Hour)),
		}}},
		{State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			FinishedAt: metav1.NewTime(reapNow.Add(-2 * time.Hour)),
		}}},
	}
	if got := finishedAt(&p); !got.Equal(reapNow.Add(-2 * time.Hour)) {
		t.Fatalf("finishedAt = %v, want the latest container", got)
	}
}

// The whole point is that the volume goes too. Reaping only the pod would
// leave exactly the leak this exists to close.
func TestReapOnceRemovesTheWholeResourceSet(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	pod := agentPod("agent-done", corev1.PodSucceeded, 48*time.Hour, 0)
	cs.CoreV1().Pods(AgentNamespace).Create(ctx, &pod, metav1.CreateOptions{})
	if err := CreateAgentPVC(ctx, "agent-done", "1Gi"); err != nil {
		t.Fatal(err)
	}
	if err := CreateAgentConfigMap(ctx, "agent-done", ""); err != nil {
		t.Fatal(err)
	}

	if _, err := ReapOnce(ctx, testReaperConfig(), reapNow); err != nil {
		t.Fatalf("ReapOnce: %v", err)
	}

	if _, err := cs.CoreV1().Pods(AgentNamespace).Get(ctx, "agent-done", metav1.GetOptions{}); err == nil {
		t.Error("pod survived collection")
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims(AgentNamespace).
		Get(ctx, "pvc-agent-done", metav1.GetOptions{}); err == nil {
		t.Error("PVC survived collection — the leak is still open")
	}
	if _, err := cs.CoreV1().ConfigMaps(AgentNamespace).
		Get(ctx, "cm-agent-done", metav1.GetOptions{}); err == nil {
		t.Error("ConfigMap survived collection")
	}
}

func TestReapOnceFindsOrphanedVolumes(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	// A stopped run: PVC present, no pod.
	if err := CreateAgentPVC(ctx, "agent-stopped", "1Gi"); err != nil {
		t.Fatal(err)
	}
	pvc, _ := cs.CoreV1().PersistentVolumeClaims(AgentNamespace).
		Get(ctx, "pvc-agent-stopped", metav1.GetOptions{})
	pvc.CreationTimestamp = metav1.NewTime(reapNow.Add(-48 * time.Hour))
	cs.CoreV1().PersistentVolumeClaims(AgentNamespace).Update(ctx, pvc, metav1.UpdateOptions{})

	decisions, err := ReapOnce(ctx, testReaperConfig(), reapNow)
	if err != nil {
		t.Fatalf("ReapOnce: %v", err)
	}
	if d := decisionFor(decisions, "agent-stopped"); d == nil || d.Action != reapDelete {
		t.Fatalf("orphan not collected: %+v", decisions)
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims(AgentNamespace).
		Get(ctx, "pvc-agent-stopped", metav1.GetOptions{}); err == nil {
		t.Error("orphaned PVC survived collection")
	}
}

// A PVC whose pod is alive is not an orphan, however old it is.
func TestFindOrphansIgnoresLiveAgents(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})
	CreateAgentPVC(ctx, "agent-live", "1Gi")

	got, err := findOrphans(ctx, map[string]bool{"agent-live": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("a live agent's volume was called an orphan: %+v", got)
	}
}

func TestReapOnceSurfacesListErrors(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	cs.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("api unavailable")
	})
	if _, err := ReapOnce(ctx, testReaperConfig(), reapNow); err == nil {
		t.Fatal("expected a list failure to surface")
	}

	cs2 := fake.NewSimpleClientset()
	Client = cs2
	cs2.PrependReactor("list", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("api unavailable")
	})
	if _, err := ReapOnce(ctx, testReaperConfig(), reapNow); err == nil {
		t.Fatal("expected a PVC list failure to surface")
	}
}

func TestStartReaperStopsWithContext(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		StartReaper(ctx, ReaperConfig{TTL: time.Hour, Interval: time.Millisecond})
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("reaper did not stop when the context was cancelled")
	}
}

func TestStartReaperDisabled(t *testing.T) {
	done := make(chan struct{})
	go func() {
		StartReaper(context.Background(), ReaperConfig{Interval: 0})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a zero interval should disable the reaper, not spin")
	}
}

func TestReaperConfigFromEnv(t *testing.T) {
	t.Setenv("CONVOCATE_AGENT_TTL", "72h")
	t.Setenv("CONVOCATE_AGENT_MAX_RESTARTS", "3")
	t.Setenv("CONVOCATE_REAP_INTERVAL", "30s")

	cfg := DefaultReaperConfig()
	if cfg.TTL != 72*time.Hour || cfg.MaxRestarts != 3 || cfg.Interval != 30*time.Second {
		t.Fatalf("cfg = %+v", cfg)
	}
}

// A typo in an operator's environment must not stop the API from starting, and
// must not silently mean "collect everything immediately".
func TestReaperConfigIgnoresJunk(t *testing.T) {
	t.Setenv("CONVOCATE_AGENT_TTL", "not-a-duration")
	t.Setenv("CONVOCATE_AGENT_MAX_RESTARTS", "-4")
	t.Setenv("CONVOCATE_REAP_INTERVAL", "")

	cfg := DefaultReaperConfig()
	if cfg.TTL != 24*time.Hour {
		t.Errorf("TTL = %v, want the default", cfg.TTL)
	}
	if cfg.MaxRestarts != 10 {
		t.Errorf("MaxRestarts = %d, want the default", cfg.MaxRestarts)
	}
	if cfg.Interval != 10*time.Minute {
		t.Errorf("Interval = %v, want the default", cfg.Interval)
	}
}

// A resource that refuses to delete must not stop the sweep: one stuck run
// should not keep every other run's volume alive.
func TestReapOnceContinuesPastDeleteFailures(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	stuck := agentPod("agent-stuck", corev1.PodSucceeded, 48*time.Hour, 0)
	looping := agentPod("agent-looping", corev1.PodRunning, time.Hour, 50)
	cs.CoreV1().Pods(AgentNamespace).Create(ctx, &stuck, metav1.CreateOptions{})
	cs.CoreV1().Pods(AgentNamespace).Create(ctx, &looping, metav1.CreateOptions{})

	cs.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("still terminating")
	})

	decisions, err := ReapOnce(ctx, testReaperConfig(), reapNow)
	if err != nil {
		t.Fatalf("ReapOnce should not fail on a stuck resource: %v", err)
	}
	if len(decisions) != 2 {
		t.Fatalf("expected both runs to be planned, got %+v", decisions)
	}
}

func TestEnvIntRejectsJunk(t *testing.T) {
	t.Setenv("SOME_COUNT", "not-a-number")
	if got := envInt("SOME_COUNT", 7); got != 7 {
		t.Errorf("envInt = %d, want the fallback", got)
	}
	t.Setenv("SOME_COUNT", "3")
	if got := envInt("SOME_COUNT", 7); got != 3 {
		t.Errorf("envInt = %d, want 3", got)
	}
}
