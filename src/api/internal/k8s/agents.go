package k8s

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/asymmetric-effort/convocate/internal/enroll"
	"github.com/asymmetric-effort/convocate/internal/types"
)

const defaultAgentImage = "ghcr.io/asymmetric-effort/convocate/agent:latest"

// agentAuthDir is where the Claude CLI looks for a projected OAuth token when
// it runs in a container. The path is compiled into the CLI — it is not derived
// from $HOME — so the token mount goes here and nowhere else. The CLI reads
// ".oauth_token" from this directory when neither ANTHROPIC_AUTH_TOKEN nor
// CLAUDE_CODE_OAUTH_TOKEN is set in the environment, which is exactly the
// posture we want: a file, never an env var.
const agentAuthDir = "/home/claude/.claude/remote"

// gitCredentialHelper reads the projected GitHub token at the moment git needs
// it. The token is not interpolated here — this string holds only a path, so it
// is safe to carry in the pod manifest.
const gitCredentialHelper = `!f() { echo username=x-access-token; echo "password=$(cat ` +
	agentTokenDir + `/github_token)"; }; f`

// agentTokenDir holds the non-Claude tokens projected out of OpenBao.
const agentTokenDir = "/var/run/secrets/convocate"

// agentHomeDir is the writable HOME shared by the init container and the
// wrapper. The root filesystem is read-only, so ~/.gnhf/config.yml written
// during init has to land somewhere both can see.
const agentHomeDir = "/home/claude/state"

// Default resource values for agent pods
const (
	defaultCPURequest  = "500m"
	defaultCPULimit    = "2"
	defaultMemRequest  = "512Mi"
	defaultMemLimit    = "2Gi"
	defaultStorageSize = "2Gi"
	defaultClaudeMd    = "# Convocate Agent\n\nYou are a Convocate agent. Follow all instructions carefully.\n"
)

func EnsureAgentNamespace(ctx context.Context) error {
	_, err := Client.CoreV1().Namespaces().Get(ctx, AgentNamespace, metav1.GetOptions{})
	if err == nil {
		return nil
	}
	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: AgentNamespace},
	}
	_, err = Client.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{})
	return err
}

func ListAgentPods(ctx context.Context) ([]types.Agent, error) {
	pods, err := Client.CoreV1().Pods(AgentNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "convocate.io/type=agent",
	})
	if err != nil {
		return nil, fmt.Errorf("list agent pods: %w", err)
	}

	var agents []types.Agent
	for i := range pods.Items {
		agents = append(agents, podToAgent(&pods.Items[i]))
	}
	return agents, nil
}

func GetAgentPod(ctx context.Context, name string) (*types.Agent, error) {
	pod, err := Client.CoreV1().Pods(AgentNamespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("get agent pod %s: %w", name, err)
	}
	agent := podToAgent(pod)
	return &agent, nil
}

// CreateAgentPVC creates a dedicated PersistentVolumeClaim for an agent pod.
func CreateAgentPVC(ctx context.Context, podName, storageSize string) error {
	if storageSize == "" {
		storageSize = defaultStorageSize
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "pvc-" + podName,
			Namespace: AgentNamespace,
			Labels: map[string]string{
				"convocate.io/type":  "agent-pvc",
				"convocate.io/agent": podName,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse(storageSize),
				},
			},
		},
	}
	_, err := Client.CoreV1().PersistentVolumeClaims(AgentNamespace).Create(ctx, pvc, metav1.CreateOptions{})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("create agent PVC: %w", err)
	}
	return nil
}

// CreateAgentConfigMap creates a ConfigMap with the CLAUDE.md content.
func CreateAgentConfigMap(ctx context.Context, podName, claudeMd string) error {
	if claudeMd == "" {
		claudeMd = defaultClaudeMd
	}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "cm-" + podName,
			Namespace: AgentNamespace,
			Labels: map[string]string{
				"convocate.io/type":  "agent-config",
				"convocate.io/agent": podName,
			},
		},
		Data: map[string]string{
			"CLAUDE.md": claudeMd,
		},
	}
	_, err := Client.CoreV1().ConfigMaps(AgentNamespace).Create(ctx, cm, metav1.CreateOptions{})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("create agent ConfigMap: %w", err)
	}
	return nil
}

// UpdateAgentConfigMap updates the CLAUDE.md content in an existing ConfigMap.
// This triggers the fsnotify watcher in the agent wrapper to restart Claude CLI.
func UpdateAgentConfigMap(ctx context.Context, podName, claudeMd string) error {
	cmName := "cm-" + podName
	cm, err := Client.CoreV1().ConfigMaps(AgentNamespace).Get(ctx, cmName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get agent ConfigMap: %w", err)
	}
	cm.Data["CLAUDE.md"] = claudeMd
	_, err = Client.CoreV1().ConfigMaps(AgentNamespace).Update(ctx, cm, metav1.UpdateOptions{})
	return err
}

// restartPolicyFor decides what happens when the child exits.
//
// An autonomous run is meant to outlive the session that started it, so a crash
// at 3am must not leave the work dead until someone notices. Restarting is safe
// because the workspace is a PVC and gnhf resumes from the run branch it finds
// there — a restarted pod picks the run back up rather than starting over.
//
// An interactive agent gets the historical behaviour. Nobody is waiting on it
// unattended, and silently respawning something a person was typing at would
// hide the failure rather than surface it.
func restartPolicyFor(mode string) corev1.RestartPolicy {
	if mode == types.AgentModeAutonomous {
		return corev1.RestartPolicyOnFailure
	}
	return corev1.RestartPolicyNever
}

// gitEnv teaches git to read the projected token at use time. The helper
// carries a path, not a secret, so it is safe in the pod manifest — and the
// token stays in its 0400 file rather than being copied into a gitconfig.
// Both the init container and the wrapper need it: one clones, the other pushes.
func gitEnv() []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: "GIT_CONFIG_COUNT", Value: "1"},
		{Name: "GIT_CONFIG_KEY_0", Value: "credential.helper"},
		{Name: "GIT_CONFIG_VALUE_0", Value: gitCredentialHelper},
	}
}

// externalSecretGVR is the ESO ExternalSecret resource, used for both create
// and cleanup so the two cannot drift apart.
func externalSecretGVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{
		Group:    "external-secrets.io",
		Version:  "v1",
		Resource: "externalsecrets",
	}
}

// CreateAgentExternalSecret creates an ExternalSecret that projects the owner's
// long-lived tokens out of OpenBao and into a K8s Secret for this agent.
//
// The tokens are per-user, keyed by SAML identity: OpenBao path
// secret/agents/<owner> holds "oauth_token" (from `claude setup-token`, against
// the owner's Claude subscription) and "github_token" (write access for pushing
// the run's branch).
//
// Nothing here handles the secret value. ESO reconciles OpenBao into the Secret,
// and the pod projects the Secret as files at 0400 — the token never becomes an
// environment variable and never appears in the pod manifest.
func CreateAgentExternalSecret(ctx context.Context, podName, owner string) error {
	if DynClient == nil {
		log.Printf("[agent] Dynamic client not available — skipping ExternalSecret creation")
		return nil
	}
	// The owner lands in an OpenBao path. Validate before interpolating, or an
	// entity named "../someone-else" reads a secret that is not theirs.
	if err := enroll.ValidateOwner(owner); err != nil {
		return fmt.Errorf("create agent ExternalSecret: %w", err)
	}

	es := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "external-secrets.io/v1",
			"kind":       "ExternalSecret",
			"metadata": map[string]interface{}{
				"name":      "tokens-" + podName,
				"namespace": AgentNamespace,
				"labels": map[string]interface{}{
					"convocate.io/type":  "agent-tokens",
					"convocate.io/agent": podName,
					"convocate.io/owner": owner,
				},
			},
			"spec": map[string]interface{}{
				"refreshInterval": "1h",
				"secretStoreRef": map[string]interface{}{
					"name": "openbao-backend",
					"kind": "ClusterSecretStore",
				},
				"target": map[string]interface{}{
					"name":           "tokens-" + podName,
					"creationPolicy": "Owner",
				},
				"data": []interface{}{
					map[string]interface{}{
						// Filename the Claude CLI looks for at its well-known
						// remote-auth path. Not arbitrary — see agentAuthDir.
						"secretKey": ".oauth_token",
						"remoteRef": map[string]interface{}{
							"key":      "agents/" + owner,
							"property": "oauth_token",
						},
					},
					map[string]interface{}{
						"secretKey": "github_token",
						"remoteRef": map[string]interface{}{
							"key":      "agents/" + owner,
							"property": "github_token",
						},
					},
				},
			},
		},
	}

	_, err := DynClient.Resource(externalSecretGVR()).Namespace(AgentNamespace).Create(ctx, es, metav1.CreateOptions{})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("create agent ExternalSecret: %w", err)
	}
	return nil
}

// CreateAgentPod creates a fully-specified agent pod with PVC, ConfigMap,
// Secret, security context, resource limits, and probes.
func CreateAgentPod(ctx context.Context, req types.CreateAgentRequest, owner string) (*types.Agent, error) {
	image := req.Image
	if image == "" {
		image = defaultAgentImage
	}

	if err := req.ValidateRepo(); err != nil {
		return nil, err
	}
	if err := req.ValidateMode(); err != nil {
		return nil, err
	}

	// One pod per run, not per project. See runid.go.
	podName, err := newPodName(req.Project)
	if err != nil {
		return nil, err
	}
	labels := map[string]string{
		"convocate.io/type":    "agent",
		"convocate.io/project": labelValue(req.Project),
		"convocate.io/owner":   labelValue(owner),
		"app":                  "convocate-agent",
	}
	if req.Mode != "" {
		labels["convocate.io/mode"] = labelValue(req.Mode)
	}

	// Anything that will not survive label constraints — prose, URLs, refs with
	// slashes — is an annotation. Labels are for selecting; these are for
	// telling one run from another when you come back to a list of them.
	annotations := map[string]string{}
	for k, v := range map[string]string{
		"convocate.io/project":   req.Project,
		"convocate.io/owner":     owner,
		"convocate.io/repo":      req.Repo,
		"convocate.io/branch":    req.Branch,
		"convocate.io/objective": req.Objective,
	} {
		if v != "" {
			annotations[k] = v
		}
	}

	// Create supporting resources
	storageSize := defaultStorageSize
	if req.Resources != nil && req.Resources.StorageSize != "" {
		storageSize = req.Resources.StorageSize
	}
	if err := CreateAgentPVC(ctx, podName, storageSize); err != nil {
		return nil, err
	}
	if err := CreateAgentConfigMap(ctx, podName, req.ClaudeMd); err != nil {
		return nil, err
	}
	if err := CreateAgentExternalSecret(ctx, podName, owner); err != nil {
		return nil, err
	}
	if err := CreateAgentCertificate(ctx, podName); err != nil {
		log.Printf("[agent] Warning: TLS certificate creation failed: %v", err)
		// Non-fatal — wrapper falls back to HTTP dev mode
	}

	// Build Claude flags env var
	claudeFlags := strings.Join(req.ClaudeFlags, " ")

	// Build environment variables
	env := []corev1.EnvVar{
		{Name: "POD_NAME", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"},
		}},
		{Name: "NODE_NAME", ValueFrom: &corev1.EnvVarSource{
			FieldRef: &corev1.ObjectFieldSelector{FieldPath: "spec.nodeName"},
		}},
		{Name: "CLAUDE_FLAGS", Value: claudeFlags},
		{Name: "LISTEN_ADDR", Value: ":8443"},
		{Name: "WORK_DIR", Value: "/home/claude/workspace"},
		{Name: "CLAUDE_MD_PATH", Value: "/home/claude/CLAUDE.md"},
		// The root filesystem is read-only, so HOME points at a writable
		// subPath of the workspace PVC. Both the Claude CLI (~/.claude,
		// ~/.claude.json) and gnhf (~/.gnhf/config.yml) resolve their config
		// from $HOME and cannot start without it. Using the PVC rather than an
		// emptyDir keeps session state across pod restarts.
		{Name: "HOME", Value: agentHomeDir},
	}

	// Mode and its parameters. The objective is user prose — it travels as its
	// own env var and reaches the child as a single argv element, never through
	// a shell.
	if req.Mode != "" {
		env = append(env, corev1.EnvVar{Name: "AGENT_MODE", Value: req.Mode})
	}
	if req.Objective != "" {
		env = append(env, corev1.EnvVar{Name: "AGENT_OBJECTIVE", Value: req.Objective})
	}
	if req.Limits != nil {
		if req.Limits.MaxIterations > 0 {
			env = append(env, corev1.EnvVar{
				Name: "AGENT_MAX_ITERATIONS", Value: strconv.Itoa(req.Limits.MaxIterations)})
		}
		if req.Limits.MaxTokens > 0 {
			env = append(env, corev1.EnvVar{
				Name: "AGENT_MAX_TOKENS", Value: strconv.Itoa(req.Limits.MaxTokens)})
		}
		if req.Limits.StopWhen != "" {
			env = append(env, corev1.EnvVar{Name: "AGENT_STOP_WHEN", Value: req.Limits.StopWhen})
		}
	}

	env = append(env, gitEnv()...)

	// Add logging flag
	if req.Logging {
		env = append(env, corev1.EnvVar{Name: "LOGGING_ENABLED", Value: "true"})
	}

	// Build resource requirements
	resources := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(valueOr(req.Resources, func(r *types.AgentResources) string { return r.CPURequest }, defaultCPURequest)),
			corev1.ResourceMemory: resource.MustParse(valueOr(req.Resources, func(r *types.AgentResources) string { return r.MemoryRequest }, defaultMemRequest)),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse(valueOr(req.Resources, func(r *types.AgentResources) string { return r.CPULimit }, defaultCPULimit)),
			corev1.ResourceMemory: resource.MustParse(valueOr(req.Resources, func(r *types.AgentResources) string { return r.MemoryLimit }, defaultMemLimit)),
		},
	}

	// Volume mounts
	volumeMounts := []corev1.VolumeMount{
		{Name: "workspace", MountPath: "/home/claude/workspace"},
		{Name: "home", MountPath: agentHomeDir},
		{Name: "claude-md", MountPath: "/home/claude/CLAUDE.md", SubPath: "CLAUDE.md", ReadOnly: true},
		{Name: "tls", MountPath: "/etc/tls", ReadOnly: true},
		{Name: "tmp", MountPath: "/tmp"},
		{Name: "claude-auth", MountPath: agentAuthDir, ReadOnly: true},
		{Name: "tokens", MountPath: agentTokenDir, ReadOnly: true},
	}

	// Volumes
	volumes := []corev1.Volume{
		{Name: "workspace", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "pvc-" + podName},
		}},
		{Name: "claude-md", VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: "cm-" + podName},
			},
		}},
		{Name: "tls", VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: "tls-" + podName,
				Optional:   boolPtr(true), // Allow pod to start without TLS (dev mode)
			},
		}},
		{Name: "tmp", VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory},
		}},
		// Two views of the one ESO-managed Secret, both 0400. The Claude CLI
		// insists on its own filename at its own path, so that key is projected
		// alone; everything else lands under agentTokenDir. Optional so a pod
		// can still start and report why while ESO is still reconciling.
		{Name: "claude-auth", VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName:  "tokens-" + podName,
				Optional:    boolPtr(true),
				DefaultMode: int32Ptr(0400),
				Items: []corev1.KeyToPath{
					{Key: ".oauth_token", Path: ".oauth_token"},
				},
			},
		}},
		{Name: "tokens", VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName:  "tokens-" + podName,
				Optional:    boolPtr(true),
				DefaultMode: int32Ptr(0400),
				Items: []corev1.KeyToPath{
					{Key: "github_token", Path: "github_token"},
				},
			},
		}},
		// Writable HOME. Deliberately not a subPath of the workspace PVC: the
		// agent clones its repo at the workspace root, and a state directory
		// nested there would show up in git status.
		{Name: "home", VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{},
		}},
	}

	// Security context
	allowPrivEsc := false
	readOnlyFS := true
	runAsNonRoot := true
	var uid int64 = 1337
	var gid int64 = 1337
	var gracePeriod int64 = 30

	containerSC := &corev1.SecurityContext{
		AllowPrivilegeEscalation: &allowPrivEsc,
		ReadOnlyRootFilesystem:   &readOnlyFS,
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
	}

	// Apply admin-only security overrides
	if req.Security != nil {
		if len(req.Security.Capabilities) > 0 {
			var caps []corev1.Capability
			for _, c := range req.Security.Capabilities {
				caps = append(caps, corev1.Capability(c))
			}
			containerSC.Capabilities.Add = caps
		}
		if req.Security.DockerAccess {
			// Mount Docker socket
			volumeMounts = append(volumeMounts, corev1.VolumeMount{
				Name: "docker-sock", MountPath: "/var/run/docker.sock",
			})
			volumes = append(volumes, corev1.Volume{
				Name: "docker-sock", VolumeSource: corev1.VolumeSource{
					HostPath: &corev1.HostPathVolumeSource{Path: "/var/run/docker.sock"},
				},
			})
		}
		for _, m := range req.Security.AdditionalMounts {
			mountName := fmt.Sprintf("extra-%d", len(volumeMounts))
			volumeMounts = append(volumeMounts, corev1.VolumeMount{
				Name: mountName, MountPath: m.MountPath, ReadOnly: m.ReadOnly,
			})
			hostPathType := corev1.HostPathDirectory
			volumes = append(volumes, corev1.Volume{
				Name: mountName, VolumeSource: corev1.VolumeSource{
					HostPath: &corev1.HostPathVolumeSource{Path: m.HostPath, Type: &hostPathType},
				},
			})
		}
	}

	// The init container clones the repo before the loop starts. It shares the
	// workspace, the writable HOME (for ~/.gnhf/config.yml) and the token mount
	// (git needs the credential helper for a private remote), but nothing else.
	var initContainers []corev1.Container
	if req.Repo != "" {
		initContainers = append(initContainers, corev1.Container{
			Name:            "clone",
			Image:           image,
			ImagePullPolicy: corev1.PullAlways,
			Command:         []string{"/usr/bin/convocate-agent-wrapper", "init"},
			Env: append(gitEnv(), []corev1.EnvVar{
				{Name: "REPO_URL", Value: req.Repo},
				{Name: "REPO_BRANCH", Value: req.Branch},
				{Name: "WORK_DIR", Value: "/home/claude/workspace"},
				{Name: "HOME", Value: agentHomeDir},
			}...),
			VolumeMounts: []corev1.VolumeMount{
				{Name: "workspace", MountPath: "/home/claude/workspace"},
				{Name: "home", MountPath: agentHomeDir},
				{Name: "tokens", MountPath: agentTokenDir, ReadOnly: true},
				{Name: "tmp", MountPath: "/tmp"},
			},
			Resources: resources,
			// Deliberately not containerSC: admin capability overrides are
			// granted for what the agent does, and cloning a repo is not it.
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: &allowPrivEsc,
				ReadOnlyRootFilesystem:   &readOnlyFS,
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
		})
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        podName,
			Namespace:   AgentNamespace,
			Labels:      labels,
			Annotations: annotations,
		},
		Spec: corev1.PodSpec{
			InitContainers:                initContainers,
			ServiceAccountName:            "convocate-agent",
			TerminationGracePeriodSeconds: &gracePeriod,
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: &runAsNonRoot,
				RunAsUser:    &uid,
				RunAsGroup:   &gid,
				SeccompProfile: &corev1.SeccompProfile{
					Type: corev1.SeccompProfileTypeRuntimeDefault,
				},
			},
			Containers: []corev1.Container{{
				Name:            "agent",
				Image:           image,
				ImagePullPolicy: corev1.PullAlways,
				Command:         []string{"/usr/bin/convocate-agent-wrapper"},
				Env:             env,
				Ports: []corev1.ContainerPort{{
					ContainerPort: 8443,
					Name:          "https",
					Protocol:      corev1.ProtocolTCP,
				}},
				Resources:       resources,
				VolumeMounts:    volumeMounts,
				SecurityContext: containerSC,
				LivenessProbe: &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{
							Path:   "/healthz",
							Port:   intstr8443(),
							Scheme: corev1.URISchemeHTTP,
						},
					},
					InitialDelaySeconds: 10,
					PeriodSeconds:       10,
					FailureThreshold:    3,
				},
				ReadinessProbe: &corev1.Probe{
					ProbeHandler: corev1.ProbeHandler{
						HTTPGet: &corev1.HTTPGetAction{
							Path:   "/readyz",
							Port:   intstr8443(),
							Scheme: corev1.URISchemeHTTP,
						},
					},
					InitialDelaySeconds: 5,
					PeriodSeconds:       5,
					FailureThreshold:    3,
				},
			}},
			Volumes:       volumes,
			RestartPolicy: restartPolicyFor(req.Mode),
		},
	}

	if req.NodeID != "" {
		pod.Spec.NodeSelector = map[string]string{
			"kubernetes.io/hostname": req.NodeID,
		}
	}

	log.Printf("[agent] Creating agent pod %s (image=%s, flags=%v)", podName, image, req.ClaudeFlags)
	created, err := Client.CoreV1().Pods(AgentNamespace).Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("create agent pod: %w", err)
	}

	agent := podToAgent(created)
	return &agent, nil
}

// DeleteAgentPod deletes the agent pod and all associated resources
// (PVC, ConfigMap, Secret).
func DeleteAgentPod(ctx context.Context, name string) error {
	// Delete pod
	err := Client.CoreV1().Pods(AgentNamespace).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil {
		log.Printf("[agent] Warning: delete pod %s: %v", name, err)
	}

	// Clean up associated resources
	cleanupResource := func(kind, resName string, deleteFn func() error) {
		if delErr := deleteFn(); delErr != nil {
			log.Printf("[agent] Warning: delete %s %s: %v", kind, resName, delErr)
		}
	}

	cleanupResource("PVC", "pvc-"+name, func() error {
		return Client.CoreV1().PersistentVolumeClaims(AgentNamespace).Delete(ctx, "pvc-"+name, metav1.DeleteOptions{})
	})
	cleanupResource("ConfigMap", "cm-"+name, func() error {
		return Client.CoreV1().ConfigMaps(AgentNamespace).Delete(ctx, "cm-"+name, metav1.DeleteOptions{})
	})
	// Clean up TLS certificate, the token ExternalSecret, and their secrets.
	// Deleting the ExternalSecret takes the projected Secret with it —
	// creationPolicy: Owner makes ESO the owner of that object.
	if DynClient != nil {
		certGVR := schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
		cleanupResource("Certificate", "tls-"+name, func() error {
			return DynClient.Resource(certGVR).Namespace(AgentNamespace).Delete(ctx, "tls-"+name, metav1.DeleteOptions{})
		})
		cleanupResource("ExternalSecret", "tokens-"+name, func() error {
			return DynClient.Resource(externalSecretGVR()).Namespace(AgentNamespace).Delete(ctx, "tokens-"+name, metav1.DeleteOptions{})
		})
	}
	cleanupResource("TLS Secret", "tls-"+name, func() error {
		return Client.CoreV1().Secrets(AgentNamespace).Delete(ctx, "tls-"+name, metav1.DeleteOptions{})
	})

	return err
}

// CreateAgentCertificate creates a cert-manager Certificate for per-pod TLS.
// The certificate is issued by the convocate-agent-pod-ca issuer.
func CreateAgentCertificate(ctx context.Context, podName string) error {
	if DynClient == nil {
		log.Printf("[agent] Dynamic client not available — skipping TLS certificate creation")
		return nil
	}

	certGVR := schema.GroupVersionResource{
		Group:    "cert-manager.io",
		Version:  "v1",
		Resource: "certificates",
	}

	cert := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "cert-manager.io/v1",
			"kind":       "Certificate",
			"metadata": map[string]interface{}{
				"name":      "tls-" + podName,
				"namespace": AgentNamespace,
				"labels": map[string]interface{}{
					"convocate.io/type":  "agent-tls",
					"convocate.io/agent": podName,
				},
			},
			"spec": map[string]interface{}{
				"secretName": "tls-" + podName,
				"issuerRef": map[string]interface{}{
					"name": "convocate-agent-pod-ca",
					"kind": "Issuer",
				},
				"dnsNames": []interface{}{
					podName,
					podName + "." + AgentNamespace + ".svc.cluster.local",
				},
				"duration":    "8760h",
				"renewBefore": "720h",
			},
		},
	}

	_, err := DynClient.Resource(certGVR).Namespace(AgentNamespace).Create(ctx, cert, metav1.CreateOptions{})
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("create agent certificate: %w", err)
	}
	return nil
}

// StopAgentPod deletes only the pod (not PVC/ConfigMap/Secret).
// Used when stopping an agent — the persistent state is preserved.
func StopAgentPod(ctx context.Context, name string) error {
	return Client.CoreV1().Pods(AgentNamespace).Delete(ctx, name, metav1.DeleteOptions{})
}

// GetOpts returns default GetOptions.
func GetOpts() metav1.GetOptions {
	return metav1.GetOptions{}
}

// valueOr extracts a field from resources or returns a default.
func valueOr(r *types.AgentResources, getter func(*types.AgentResources) string, defaultVal string) string {
	if r != nil {
		if v := getter(r); v != "" {
			return v
		}
	}
	return defaultVal
}

func boolPtr(b bool) *bool { return &b }

// int32Ptr returns a pointer to the given int32.
func int32Ptr(i int32) *int32 { return &i }

// intstr8443 returns an IntOrString for port 8443.
func intstr8443() intstr.IntOrString {
	return intstr.FromInt32(8443)
}
