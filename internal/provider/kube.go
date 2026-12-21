package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/homedir"
)

// Kube talks to a real cluster through the Kubernetes API. It is tied to one
// kubeconfig context, and switching context builds a new one.
type Kube struct {
	kubeconfig string // explicit --kubeconfig, or "" for the default rules
	context    string
	namespace  string // "" means all namespaces

	restCfg   *rest.Config // short timeout: every ordinary call
	streamCfg *rest.Config // no timeout: logs and port-forwards live long

	client   kubernetes.Interface
	stream   kubernetes.Interface
	dynamic  dynamic.Interface
	metadata metadata.Interface
	disco    discovery.CachedDiscoveryInterface
	mapper   meta.RESTMapper

	shared *kubeShared
	feed   *kubeFeed
}

// kubeShared is state that Scoped copies of one Kube have in common.
type kubeShared struct {
	reads       readGate
	mu          sync.Mutex
	version     string
	metricsSkip int // fetches to skip before asking metrics-server again
	am          *amService
	amChecked   time.Time
	amDisabled  bool
}

// requestTimeout applies to every call that isn't a stream, so a hung API
// server can't block the refresh.
const requestTimeout = 15 * time.Second

// fromCache lets the API server answer from its watch cache instead of etcd.
// The result can be slightly behind, which is fine for a screen that refreshes
// every few seconds. Events are not listed this way, because the limit would be
// ignored.
var fromCache = metav1.ListOptions{ResourceVersion: "0"}

// NewKube builds an adapter from a kubeconfig.
//
// kubeconfigPath and contextName may both be empty. The normal client-go
// loading rules then apply: $KUBECONFIG, then ~/.kube/config, current context.
func NewKube(kubeconfigPath, contextName, namespace string) (*Kube, error) {
	cc := clientConfig(kubeconfigPath, contextName)

	raw, err := cc.RawConfig()
	if err != nil {
		return nil, fmt.Errorf("read kubeconfig: %w", err)
	}

	active := raw.CurrentContext
	if contextName != "" {
		active = contextName
	}
	if active == "" {
		return nil, errors.New("no kubernetes context selected; pass --context or set one")
	}
	if _, ok := raw.Contexts[active]; !ok {
		return nil, fmt.Errorf("context %q is not in the kubeconfig", active)
	}

	restCfg, err := cc.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("build client config: %w", err)
	}
	restCfg.UserAgent = "ktrapp"
	restCfg.QPS, restCfg.Burst = 30, 60
	// Deprecation warnings go to stderr by default, which would print over the
	// UI.
	restCfg.WarningHandler = rest.NoWarnings{}

	shared := &kubeShared{reads: readGate{now: time.Now}}
	restCfg.Wrap(func(rt http.RoundTripper) http.RoundTripper { return guardedTransport{&shared.reads, rt} })
	streamCfg := rest.CopyConfig(restCfg)
	restCfg.Timeout = requestTimeout

	client, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("build kubernetes client: %w", err)
	}
	stream, err := kubernetes.NewForConfig(streamCfg)
	if err != nil {
		return nil, fmt.Errorf("build streaming client: %w", err)
	}
	md, err := metadata.NewForConfig(streamCfg)
	if err != nil {
		return nil, fmt.Errorf("build metadata client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("build dynamic client: %w", err)
	}
	dc, err := discovery.NewDiscoveryClientForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("build discovery client: %w", err)
	}
	cached := memory.NewMemCacheClient(dc)

	return &Kube{
		kubeconfig: kubeconfigPath,
		context:    active,
		namespace:  namespace,
		restCfg:    restCfg,
		streamCfg:  streamCfg,
		client:     client,
		stream:     stream,
		dynamic:    dyn,
		metadata:   md,
		disco:      cached,
		mapper:     restmapper.NewDeferredDiscoveryRESTMapper(cached),
		shared:     shared,
	}, nil
}

func clientConfig(kubeconfigPath, contextName string) clientcmd.ClientConfig {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfigPath != "" {
		rules.ExplicitPath = kubeconfigPath
	} else if rules.GetDefaultFilename() == "" && homedir.HomeDir() != "" {
		rules.ExplicitPath = filepath.Join(homedir.HomeDir(), ".kube", "config")
	}
	overrides := &clientcmd.ConfigOverrides{}
	if contextName != "" {
		overrides.CurrentContext = contextName
	}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides)
}

// KubeContexts lists the contexts of a kubeconfig and the current one, without
// connecting to anything. Both are empty when there is no usable kubeconfig.
func KubeContexts(kubeconfigPath string) (names []string, current string) {
	raw, err := clientConfig(kubeconfigPath, "").RawConfig()
	if err != nil {
		return nil, ""
	}
	for name := range raw.Contexts {
		names = append(names, Clean(name))
	}
	sort.Strings(names)
	return names, Clean(raw.CurrentContext)
}

func (k *Kube) Name() string      { return k.context }
func (k *Kube) Context() string   { return k.context }
func (k *Kube) Namespace() string { return k.namespace }

func (k *Kube) Scoped(namespace string) Cluster {
	c := *k
	c.feed = nil
	c.namespace = namespace
	return &c
}

func (k *Kube) Contexts() ([]string, string, error) {
	raw, err := clientConfig(k.kubeconfig, "").RawConfig()
	if err != nil {
		return nil, "", err
	}
	names := make([]string, 0, len(raw.Contexts))
	for name := range raw.Contexts {
		names = append(names, Clean(name))
	}
	sort.Strings(names)
	return names, k.context, nil
}

func (k *Kube) Switch(contextName string) (Cluster, error) {
	return NewKube(k.kubeconfig, contextName, "")
}

// Fetch collects the snapshot. The calls run concurrently, because over a VPN
// or a port-forward their latencies would add up.
func (k *Kube) Fetch(ctx context.Context) Snapshot {
	f := k.feed
	if f == nil {
		f = &kubeFeed{}
	}
	snap := Snapshot{TakenAt: time.Now()}
	snap.Meta.PodsOnly = f.podsOnly
	snap.Meta.KubeContext = Clean(k.context)
	snap.Meta.Namespace = k.namespace

	var (
		mu          sync.Mutex
		wg          sync.WaitGroup
		nodeMetrics map[string]usage
		podMetrics  map[string]usage
	)
	fail := func(what string, err error) {
		mu.Lock()
		snap.Errors = append(snap.Errors, &SourceError{Source: "kubernetes", Part: what, Err: err})
		mu.Unlock()
	}
	run := func(f func()) {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}

	run(func() {
		pods, err := readCollection(ctx, f.lifetime, &f.pods, k.client.CoreV1().Pods(k.namespace).List,
			k.stream.CoreV1().Pods(k.namespace).Watch, fromCache, convertPod)
		if err != nil {
			fail("pods", err)
		} else {
			snap.Pods = pods
		}
	})
	if !f.podsOnly {
		run(func() {
			nodes, err := readCollection(ctx, f.lifetime, &f.nodes, k.client.CoreV1().Nodes().List,
				k.stream.CoreV1().Nodes().Watch, fromCache, convertNode)
			if err != nil {
				fail("nodes", err)
			} else {
				snap.Nodes = nodes
			}
		})
		run(func() {
			events, err := readCollection(ctx, f.lifetime, &f.events, k.client.CoreV1().Events(k.namespace).List,
				k.stream.CoreV1().Events(k.namespace).Watch, metav1.ListOptions{Limit: eventLimit}, convertEvent)
			if err != nil {
				fail("events", err)
				return
			}
			sort.Slice(events, func(i, j int) bool { return events[i].Last.After(events[j].Last) })
			snap.Events = events[:min(len(events), 300)]
		})
		run(func() {
			wl, err := k.workloads(ctx, f)
			if err != nil {
				fail("workloads", err)
			} else {
				snap.Workloads = wl
			}
		})
		run(func() {
			if time.Now().After(f.nextAlerts) {
				f.alerts = k.alertmanager(ctx)
				f.nextAlerts = time.Now().Add(time.Minute)
			}
			snap.Alerts = f.alerts
		})
	}
	run(func() {
		// metrics.k8s.io does not support watching. Sample at most twice
		// per minute and never record a cached measurement a second time.
		if !f.metricsAbsent && time.Since(f.metricTime) >= 30*time.Second && (k.feed != nil || k.metricsDue()) {
			f.nodeMetrics, f.podMetrics, f.metricsAbsent = k.metrics(ctx, f.podsOnly)
			if k.feed == nil {
				k.metricsResult(f.metricsAbsent)
			}
			f.metricTime = time.Now()
		} else {
			snap.Meta.CachedMetrics = true
		}
		nodeMetrics, podMetrics = f.nodeMetrics, f.podMetrics
		snap.Meta.MetricsAt = f.metricTime
	})
	var version string
	run(func() {
		if !f.versionTried {
			f.version = k.serverVersion(ctx)
			f.versionTried = true
		}
		version = f.version
	})
	wg.Wait()
	snap.Meta.KubeVersion = version
	snap.Meta.WatchStale = f.stale()

	for i := range snap.Nodes {
		if u, ok := nodeMetrics[snap.Nodes[i].Name]; ok {
			snap.Nodes[i].HasMetrics = true
			snap.Nodes[i].CPUUsed, snap.Nodes[i].MemUsed = u.cpu, u.mem
		}
	}
	for i := range snap.Pods {
		p := &snap.Pods[i]
		if u, ok := podMetrics[p.Namespace+"/"+p.Name]; ok {
			p.HasMetrics = true
			p.CPU, p.Mem = u.cpu, u.mem
		}
	}
	snap.Meta.KubeMetrics = nodeMetrics != nil || podMetrics != nil

	// Every list failing is one problem, not four.
	if len(snap.Errors) == 4 || f.podsOnly && len(snap.Errors) == 1 {
		first := snap.Errors[0].(*SourceError)
		snap.Errors = []error{&SourceError{Source: "kubernetes", Err: first.Err}}
	}
	return snap
}

// serverVersion asks once and remembers the answer. The discovery client's own
// call ignores ctx, and with the cluster down it would use up the whole
// deadline before the lists started.
func (k *Kube) serverVersion(ctx context.Context) string {
	k.shared.mu.Lock()
	v := k.shared.version
	k.shared.mu.Unlock()
	if v != "" {
		return v
	}
	body, err := k.client.CoreV1().RESTClient().Get().AbsPath("/version").DoRaw(ctx)
	if err != nil {
		return ""
	}
	var info struct {
		GitVersion string `json:"gitVersion"`
	}
	if json.Unmarshal(body, &info) != nil {
		return ""
	}
	k.shared.mu.Lock()
	k.shared.version = Clean(info.GitVersion)
	k.shared.mu.Unlock()
	return Clean(info.GitVersion)
}

func convertNode(n *corev1.Node) Node {
	node := Node{
		Name:          Clean(n.Name),
		Roles:         nodeRoles(n.Labels),
		Version:       Clean(n.Status.NodeInfo.KubeletVersion),
		Created:       n.CreationTimestamp.Time,
		Status:        "Unknown",
		Health:        HealthWarning,
		Unschedulable: n.Spec.Unschedulable,
		OS:            Clean(n.Status.NodeInfo.OSImage),
		Runtime:       Clean(n.Status.NodeInfo.ContainerRuntimeVersion),
		Kernel:        Clean(n.Status.NodeInfo.KernelVersion),
		CPUAlloc:      n.Status.Allocatable.Cpu().MilliValue(),
		MemAlloc:      n.Status.Allocatable.Memory().Value(),
	}

	for _, c := range n.Status.Conditions {
		switch c.Type {
		case corev1.NodeReady:
			switch c.Status {
			case corev1.ConditionTrue:
				node.Status, node.Health = "Ready", HealthOK
			case corev1.ConditionFalse:
				node.Status, node.Health = "NotReady", HealthDown
			default:
				node.Status, node.Health = "Unknown", HealthWarning
			}
		case corev1.NodeMemoryPressure, corev1.NodeDiskPressure, corev1.NodePIDPressure, corev1.NodeNetworkUnavailable:
			if c.Status == corev1.ConditionTrue {
				node.Pressure = append(node.Pressure, string(c.Type))
			}
		}
	}

	// A cordoned node is Ready but takes no new pods, so mark it as a
	// warning.
	if n.Spec.Unschedulable {
		node.Status += ",SchedulingDisabled"
		node.Health = Worst(node.Health, HealthWarning)
	}
	if len(node.Pressure) > 0 {
		node.Health = Worst(node.Health, HealthWarning)
	}

	for _, addr := range n.Status.Addresses {
		if addr.Type == corev1.NodeInternalIP {
			node.Internal = Clean(addr.Address)
			break
		}
	}

	return node
}

func nodeRoles(labels map[string]string) string {
	var roles []string
	for k := range labels {
		if r, ok := strings.CutPrefix(k, "node-role.kubernetes.io/"); ok && r != "" {
			roles = append(roles, Clean(r))
		}
	}
	if len(roles) == 0 {
		return "worker"
	}
	sort.Strings(roles)
	return strings.Join(roles, ",")
}

// convertPod is shared with the fixture tests, so it takes the API type.
func convertPod(p *corev1.Pod) Pod {
	pod := Pod{
		ResourceVersion: p.ResourceVersion,
		Namespace:       Clean(p.Namespace),
		Name:            Clean(p.Name),
		Phase:           string(p.Status.Phase),
		Node:            Clean(p.Spec.NodeName),
		IP:              Clean(p.Status.PodIP),
		Created:         p.CreationTimestamp.Time,
		Labels:          CleanLabels(p.Labels),
		TotalN:          len(p.Spec.Containers),
	}
	sidecar := sidecars(p)
	pod.TotalN += len(sidecar)

	if len(p.OwnerReferences) > 0 {
		pod.Owner = Clean(p.OwnerReferences[0].Kind + "/" + p.OwnerReferences[0].Name)
	}

	allLimited := true
	for _, c := range p.Spec.Containers {
		allLimited = allLimited && !c.Resources.Limits.Memory().IsZero()
		pod.Containers = append(pod.Containers, Clean(c.Name))
		pod.CPUReq += c.Resources.Requests.Cpu().MilliValue()
		pod.CPULim += c.Resources.Limits.Cpu().MilliValue()
		pod.MemReq += c.Resources.Requests.Memory().Value()
		pod.MemLim += c.Resources.Limits.Memory().Value()
	}
	if !allLimited {
		pod.MemLim = 0 // the pod as a whole has no limit to be a percentage of
	}
	pod.DefaultContainer = defaultContainer(p)

	// Init containers first. While one is stuck, the main containers only say
	// "PodInitializing".
	var lastAt time.Time
	for i, cs := range append(append([]corev1.ContainerStatus{}, p.Status.InitContainerStatuses...), p.Status.ContainerStatuses...) {
		isInit := i < len(p.Status.InitContainerStatuses)
		if isInit && !sidecar[cs.Name] && cs.State.Terminated != nil && cs.State.Terminated.ExitCode == 0 {
			continue // did its job
		}
		if cs.Ready && (!isInit || sidecar[cs.Name]) {
			pod.ReadyN++
		}
		pod.Restarts += cs.RestartCount
		if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" && pod.Waiting == "" {
			pod.Waiting, pod.WaitingMessage = Clean(w.Reason), oneLine(w.Message)
		}
		if t := cs.LastTerminationState.Terminated; t != nil && t.FinishedAt.After(lastAt) {
			lastAt = t.FinishedAt.Time
			pod.LastTermination = terminationString(t)
			pod.LastTerminatedAt = lastAt
		}
	}

	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionFalse {
			pod.NotReadySince = c.LastTransitionTime.Time
		}
	}

	pod.Status = podStatus(p)
	pod.Health = podHealth(p, pod)
	return pod
}

// sidecars names the init containers with restartPolicy Always. They keep
// running next to the main ones and count towards READY, as in kubectl.
func sidecars(p *corev1.Pod) map[string]bool {
	var out map[string]bool
	for _, c := range p.Spec.InitContainers {
		if c.RestartPolicy != nil && *c.RestartPolicy == corev1.ContainerRestartPolicyAlways {
			if out == nil {
				out = map[string]bool{}
			}
			out[c.Name] = true
		}
	}
	return out
}

func defaultContainer(p *corev1.Pod) string {
	if name := p.Annotations["kubectl.kubernetes.io/default-container"]; name != "" {
		for _, c := range p.Spec.Containers {
			if c.Name == name {
				return Clean(name)
			}
		}
	}
	if len(p.Spec.Containers) > 0 {
		return Clean(p.Spec.Containers[0].Name)
	}
	return ""
}

func terminationString(t *corev1.ContainerStateTerminated) string {
	reason := t.Reason
	if reason == "" {
		reason = "Exited"
	}
	return Clean(fmt.Sprintf("%s (exit %d)", reason, t.ExitCode))
}

// podStatus is close to kubectl's STATUS column. The phase alone would say
// "Running" for a pod in CrashLoopBackOff.
func podStatus(p *corev1.Pod) string {
	status := string(p.Status.Phase)
	if p.Status.Reason != "" {
		status = p.Status.Reason
	}

	initializing := false
	sidecar := sidecars(p)
	for i, cs := range p.Status.InitContainerStatuses {
		switch {
		case cs.State.Terminated != nil && cs.State.Terminated.ExitCode == 0:
			continue
		case sidecar[cs.Name] && cs.Started != nil && *cs.Started:
			continue // running, as a sidecar should
		case cs.State.Terminated != nil:
			if cs.State.Terminated.Reason != "" {
				status = "Init:" + cs.State.Terminated.Reason
			} else {
				status = fmt.Sprintf("Init:ExitCode:%d", cs.State.Terminated.ExitCode)
			}
		case cs.State.Waiting != nil && cs.State.Waiting.Reason != "" && cs.State.Waiting.Reason != "PodInitializing":
			status = "Init:" + cs.State.Waiting.Reason
		default:
			status = fmt.Sprintf("Init:%d/%d", i, len(p.Spec.InitContainers))
		}
		initializing = true
		break
	}

	if !initializing {
		// Last to first, so that the first container's trouble is what shows.
		running := false
		for i := len(p.Status.ContainerStatuses) - 1; i >= 0; i-- {
			cs := p.Status.ContainerStatuses[i]
			switch {
			case cs.State.Running != nil && cs.Ready:
				running = true
			case cs.State.Waiting != nil && cs.State.Waiting.Reason != "":
				status = cs.State.Waiting.Reason
			case cs.State.Terminated != nil && cs.State.Terminated.Reason != "":
				status = cs.State.Terminated.Reason
			case cs.State.Terminated != nil:
				status = fmt.Sprintf("ExitCode:%d", cs.State.Terminated.ExitCode)
			}
		}
		if status == "Completed" && running {
			status = "Running" // one container finished, the rest carry on
		}
	}

	if p.DeletionTimestamp != nil {
		status = "Terminating"
	}
	return Clean(status)
}

// badWaiting are waiting reasons that do not fix themselves.
var badWaiting = map[string]bool{
	"CrashLoopBackOff":           true,
	"ImagePullBackOff":           true,
	"ErrImagePull":               true,
	"InvalidImageName":           true,
	"CreateContainerConfigError": true,
	"CreateContainerError":       true,
	"RunContainerError":          true,
}

// IsBadWaiting reports whether a waiting reason is a failure, and not just a
// step on the way to running.
func IsBadWaiting(reason string) bool { return badWaiting[reason] }

func podHealth(p *corev1.Pod, pod Pod) Health {
	if p.DeletionTimestamp != nil {
		return HealthWarning
	}
	switch p.Status.Phase {
	case corev1.PodSucceeded:
		return HealthOK
	case corev1.PodFailed:
		return HealthDown
	}
	if IsBadWaiting(pod.Waiting) || strings.HasPrefix(pod.Status, "Init:") && IsBadWaiting(strings.TrimPrefix(pod.Status, "Init:")) {
		return HealthDown
	}
	if p.Status.Phase == corev1.PodPending {
		return HealthWarning
	}
	if pod.TotalN == 0 || pod.ReadyN < pod.TotalN {
		return HealthWarning
	}
	return HealthOK
}

// eventLimit caps the list call, so one noisy namespace can't cost a megabyte
// per refresh. The API returns events in key order, so on a busy cluster the
// newest ones may be missing.
const eventLimit = 1000

func convertEvent(e *corev1.Event) Event {
	count := e.Count
	if e.Series != nil && e.Series.Count > count {
		count = e.Series.Count
	}
	return Event{
		UID:       string(e.UID),
		Namespace: Clean(e.Namespace),
		Type:      Clean(e.Type),
		Reason:    Clean(e.Reason),
		Kind:      Clean(e.InvolvedObject.Kind),
		Name:      Clean(e.InvolvedObject.Name),
		Message:   oneLine(e.Message),
		Count:     count,
		Last:      eventTime(*e),
	}
}

// eventTime prefers the series/last-seen timestamps, falling back to creation.
// Events from the newer events API leave LastTimestamp zero.
func eventTime(e corev1.Event) time.Time {
	if e.Series != nil && !e.Series.LastObservedTime.IsZero() {
		return e.Series.LastObservedTime.Time
	}
	if !e.LastTimestamp.IsZero() {
		return e.LastTimestamp.Time
	}
	if !e.EventTime.IsZero() {
		return e.EventTime.Time
	}
	return e.CreationTimestamp.Time
}

func (k *Kube) workloads(ctx context.Context, f *kubeFeed) ([]Workload, error) {
	apps, streams, ns := k.client.AppsV1(), k.stream.AppsV1(), k.namespace
	deployments, e1 := readCollection(ctx, f.lifetime, &f.deployments, apps.Deployments(ns).List, streams.Deployments(ns).Watch, fromCache,
		func(d *appsv1.Deployment) Workload { return deploymentWorkload(*d) })
	stateful, e2 := readCollection(ctx, f.lifetime, &f.stateful, apps.StatefulSets(ns).List, streams.StatefulSets(ns).Watch, fromCache, statefulWorkload)
	daemon, e3 := readCollection(ctx, f.lifetime, &f.daemon, apps.DaemonSets(ns).List, streams.DaemonSets(ns).Watch, fromCache, daemonWorkload)
	return append(append(deployments, stateful...), daemon...), errors.Join(e1, e2, e3)
}

func statefulWorkload(s *appsv1.StatefulSet) Workload {
	w := Workload{
		Kind: "StatefulSet", Namespace: Clean(s.Namespace), Name: Clean(s.Name),
		Desired: replicas(s.Spec.Replicas), Ready: s.Status.ReadyReplicas,
		Available: s.Status.AvailableReplicas, Updated: s.Status.UpdatedReplicas,
		Created: s.CreationTimestamp.Time, Selector: selectorLabels(s.Spec.Selector),
	}
	w.Health, w.Reason = replicaHealth(w.Desired, w.Ready)
	return w
}

func daemonWorkload(d *appsv1.DaemonSet) Workload {
	w := Workload{
		Kind: "DaemonSet", Namespace: Clean(d.Namespace), Name: Clean(d.Name),
		Desired: d.Status.DesiredNumberScheduled, Ready: d.Status.NumberReady,
		Available: d.Status.NumberAvailable, Updated: d.Status.UpdatedNumberScheduled,
		Created: d.CreationTimestamp.Time, Selector: selectorLabels(d.Spec.Selector),
	}
	w.Health, w.Reason = replicaHealth(w.Desired, w.Ready)
	return w
}

func deploymentWorkload(d appsv1.Deployment) Workload {
	w := Workload{
		Kind: "Deployment", Namespace: Clean(d.Namespace), Name: Clean(d.Name),
		Desired: replicas(d.Spec.Replicas), Ready: d.Status.ReadyReplicas,
		Available: d.Status.AvailableReplicas, Updated: d.Status.UpdatedReplicas,
		Created: d.CreationTimestamp.Time, Selector: selectorLabels(d.Spec.Selector),
	}
	w.Health, w.Reason = replicaHealth(w.Desired, w.Available)
	for _, c := range d.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse &&
			c.Reason == "ProgressDeadlineExceeded" {
			w.Health, w.Reason = HealthDown, "ProgressDeadlineExceeded: "+Clean(c.Message)
		}
	}
	return w
}

func replicas(p *int32) int32 {
	if p == nil {
		return 1
	}
	return *p
}

func replicaHealth(desired, ready int32) (Health, string) {
	switch {
	case desired == 0:
		return HealthUnknown, ""
	case ready == 0:
		return HealthDown, fmt.Sprintf("0 of %d ready", desired)
	case ready < desired:
		return HealthWarning, fmt.Sprintf("%d of %d ready", ready, desired)
	default:
		return HealthOK, ""
	}
}

func selectorLabels(s *metav1.LabelSelector) map[string]string {
	if s == nil {
		return nil
	}
	return CleanLabels(s.MatchLabels)
}

// usage is one metrics.k8s.io reading.
type usage struct{ cpu, mem int64 }

func (k *Kube) metricsDue() bool {
	k.shared.mu.Lock()
	defer k.shared.mu.Unlock()
	if k.shared.metricsSkip > 0 {
		k.shared.metricsSkip--
		return false
	}
	return true
}

// metricsResult stops asking for a minute when metrics-server is not there. A
// slow answer doesn't count, or the CPU and memory columns would go blank for a
// minute.
func (k *Kube) metricsResult(absent bool) {
	if !absent {
		return
	}
	k.shared.mu.Lock()
	k.shared.metricsSkip = 12
	k.shared.mu.Unlock()
}

// metrics reads metrics.k8s.io with raw requests, to avoid pulling in the
// metrics client module for two GETs. Pods and nodes are separate, because an
// account limited to a namespace can often read only the pods.
func (k *Kube) metrics(ctx context.Context, podsOnly bool) (nodes, pods map[string]usage, absent bool) {
	read := func(path string) (map[string]usage, error) {
		body, err := k.client.CoreV1().RESTClient().Get().AbsPath(path).DoRaw(ctx)
		if err != nil {
			return nil, err
		}
		return decodeMetrics(body)
	}
	path := "/apis/metrics.k8s.io/v1beta1/pods"
	if k.namespace != "" {
		path = "/apis/metrics.k8s.io/v1beta1/namespaces/" + segment(k.namespace) + "/pods"
	}
	var nerr error
	if !podsOnly {
		nodes, nerr = read("/apis/metrics.k8s.io/v1beta1/nodes")
	}
	pods, perr := read(path)
	return nodes, pods, (podsOnly || (nerr != nil && isAbsent(nerr))) && perr != nil && isAbsent(perr)
}

func decodeMetrics(body []byte) (map[string]usage, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Usage      map[string]string `json:"usage"`
			Containers []struct {
				Usage map[string]string `json:"usage"`
			} `json:"containers"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, err
	}

	out := make(map[string]usage, len(list.Items))
	for _, it := range list.Items {
		var u usage
		add := func(m map[string]string) {
			if q, err := resource.ParseQuantity(m["cpu"]); err == nil {
				u.cpu += q.MilliValue()
			}
			if q, err := resource.ParseQuantity(m["memory"]); err == nil {
				u.mem += q.Value()
			}
		}
		if it.Usage != nil {
			add(it.Usage)
		}
		for _, c := range it.Containers {
			add(c.Usage)
		}
		key := it.Metadata.Name
		if it.Metadata.Namespace != "" {
			key = it.Metadata.Namespace + "/" + key
		}
		out[Clean(key)] = u
	}
	return out, nil
}

// isAbsent reports errors that mean the API isn't installed or this account
// can't use it. A 503 doesn't count: it is installed, and restarting.
func isAbsent(err error) bool {
	return apierrors.IsNotFound(err) || apierrors.IsForbidden(err)
}
