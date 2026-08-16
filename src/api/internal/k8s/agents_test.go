package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	fakedynamic "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/asymmetric-effort/convocate/internal/types"
)

func TestAgentNamespaceValue(t *testing.T) {
	if AgentNamespace != "convocate-agents" {
		t.Fatalf("expected namespace convocate-agents, got %s", AgentNamespace)
	}
}

func TestEnsureAgentNamespace_AlreadyExists(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	err := EnsureAgentNamespace(ctx)
	if err != nil {
		t.Fatalf("EnsureAgentNamespace (exists): %v", err)
	}
}

func TestEnsureAgentNamespace_Creates(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	err := EnsureAgentNamespace(ctx)
	if err != nil {
		t.Fatalf("EnsureAgentNamespace (create): %v", err)
	}

	_, err = cs.CoreV1().Namespaces().Get(ctx, AgentNamespace, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("namespace not created: %v", err)
	}
}

func TestListAgentPods(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "agent-proj1",
			Namespace: AgentNamespace,
			Labels: map[string]string{
				"convocate.io/type":    "agent",
				"convocate.io/project": "proj1",
				"convocate.io/owner":   "testuser",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "agent", Image: "test"}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
	cs.CoreV1().Pods(AgentNamespace).Create(ctx, pod, metav1.CreateOptions{})

	agents, err := ListAgentPods(ctx)
	if err != nil {
		t.Fatalf("ListAgentPods: %v", err)
	}
	if len(agents) < 1 {
		t.Fatal("expected at least 1 agent")
	}
}

func TestGetAgentPod(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "agent-proj2",
			Namespace: AgentNamespace,
			Labels:    map[string]string{"convocate.io/project": "proj2"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "agent", Image: "test"}},
		},
	}
	cs.CoreV1().Pods(AgentNamespace).Create(ctx, pod, metav1.CreateOptions{})

	agent, err := GetAgentPod(ctx, "agent-proj2")
	if err != nil {
		t.Fatalf("GetAgentPod: %v", err)
	}
	if agent.ID != "agent-proj2" {
		t.Fatalf("expected ID agent-proj2, got %s", agent.ID)
	}
}

func TestGetAgentPod_NotFound(t *testing.T) {
	Client = fake.NewSimpleClientset()
	ctx := context.Background()

	_, err := GetAgentPod(ctx, "nonexistent")
	if err == nil {
		t.Fatal("expected error for nonexistent agent pod")
	}
}

func TestCreateAgentPVC(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	err := CreateAgentPVC(ctx, "test-pod", "5Gi")
	if err != nil {
		t.Fatalf("CreateAgentPVC: %v", err)
	}

	pvc, err := cs.CoreV1().PersistentVolumeClaims(AgentNamespace).Get(ctx, "pvc-test-pod", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("PVC not created: %v", err)
	}
	if pvc.Labels["convocate.io/type"] != "agent-pvc" {
		t.Fatal("expected agent-pvc label")
	}
}

func TestCreateAgentPVC_DefaultStorage(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	err := CreateAgentPVC(ctx, "test-pod-def", "")
	if err != nil {
		t.Fatalf("CreateAgentPVC with default: %v", err)
	}
}

func TestCreateAgentConfigMap(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	err := CreateAgentConfigMap(ctx, "test-pod", "# Custom CLAUDE.md")
	if err != nil {
		t.Fatalf("CreateAgentConfigMap: %v", err)
	}

	cm, err := cs.CoreV1().ConfigMaps(AgentNamespace).Get(ctx, "cm-test-pod", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("ConfigMap not created: %v", err)
	}
	if cm.Data["CLAUDE.md"] != "# Custom CLAUDE.md" {
		t.Fatal("expected custom CLAUDE.md content")
	}
}

func TestCreateAgentConfigMap_Default(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	err := CreateAgentConfigMap(ctx, "test-pod-def", "")
	if err != nil {
		t.Fatalf("CreateAgentConfigMap with default: %v", err)
	}

	cm, _ := cs.CoreV1().ConfigMaps(AgentNamespace).Get(ctx, "cm-test-pod-def", metav1.GetOptions{})
	if cm.Data["CLAUDE.md"] != defaultClaudeMd {
		t.Fatal("expected default CLAUDE.md content")
	}
}

func TestUpdateAgentConfigMap(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	CreateAgentConfigMap(ctx, "test-pod", "original")

	err := UpdateAgentConfigMap(ctx, "test-pod", "updated content")
	if err != nil {
		t.Fatalf("UpdateAgentConfigMap: %v", err)
	}

	cm, _ := cs.CoreV1().ConfigMaps(AgentNamespace).Get(ctx, "cm-test-pod", metav1.GetOptions{})
	if cm.Data["CLAUDE.md"] != "updated content" {
		t.Fatal("expected updated content")
	}
}

func TestUpdateAgentConfigMap_NotFound(t *testing.T) {
	Client = fake.NewSimpleClientset()
	ctx := context.Background()

	err := UpdateAgentConfigMap(ctx, "nonexistent", "content")
	if err == nil {
		t.Fatal("expected error for nonexistent configmap")
	}
}

func TestCreateAgentExternalSecret(t *testing.T) {
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	if err := CreateAgentExternalSecret(ctx, "test-pod", "alice"); err != nil {
		t.Fatalf("CreateAgentExternalSecret: %v", err)
	}

	got, err := DynClient.Resource(externalSecretGVR()).Namespace(AgentNamespace).
		Get(ctx, "tokens-test-pod", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("ExternalSecret not created: %v", err)
	}

	// The OpenBao path is what scopes a token to one person. If this stops
	// being keyed by the caller's SAML identity, every agent reads every
	// user's subscription token.
	data, _, err := unstructured.NestedSlice(got.Object, "spec", "data")
	if err != nil || len(data) != 2 {
		t.Fatalf("expected 2 spec.data entries, got %d (%v)", len(data), err)
	}
	for _, entry := range data {
		ref := entry.(map[string]interface{})["remoteRef"].(map[string]interface{})
		if ref["key"] != "agents/alice" {
			t.Fatalf("expected remoteRef.key agents/alice, got %v", ref["key"])
		}
	}
}

func TestCreateAgentExternalSecret_NoOwner(t *testing.T) {
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()

	// An empty owner would resolve to the OpenBao path "agents/", which is not
	// anyone's. Refuse rather than project a secret nobody owns.
	if err := CreateAgentExternalSecret(context.Background(), "test-pod", ""); err == nil {
		t.Fatal("expected an error for an empty owner")
	}
}

func TestCreateAgentExternalSecret_NoDynClient(t *testing.T) {
	DynClient = nil
	if err := CreateAgentExternalSecret(context.Background(), "test-pod", "alice"); err != nil {
		t.Fatalf("expected a no-op without a dynamic client, got %v", err)
	}
}

func TestCreateAgentPod(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project:     "myproject",
		NodeID:      "worker-1",
		ClaudeFlags: []string{"--model", "opus"},
		Logging:     true,
	}

	created, err := CreateAgentPod(ctx, req, "admin")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}
	agent := created
	if agent == nil {
		t.Fatal("expected non-nil agent")
	}
	if agent.Project != "myproject" {
		t.Fatalf("expected project myproject, got %s", agent.Project)
	}

	pod, err := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("pod not created: %v", err)
	}
	if pod.Spec.NodeSelector["kubernetes.io/hostname"] != "worker-1" {
		t.Fatal("expected node selector for worker-1")
	}
	if pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Fatal("expected RestartPolicyNever")
	}
}

func TestCreateAgentPod_DefaultImage(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{Project: "proj-default"}
	created, err := CreateAgentPod(ctx, req, "user1")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}
	agent := created

	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	if pod.Spec.Containers[0].Image != defaultAgentImage {
		t.Fatalf("expected default image %s, got %s", defaultAgentImage, pod.Spec.Containers[0].Image)
	}
	if agent.Owner != "user1" {
		t.Fatalf("expected owner user1, got %s", agent.Owner)
	}
}

func TestCreateAgentPod_CustomImage(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project: "proj-custom",
		Image:   "custom-image:v1",
	}
	created, err := CreateAgentPod(ctx, req, "user1")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	if pod.Spec.Containers[0].Image != "custom-image:v1" {
		t.Fatalf("expected custom-image:v1, got %s", pod.Spec.Containers[0].Image)
	}
}

func TestCreateAgentPod_WithResources(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project: "proj-res",
		Resources: &types.AgentResources{
			CPURequest:    "1",
			CPULimit:      "4",
			MemoryRequest: "1Gi",
			MemoryLimit:   "4Gi",
			StorageSize:   "10Gi",
		},
	}
	_, err := CreateAgentPod(ctx, req, "user1")
	if err != nil {
		t.Fatalf("CreateAgentPod with resources: %v", err)
	}
}

func TestCreateAgentPod_WithSecurity(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project: "proj-sec",
		Security: &types.AgentSecurity{
			Capabilities: []string{"NET_ADMIN"},
			DockerAccess: true,
			AdditionalMounts: []types.AgentMount{
				{HostPath: "/data", MountPath: "/mnt/data", ReadOnly: true},
			},
		},
	}
	created, err := CreateAgentPod(ctx, req, "admin")
	if err != nil {
		t.Fatalf("CreateAgentPod with security: %v", err)
	}

	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	foundDocker := false
	for _, v := range pod.Spec.Volumes {
		if v.Name == "docker-sock" {
			foundDocker = true
		}
	}
	if !foundDocker {
		t.Fatal("expected docker-sock volume with DockerAccess=true")
	}
}

func TestCreateAgentPod_NoTokenInEnv(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	created, err := CreateAgentPod(ctx, types.CreateAgentRequest{Project: "proj-key"}, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	c := pod.Spec.Containers[0]

	// Hard rule: tokens live in files, never in environment variables. Nothing
	// on this container may carry a secret value or a reference to one.
	for _, e := range c.Env {
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
			t.Fatalf("env %s pulls from a Secret", e.Name)
		}
		switch e.Name {
		case "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
			"GITHUB_TOKEN", "GH_TOKEN":
			t.Fatalf("token env var %s must not be set", e.Name)
		}
	}

	// The git credential helper is allowed in env precisely because it carries
	// a path and not a value.
	var helper string
	for _, e := range c.Env {
		if e.Name == "GIT_CONFIG_VALUE_0" {
			helper = e.Value
		}
	}
	if !strings.Contains(helper, agentTokenDir+"/github_token") {
		t.Fatalf("git credential helper does not read the projected token: %q", helper)
	}

	// Both projections must be mode 0400 and read-only.
	seen := map[string]bool{}
	for _, v := range pod.Spec.Volumes {
		if v.Secret == nil || v.Secret.SecretName != "tokens-"+created.ID {
			continue
		}
		seen[v.Name] = true
		if v.Secret.DefaultMode == nil || *v.Secret.DefaultMode != 0400 {
			t.Fatalf("volume %s is not mode 0400", v.Name)
		}
	}
	for _, name := range []string{"claude-auth", "tokens"} {
		if !seen[name] {
			t.Fatalf("expected a %s volume backed by the token Secret", name)
		}
	}
	for _, m := range c.VolumeMounts {
		if (m.Name == "claude-auth" || m.Name == "tokens") && !m.ReadOnly {
			t.Fatalf("mount %s must be read-only", m.Name)
		}
		if m.Name == "claude-auth" && m.MountPath != agentAuthDir {
			t.Fatalf("claude-auth must mount at the CLI's compiled-in path, got %s", m.MountPath)
		}
	}
}

func TestCreateAgentPod_NoNodeSelector(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{Project: "proj-nonode"}
	created, err := CreateAgentPod(ctx, req, "user1")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	if pod.Spec.NodeSelector != nil {
		t.Fatal("expected no node selector when NodeID is empty")
	}
}

func TestDeleteAgentPod(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-del", Namespace: AgentNamespace},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "test"}}},
	}
	cs.CoreV1().Pods(AgentNamespace).Create(ctx, pod, metav1.CreateOptions{})

	err := DeleteAgentPod(ctx, "agent-del")
	if err != nil {
		t.Fatalf("DeleteAgentPod: %v", err)
	}

	_, err = cs.CoreV1().Pods(AgentNamespace).Get(ctx, "agent-del", metav1.GetOptions{})
	if err == nil {
		t.Fatal("expected pod to be deleted")
	}
}

func TestStopAgentPod(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-stop", Namespace: AgentNamespace},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "test"}}},
	}
	cs.CoreV1().Pods(AgentNamespace).Create(ctx, pod, metav1.CreateOptions{})

	err := StopAgentPod(ctx, "agent-stop")
	if err != nil {
		t.Fatalf("StopAgentPod: %v", err)
	}
}

func TestGetOpts(t *testing.T) {
	opts := GetOpts()
	if opts.ResourceVersion != "" {
		t.Fatal("expected empty resource version in default GetOptions")
	}
}

func TestValueOr(t *testing.T) {
	v := valueOr(nil, func(r *types.AgentResources) string { return r.CPURequest }, "default")
	if v != "default" {
		t.Fatalf("expected default, got %s", v)
	}

	r := &types.AgentResources{}
	v = valueOr(r, func(r *types.AgentResources) string { return r.CPURequest }, "default")
	if v != "default" {
		t.Fatalf("expected default for empty field, got %s", v)
	}

	r = &types.AgentResources{CPURequest: "1"}
	v = valueOr(r, func(r *types.AgentResources) string { return r.CPURequest }, "default")
	if v != "1" {
		t.Fatalf("expected 1, got %s", v)
	}
}

func TestBoolPtr(t *testing.T) {
	p := boolPtr(true)
	if p == nil || !*p {
		t.Fatal("expected *true")
	}
	p = boolPtr(false)
	if p == nil || *p {
		t.Fatal("expected *false")
	}
}

func TestIntstr8443(t *testing.T) {
	v := intstr8443()
	if v.IntValue() != 8443 {
		t.Fatalf("expected 8443, got %d", v.IntValue())
	}
}

func TestCreateAgentCertificate_NilDynClient(t *testing.T) {
	DynClient = nil
	ctx := context.Background()

	err := CreateAgentCertificate(ctx, "test-pod")
	if err != nil {
		t.Fatalf("expected nil error with nil DynClient, got %v", err)
	}
}

func TestListAgentPods_Error(t *testing.T) {
	// Use a clientset where the namespace doesn't exist — fake client
	// doesn't actually error on missing namespace for List, so we test
	// that we get an empty list gracefully.
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	agents, err := ListAgentPods(ctx)
	if err != nil {
		t.Fatalf("ListAgentPods: %v", err)
	}
	if len(agents) != 0 {
		t.Fatalf("expected 0 agents, got %d", len(agents))
	}
}

func TestDeleteAgentPod_WithDynClient(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	// Set DynClient to a fake dynamic client
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "agent-dyn", Namespace: AgentNamespace},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "agent", Image: "test"}}},
	}
	cs.CoreV1().Pods(AgentNamespace).Create(ctx, pod, metav1.CreateOptions{})

	// DeleteAgentPod logs warnings for missing associated resources but still succeeds
	err := DeleteAgentPod(ctx, "agent-dyn")
	if err != nil {
		t.Fatalf("DeleteAgentPod: %v", err)
	}
}

func TestDeleteAgentPod_NotFound(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	// Deleting a nonexistent pod — err is returned from the pod delete
	err := DeleteAgentPod(ctx, "nonexistent-pod")
	// The function returns the pod delete error even though it continues cleanup
	if err == nil {
		t.Fatal("expected error for nonexistent pod")
	}
}

func TestCreateAgentPod_ClaudeMdDefault(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project: "proj-claudemd",
		// ClaudeMd empty — should use default
	}
	created, err := CreateAgentPod(ctx, req, "user1")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	cm, _ := cs.CoreV1().ConfigMaps(AgentNamespace).Get(ctx, "cm-"+created.ID, metav1.GetOptions{})
	if cm.Data["CLAUDE.md"] != defaultClaudeMd {
		t.Fatal("expected default CLAUDE.md content")
	}
}

func TestCreateAgentCertificate_WithDynClient(t *testing.T) {
	// Test with a fake dynamic client
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	// This will attempt to create a Certificate resource
	// The fake dynamic client won't error on creation
	err := CreateAgentCertificate(ctx, "test-cert-pod")
	if err != nil {
		t.Fatalf("CreateAgentCertificate with DynClient: %v", err)
	}
}

func TestCreateAgentPVC_AlreadyExists(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	// Create twice — second should not error
	err := CreateAgentPVC(ctx, "dup-pod", "1Gi")
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	err = CreateAgentPVC(ctx, "dup-pod", "1Gi")
	if err != nil {
		t.Fatalf("second create should not error: %v", err)
	}
}

func TestCreateAgentConfigMap_AlreadyExists(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	err := CreateAgentConfigMap(ctx, "dup-pod", "content")
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	err = CreateAgentConfigMap(ctx, "dup-pod", "content2")
	if err != nil {
		t.Fatalf("second create should not error: %v", err)
	}
}

func TestCreateAgentExternalSecret_AlreadyExists(t *testing.T) {
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	if err := CreateAgentExternalSecret(ctx, "dup-pod", "alice"); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if err := CreateAgentExternalSecret(ctx, "dup-pod", "alice"); err != nil {
		t.Fatalf("second create should not error: %v", err)
	}
}

func TestListAgentPods_ListError(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	cs.PrependReactor("list", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("api server unavailable")
	})

	_, err := ListAgentPods(ctx)
	if err == nil {
		t.Fatal("expected error from ListAgentPods")
	}
}

func TestCreateAgentPVC_NonExistsError(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	cs.PrependReactor("create", "persistentvolumeclaims", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("storage class not found")
	})

	err := CreateAgentPVC(ctx, "test-pod", "5Gi")
	if err == nil {
		t.Fatal("expected error from CreateAgentPVC")
	}
}

func TestCreateAgentConfigMap_NonExistsError(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	cs.PrependReactor("create", "configmaps", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("forbidden")
	})

	err := CreateAgentConfigMap(ctx, "test-pod", "content")
	if err == nil {
		t.Fatal("expected error from CreateAgentConfigMap")
	}
}

func TestCreateAgentExternalSecret_CreateError(t *testing.T) {
	dc := fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	dc.PrependReactor("create", "externalsecrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("quota exceeded")
	})
	DynClient = dc
	defer func() { DynClient = nil }()

	if err := CreateAgentExternalSecret(context.Background(), "test-pod", "alice"); err == nil {
		t.Fatal("expected error from CreateAgentExternalSecret")
	}
}

func TestCreateAgentPod_PVCError(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	cs.PrependReactor("create", "persistentvolumeclaims", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("storage error")
	})

	req := types.CreateAgentRequest{Project: "proj-fail-pvc"}
	_, err := CreateAgentPod(ctx, req, "user1")
	if err == nil {
		t.Fatal("expected error from CreateAgentPod when PVC fails")
	}
}

func TestCreateAgentPod_ConfigMapError(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	cs.PrependReactor("create", "configmaps", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("configmap error")
	})

	req := types.CreateAgentRequest{Project: "proj-fail-cm"}
	_, err := CreateAgentPod(ctx, req, "user1")
	if err == nil {
		t.Fatal("expected error from CreateAgentPod when ConfigMap fails")
	}
}

func TestCreateAgentPod_SecretError(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	cs.PrependReactor("create", "persistentvolumeclaims", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("quota exceeded")
	})

	req := types.CreateAgentRequest{Project: "proj-fail-pvc"}
	_, err := CreateAgentPod(ctx, req, "user1")
	if err == nil {
		t.Fatal("expected error from CreateAgentPod when the PVC fails")
	}
}

func TestCreateAgentPod_PodCreateError(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	cs.PrependReactor("create", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("pod quota exceeded")
	})

	req := types.CreateAgentRequest{Project: "proj-fail-pod"}
	_, err := CreateAgentPod(ctx, req, "user1")
	if err == nil {
		t.Fatal("expected error from CreateAgentPod when pod creation fails")
	}
}

func TestCreateAgentCertificate_AlreadyExists(t *testing.T) {
	scheme := runtime.NewScheme()
	DynClient = fakedynamic.NewSimpleDynamicClient(scheme)
	defer func() { DynClient = nil }()
	ctx := context.Background()

	// First create should succeed
	err := CreateAgentCertificate(ctx, "cert-dup")
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	// Second create should succeed (already exists is tolerated)
	err = CreateAgentCertificate(ctx, "cert-dup")
	if err != nil {
		t.Fatalf("second create should not error: %v", err)
	}
}

func TestCreateAgentCertificate_NonExistsError(t *testing.T) {
	scheme := runtime.NewScheme()
	dc := fakedynamic.NewSimpleDynamicClient(scheme)
	DynClient = dc
	defer func() { DynClient = nil }()
	ctx := context.Background()

	dc.PrependReactor("create", "certificates", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("cert-manager not installed")
	})

	err := CreateAgentCertificate(ctx, "cert-err")
	if err == nil {
		t.Fatal("expected error from CreateAgentCertificate")
	}
}

func TestCreateAgentPod_CertificateFailsNonFatal(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	ctx := context.Background()

	// Set up DynClient that fails on certificate creation (non "already exists" error)
	scheme := runtime.NewScheme()
	dc := fakedynamic.NewSimpleDynamicClient(scheme)
	DynClient = dc
	defer func() { DynClient = nil }()

	dc.PrependReactor("create", "certificates", func(action k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, fmt.Errorf("cert-manager CRD not installed")
	})

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{Project: "proj-certfail"}
	agent, err := CreateAgentPod(ctx, req, "user1")
	if err != nil {
		t.Fatalf("CreateAgentPod should succeed even if cert fails: %v", err)
	}
	if agent == nil {
		t.Fatal("expected non-nil agent")
	}
}

func TestCreateAgentPod_WritableHome(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{Project: "proj-home"}
	created, err := CreateAgentPod(ctx, req, "admin")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	pod, err := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("pod not created: %v", err)
	}

	// The root filesystem stays read-only; HOME has to point somewhere writable
	// or neither the Claude CLI nor gnhf can write their config.
	c := pod.Spec.Containers[0]
	if c.SecurityContext == nil || c.SecurityContext.ReadOnlyRootFilesystem == nil ||
		!*c.SecurityContext.ReadOnlyRootFilesystem {
		t.Fatal("expected ReadOnlyRootFilesystem to remain true")
	}

	var home string
	for _, e := range c.Env {
		if e.Name == "HOME" {
			home = e.Value
		}
	}
	if home != "/home/claude/state" {
		t.Fatalf("expected HOME=/home/claude/state, got %q", home)
	}

	var mounted bool
	for _, m := range c.VolumeMounts {
		if m.MountPath == home {
			if m.ReadOnly {
				t.Fatal("HOME mount must be writable")
			}
			mounted = true
		}
		// A state directory nested in the workspace would show up in git status.
		if m.MountPath == "/home/claude/workspace" && m.SubPath != "" {
			t.Fatalf("workspace mount gained a subPath: %q", m.SubPath)
		}
	}
	if !mounted {
		t.Fatalf("expected a volume mounted at %s", home)
	}

	var backed bool
	for _, v := range pod.Spec.Volumes {
		if v.Name == "home" {
			if v.EmptyDir == nil {
				t.Fatal("expected home volume to be an emptyDir")
			}
			backed = true
		}
	}
	if !backed {
		t.Fatal("expected a home volume")
	}
}

func TestCreateAgentPod_InitContainerClonesRepo(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project: "proj-clone",
		Repo:    "https://github.com/acme/widget.git",
		Branch:  "feat/thing",
	}
	created, err := CreateAgentPod(ctx, req, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	if len(pod.Spec.InitContainers) != 1 {
		t.Fatalf("expected 1 init container, got %d", len(pod.Spec.InitContainers))
	}
	ic := pod.Spec.InitContainers[0]

	env := map[string]string{}
	for _, e := range ic.Env {
		env[e.Name] = e.Value
	}
	if env["REPO_URL"] != req.Repo || env["REPO_BRANCH"] != req.Branch {
		t.Fatalf("init container env does not carry the clone target: %v", env)
	}
	// It writes ~/.gnhf/config.yml, which the wrapper then reads — both must
	// agree on where HOME is.
	if env["HOME"] != agentHomeDir {
		t.Fatalf("init HOME = %q, want %q", env["HOME"], agentHomeDir)
	}
	var wrapperHome string
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "HOME" {
			wrapperHome = e.Value
		}
	}
	if wrapperHome != env["HOME"] {
		t.Fatalf("init HOME %q != wrapper HOME %q", env["HOME"], wrapperHome)
	}
	// A private remote needs the credential helper at clone time too.
	if !strings.Contains(env["GIT_CONFIG_VALUE_0"], agentTokenDir+"/github_token") {
		t.Fatalf("init container cannot authenticate to git: %v", env)
	}

	mounts := map[string]bool{}
	for _, m := range ic.VolumeMounts {
		mounts[m.Name] = true
	}
	for _, want := range []string{"workspace", "home", "tokens"} {
		if !mounts[want] {
			t.Fatalf("init container is missing the %s mount", want)
		}
	}
	// It has no business reading the Claude token or the pod's TLS key.
	for _, forbidden := range []string{"claude-auth", "tls"} {
		if mounts[forbidden] {
			t.Fatalf("init container should not mount %s", forbidden)
		}
	}
	if ic.SecurityContext == nil || ic.SecurityContext.ReadOnlyRootFilesystem == nil ||
		!*ic.SecurityContext.ReadOnlyRootFilesystem {
		t.Fatal("init container must keep the read-only root filesystem")
	}
}

func TestCreateAgentPod_NoRepoNoInitContainer(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	created, err := CreateAgentPod(ctx, types.CreateAgentRequest{Project: "proj-norepo"}, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}
	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	if len(pod.Spec.InitContainers) != 0 {
		t.Fatalf("expected no init container without a repo, got %d", len(pod.Spec.InitContainers))
	}
}

func TestCreateAgentPod_RejectsBadRepoBeforeCreatingAnything(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{Project: "proj-badrepo", Repo: "git@github.com:acme/widget.git"}
	if _, err := CreateAgentPod(ctx, req, "alice"); err == nil {
		t.Fatal("expected an ssh repo URL to be rejected")
	}
	// A rejected request must not leave a PVC behind.
	if _, err := cs.CoreV1().PersistentVolumeClaims(AgentNamespace).
		Get(ctx, "pvc-agent-proj-badrepo", metav1.GetOptions{}); err == nil {
		t.Fatal("resources were created for a rejected request")
	}
}

func TestCreateAgentPod_InitContainerDoesNotInheritAdminCapabilities(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project:  "proj-caps",
		Repo:     "https://github.com/acme/widget.git",
		Security: &types.AgentSecurity{Capabilities: []string{"NET_ADMIN"}},
	}
	created, err := CreateAgentPod(ctx, req, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	ic := pod.Spec.InitContainers[0]
	if len(ic.SecurityContext.Capabilities.Add) != 0 {
		t.Fatalf("init container inherited added capabilities: %v", ic.SecurityContext.Capabilities.Add)
	}
	// The agent container is the one that asked for them.
	if len(pod.Spec.Containers[0].SecurityContext.Capabilities.Add) != 1 {
		t.Fatal("agent container lost its admin capability override")
	}
}

func TestCreateAgentPod_AutonomousMode(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	objective := `refactor the "auth layer"; use the new token store`
	req := types.CreateAgentRequest{
		Project:   "proj-auto",
		Repo:      "https://github.com/acme/widget.git",
		Mode:      types.AgentModeAutonomous,
		Objective: objective,
		Limits:    &types.AgentLimits{MaxIterations: 10, MaxTokens: 5000000, StopWhen: "tests pass"},
	}
	created, err := CreateAgentPod(ctx, req, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	env := map[string]string{}
	for _, e := range pod.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}

	if env["AGENT_MODE"] != types.AgentModeAutonomous {
		t.Fatalf("AGENT_MODE = %q", env["AGENT_MODE"])
	}
	// The objective is user prose: it travels whole, quotes and semicolons
	// included, and is not sanitised on the way through.
	if env["AGENT_OBJECTIVE"] != objective {
		t.Fatalf("AGENT_OBJECTIVE = %q, want %q", env["AGENT_OBJECTIVE"], objective)
	}
	if env["AGENT_MAX_ITERATIONS"] != "10" || env["AGENT_MAX_TOKENS"] != "5000000" {
		t.Fatalf("limits not passed: %v", env)
	}
	if env["AGENT_STOP_WHEN"] != "tests pass" {
		t.Fatalf("AGENT_STOP_WHEN = %q", env["AGENT_STOP_WHEN"])
	}
}

func TestCreateAgentPod_InteractiveModeSetsNoLoopEnv(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	created, err := CreateAgentPod(ctx, types.CreateAgentRequest{Project: "proj-inter"}, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}
	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	for _, e := range pod.Spec.Containers[0].Env {
		switch e.Name {
		case "AGENT_MODE", "AGENT_OBJECTIVE", "AGENT_MAX_ITERATIONS",
			"AGENT_MAX_TOKENS", "AGENT_STOP_WHEN":
			t.Fatalf("%s set on an interactive agent", e.Name)
		}
	}
}

func TestCreateAgentPod_RejectsAutonomousWithoutObjective(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = nil
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project: "proj-noobj",
		Repo:    "https://github.com/acme/widget.git",
		Mode:    types.AgentModeAutonomous,
	}
	if _, err := CreateAgentPod(ctx, req, "alice"); err == nil {
		t.Fatal("expected autonomous mode without an objective to be rejected")
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims(AgentNamespace).
		Get(ctx, "pvc-agent-proj-noobj", metav1.GetOptions{}); err == nil {
		t.Fatal("resources were created for a rejected request")
	}
}

func TestCreateAgentPod_RunScopedNotProjectScoped(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project:   "widget",
		Repo:      "https://github.com/acme/widget.git",
		Branch:    "feat/auth",
		Mode:      types.AgentModeAutonomous,
		Objective: "refactor the auth layer",
	}

	// Two runs on one project. Under the old naming these collided, which is
	// what made one-agent-per-project a rule rather than a policy.
	first, err := CreateAgentPod(ctx, req, "alice")
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	second, err := CreateAgentPod(ctx, req, "alice")
	if err != nil {
		t.Fatalf("second run on the same project: %v", err)
	}
	if first.ID == second.ID {
		t.Fatal("two runs share an ID")
	}

	pods, _ := cs.CoreV1().Pods(AgentNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "convocate.io/project=widget",
	})
	if len(pods.Items) != 2 {
		t.Fatalf("expected 2 pods for the project, got %d", len(pods.Items))
	}

	// Every dependent resource must follow the run, not the project, or the
	// second run would mount the first run's workspace.
	for _, id := range []string{first.ID, second.ID} {
		if _, err := cs.CoreV1().PersistentVolumeClaims(AgentNamespace).
			Get(ctx, "pvc-"+id, metav1.GetOptions{}); err != nil {
			t.Fatalf("no PVC for run %s: %v", id, err)
		}
		if _, err := cs.CoreV1().ConfigMaps(AgentNamespace).
			Get(ctx, "cm-"+id, metav1.GetOptions{}); err != nil {
			t.Fatalf("no ConfigMap for run %s: %v", id, err)
		}
	}
}

func TestCreateAgentPod_RunDetailIsRecoverable(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	req := types.CreateAgentRequest{
		Project:   "My Widget/Thing",
		Repo:      "https://github.com/acme/widget.git",
		Branch:    "feat/auth-rework",
		Mode:      types.AgentModeAutonomous,
		Objective: "refactor the auth layer to use the new token store",
	}
	created, err := CreateAgentPod(ctx, req, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}

	// Several runs on one repo are only distinguishable by what they are, so
	// the objective and branch have to survive the round trip intact — a
	// branch with a slash is not a legal label value and must be annotated.
	got, err := GetAgentPod(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetAgentPod: %v", err)
	}
	if got.Objective != req.Objective {
		t.Errorf("objective = %q, want %q", got.Objective, req.Objective)
	}
	if got.Branch != req.Branch {
		t.Errorf("branch = %q, want %q", got.Branch, req.Branch)
	}
	if got.Repo != req.Repo {
		t.Errorf("repo = %q, want %q", got.Repo, req.Repo)
	}
	if got.Project != req.Project {
		t.Errorf("project = %q, want the value as given %q", got.Project, req.Project)
	}
	if got.Mode != types.AgentModeAutonomous {
		t.Errorf("mode = %q", got.Mode)
	}
	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, created.ID, metav1.GetOptions{})
	if pod.Labels["convocate.io/project"] != "my-widget-thing" {
		t.Errorf("project label = %q, want a slug", pod.Labels["convocate.io/project"])
	}
}

func TestRestartPolicyByMode(t *testing.T) {
	cs := fake.NewSimpleClientset()
	Client = cs
	DynClient = fakedynamic.NewSimpleDynamicClient(runtime.NewScheme())
	defer func() { DynClient = nil }()
	ctx := context.Background()

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace}}
	cs.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})

	// An autonomous run is meant to outlive the session that started it, and
	// restarting is safe because gnhf resumes from the run branch on the PVC.
	auto, err := CreateAgentPod(ctx, types.CreateAgentRequest{
		Project: "p-auto", Repo: "https://github.com/acme/w.git",
		Mode: types.AgentModeAutonomous, Objective: "do the thing",
	}, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}
	pod, _ := cs.CoreV1().Pods(AgentNamespace).Get(ctx, auto.ID, metav1.GetOptions{})
	if pod.Spec.RestartPolicy != corev1.RestartPolicyOnFailure {
		t.Errorf("autonomous RestartPolicy = %q, want OnFailure", pod.Spec.RestartPolicy)
	}

	// Silently respawning something a person was typing at would hide the
	// failure rather than surface it.
	inter, err := CreateAgentPod(ctx, types.CreateAgentRequest{Project: "p-inter"}, "alice")
	if err != nil {
		t.Fatalf("CreateAgentPod: %v", err)
	}
	pod, _ = cs.CoreV1().Pods(AgentNamespace).Get(ctx, inter.ID, metav1.GetOptions{})
	if pod.Spec.RestartPolicy != corev1.RestartPolicyNever {
		t.Errorf("interactive RestartPolicy = %q, want Never", pod.Spec.RestartPolicy)
	}
}
