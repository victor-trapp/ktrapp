package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/kubectl/pkg/describe"
	"sigs.k8s.io/yaml"
)

// dnsLabel is what a namespace name must look like. Typed names are checked
// against it before they are used in a URL.
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// ValidNamespace reports whether s could be a namespace name.
func ValidNamespace(s string) bool { return len(s) <= 63 && dnsLabel.MatchString(s) }

// Resources lists every resource type that can be listed, preferring the
// server's preferred version of each group.
func (k *Kube) Resources(ctx context.Context) ([]Resource, error) {
	// Don't answer from the cache, or a CRD installed since would not exist
	// until a restart.
	k.disco.Invalidate()
	lists, err := k.disco.ServerPreferredResources()
	// A partial result is normal. One broken aggregated API, like a
	// metrics-server that is down, should not hide the rest.
	if err != nil && len(lists) == 0 {
		return nil, err
	}

	var out []Resource
	for _, l := range lists {
		gv, perr := schema.ParseGroupVersion(l.GroupVersion)
		if perr != nil {
			continue
		}
		for _, r := range l.APIResources {
			if strings.Contains(r.Name, "/") || !hasVerb(r.Verbs, "list") {
				continue
			}
			out = append(out, Resource{
				Group:      Clean(gv.Group),
				Version:    Clean(gv.Version),
				Plural:     Clean(r.Name),
				Singular:   Clean(r.SingularName),
				Kind:       Clean(r.Kind),
				Namespaced: r.Namespaced,
				ShortNames: cleanAll(r.ShortNames),
				Verbs:      cleanAll(r.Verbs),
			})
		}
	}
	return out, nil
}

func hasVerb(verbs []string, v string) bool {
	for _, x := range verbs {
		if x == v {
			return true
		}
	}
	return false
}

func cleanAll(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = Clean(s)
	}
	return out
}

// FindResource turns what someone typed ("po", "deploy",
// "helmreleases.helm.toolkit.fluxcd.io") into a resource type.
//
// If a name is ambiguous the core and apps groups win, as kubectl does for
// "events".
func FindResource(list []Resource, name string) (Resource, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return Resource{}, false
	}

	var matches []Resource
	for _, r := range list {
		if strings.ToLower(r.ID()) == name {
			return r, true
		}
		if strings.ToLower(r.Plural) == name || strings.ToLower(r.Singular) == name ||
			strings.ToLower(r.Kind) == name {
			matches = append(matches, r)
			continue
		}
		for _, s := range r.ShortNames {
			if strings.ToLower(s) == name {
				matches = append(matches, r)
				break
			}
		}
	}
	if len(matches) == 0 {
		return Resource{}, false
	}
	sort.SliceStable(matches, func(i, j int) bool { return groupRank(matches[i].Group) < groupRank(matches[j].Group) })
	return matches[0], true
}

func groupRank(g string) int {
	switch g {
	case "":
		return 0
	case "apps":
		return 1
	default:
		return 2
	}
}

// apiPath builds the REST path for a collection or an object. Namespaces and
// names are escaped, so an odd name can't change the path.
func apiPath(res Resource, namespace, name string) string {
	var b strings.Builder
	if res.Group == "" {
		b.WriteString("/api/" + segment(res.Version))
	} else {
		b.WriteString("/apis/" + segment(res.Group) + "/" + segment(res.Version))
	}
	if res.Namespaced && namespace != "" {
		b.WriteString("/namespaces/" + segment(namespace))
	}
	b.WriteString("/" + segment(res.Plural))
	if name != "" {
		b.WriteString("/" + segment(name))
	}
	return b.String()
}

// segment escapes one path segment. url.PathEscape leaves dots alone and
// client-go's AbsPath runs path.Join, so ".." has to be encoded too or it would
// walk up the API tree.
func segment(s string) string {
	if strings.Trim(s, ".") == "" {
		return strings.Repeat("%2E", len(s))
	}
	return url.PathEscape(s)
}

// tableAccept asks the API server to render the rows, the way kubectl get does.
// That gives every CRD its own columns.
const tableAccept = "application/json;as=Table;v=v1;g=meta.k8s.io,application/json"

// maxListRows limits what a very long list can cost in memory and render time.
const maxListRows = 5000

func (k *Kube) List(ctx context.Context, res Resource, namespace string) (Table, error) {
	// Health is judged from the whole object. Secrets have no health, so only
	// ask for their metadata and leave the values on the server.
	include := "Object"
	if res.Group == "" && res.Kind == "Secret" {
		include = "Metadata"
	}
	body, err := k.client.CoreV1().RESTClient().Get().
		AbsPath(apiPath(res, namespace, "")).
		SetHeader("Accept", tableAccept).
		Param("includeObject", include).
		Param("limit", strconv.Itoa(maxListRows)).
		DoRaw(ctx)
	if err != nil {
		return Table{}, err
	}
	return decodeTable(body, res, namespace)
}

func decodeTable(body []byte, res Resource, namespace string) (Table, error) {
	var mt metav1.Table
	if err := json.Unmarshal(body, &mt); err != nil {
		return Table{}, fmt.Errorf("decode table: %w", err)
	}
	if mt.Kind != "Table" {
		return decodePlainList(body, res, namespace)
	}

	withNS := res.Namespaced && namespace == ""

	var keep []int
	var t Table
	if withNS {
		t.Columns = append(t.Columns, "NAMESPACE")
	}
	for i, c := range mt.ColumnDefinitions {
		if c.Priority != 0 {
			continue
		}
		keep = append(keep, i)
		t.Columns = append(t.Columns, strings.ToUpper(Clean(c.Name)))
	}

	for _, r := range mt.Rows {
		obj := map[string]any{}
		if len(r.Object.Raw) > 0 {
			_ = json.Unmarshal(r.Object.Raw, &obj)
		}
		meta := mapAt(obj, "metadata")
		row := Row{
			Ref: Ref{Res: res, Namespace: Clean(str(meta["namespace"])), Name: Clean(str(meta["name"]))},
		}
		if withNS {
			row.Cells = append(row.Cells, row.Ref.Namespace)
		}
		for _, i := range keep {
			if i < len(r.Cells) {
				row.Cells = append(row.Cells, Clean(cellString(r.Cells[i])))
			} else {
				row.Cells = append(row.Cells, "")
			}
		}
		if row.Ref.Name == "" {
			// Some aggregated APIs ignore includeObject. Use the Name column
			// then.
			row.Ref.Name = nameFromCells(mt.ColumnDefinitions, r.Cells)
		}
		row.Health = ObjectHealth(res.Kind, obj)
		row.Selector = objectSelector(res.Kind, obj)
		t.Rows = append(t.Rows, row)
	}
	t.ResourceVersion = mt.ResourceVersion
	t.More = mt.Continue != ""
	return t, nil
}

func nameFromCells(cols []metav1.TableColumnDefinition, cells []any) string {
	for i, c := range cols {
		if strings.EqualFold(c.Name, "name") && i < len(cells) {
			return Clean(cellString(cells[i]))
		}
	}
	return ""
}

// decodePlainList handles APIs that do not speak the Table format.
func decodePlainList(body []byte, res Resource, namespace string) (Table, error) {
	var list struct {
		Metadata metav1.ListMeta  `json:"metadata"`
		Items    []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return Table{}, fmt.Errorf("decode list: %w", err)
	}
	withNS := res.Namespaced && namespace == ""
	t := Table{Columns: []string{"NAME", "AGE"}, More: list.Metadata.Continue != "", ResourceVersion: list.Metadata.ResourceVersion}
	if withNS {
		t.Columns = []string{"NAMESPACE", "NAME", "AGE"}
	}
	for _, obj := range list.Items {
		meta := mapAt(obj, "metadata")
		row := Row{Ref: Ref{Res: res, Namespace: Clean(str(meta["namespace"])), Name: Clean(str(meta["name"]))}}
		age := ""
		if ts, err := time.Parse(time.RFC3339, str(meta["creationTimestamp"])); err == nil {
			age = ShortDuration(time.Since(ts))
		}
		if withNS {
			row.Cells = append(row.Cells, row.Ref.Namespace)
		}
		row.Cells = append(row.Cells, row.Ref.Name, age)
		row.Health = ObjectHealth(res.Kind, obj)
		row.Selector = objectSelector(res.Kind, obj)
		t.Rows = append(t.Rows, row)
	}
	return t, nil
}

func cellString(v any) string {
	switch x := v.(type) {
	case nil:
		return "<none>"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case []any:
		parts := make([]string, len(x))
		for i, p := range x {
			parts[i] = cellString(p)
		}
		return strings.Join(parts, ",")
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

func (k *Kube) Describe(ctx context.Context, ref Ref) (string, error) {
	gk := schema.GroupKind{Group: ref.Res.Group, Kind: ref.Res.Kind}
	mapping, err := k.mapper.RESTMapping(gk, ref.Res.Version)
	if err != nil {
		return "", fmt.Errorf("map %s: %w", ref.Res.ID(), err)
	}

	d, ok := describe.DescriberFor(gk, k.restCfg)
	if !ok {
		d, ok = describe.GenericDescriberFor(mapping, k.restCfg)
	}
	if !ok {
		return "", fmt.Errorf("no describer for %s", ref.Res.ID())
	}

	// The describer takes no context, so bound it here.
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := d.Describe(ref.Namespace, ref.Name, describe.DescriberSettings{ShowEvents: true, ChunkSize: 500})
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		return CleanText(r.out), r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (k *Kube) gvr(res Resource) schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: res.Group, Version: res.Version, Resource: res.Plural}
}

func (k *Kube) resourceClient(ref Ref) interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions, sub ...string) (*unstructured.Unstructured, error)
	Delete(ctx context.Context, name string, opts metav1.DeleteOptions, sub ...string) error
	Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, sub ...string) (*unstructured.Unstructured, error)
} {
	nri := k.dynamic.Resource(k.gvr(ref.Res))
	if ref.Res.Namespaced {
		return nri.Namespace(ref.Namespace)
	}
	return nri
}

func (k *Kube) YAML(ctx context.Context, ref Ref, reveal bool) (string, error) {
	obj, err := k.resourceClient(ref).Get(ctx, ref.Name, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	return renderYAML(obj.Object, ref.Res, reveal)
}

// renderYAML is shared with the fixture, so both mask secrets the same way.
func renderYAML(obj map[string]any, res Resource, reveal bool) (string, error) {
	if meta := mapAt(obj, "metadata"); meta != nil {
		delete(meta, "managedFields")
	}

	header := ""
	if res.Group == "" && res.Kind == "Secret" {
		maskSecret(obj, reveal)
		if reveal {
			header = "# values decoded for display: this is not valid Secret YAML\n"
		} else {
			header = "# secret values hidden: press x to reveal\n"
		}
	}

	b, err := yaml.Marshal(obj)
	if err != nil {
		return "", err
	}
	return header + CleanText(string(b)), nil
}

// maskSecret hides Secret values unless the user asked to see them. It also
// removes last-applied-configuration, where kubectl apply keeps a full copy of
// the data.
func maskSecret(obj map[string]any, reveal bool) {
	if meta := mapAt(obj, "metadata"); meta != nil {
		if ann := mapAt(meta, "annotations"); ann != nil {
			delete(ann, "kubectl.kubernetes.io/last-applied-configuration")
		}
	}
	for _, field := range []string{"data", "stringData"} {
		m := mapAt(obj, field)
		for key, v := range m {
			raw := []byte(str(v))
			if field == "data" {
				if dec, err := base64.StdEncoding.DecodeString(str(v)); err == nil {
					raw = dec
				}
			}
			switch {
			case !reveal:
				m[key] = fmt.Sprintf("<hidden: %d bytes>", len(raw))
			case utf8.Valid(raw):
				m[key] = string(raw)
			default:
				m[key] = fmt.Sprintf("<binary: %d bytes>", len(raw))
			}
		}
	}
}

func (k *Kube) Containers(ctx context.Context, ref Ref) ([]Container, error) {
	pod, err := k.client.CoreV1().Pods(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return podContainers(pod), nil
}

func podContainers(pod *corev1.Pod) []Container {
	statuses := map[string]corev1.ContainerStatus{}
	for _, cs := range append(append([]corev1.ContainerStatus{}, pod.Status.InitContainerStatuses...), pod.Status.ContainerStatuses...) {
		statuses[cs.Name] = cs
	}

	var out []Container
	add := func(c corev1.Container, init bool) {
		ct := Container{Name: Clean(c.Name), Image: Clean(c.Image), Init: init, State: "Waiting", Health: HealthWarning}
		for _, p := range c.Ports {
			ct.Ports = append(ct.Ports, Port{Name: Clean(p.Name), Port: p.ContainerPort, Protocol: string(p.Protocol)})
		}
		if cs, ok := statuses[c.Name]; ok {
			ct.Ready, ct.Restarts = cs.Ready, cs.RestartCount
			switch {
			case cs.State.Running != nil:
				ct.State, ct.Health = "Running", HealthOK
				if !cs.Ready && !init {
					ct.Health = HealthWarning
				}
			case cs.State.Waiting != nil:
				ct.State = "Waiting: " + Clean(cs.State.Waiting.Reason)
				if IsBadWaiting(cs.State.Waiting.Reason) {
					ct.Health = HealthDown
				}
			case cs.State.Terminated != nil:
				ct.State = "Terminated: " + Clean(cs.State.Terminated.Reason)
				ct.Health = HealthOK
				if cs.State.Terminated.ExitCode != 0 {
					ct.Health = HealthDown
				}
			}
			if t := cs.LastTerminationState.Terminated; t != nil {
				ct.LastTermination = terminationString(t)
			}
		}
		out = append(out, ct)
	}
	for _, c := range pod.Spec.InitContainers {
		add(c, true)
	}
	for _, c := range pod.Spec.Containers {
		add(c, false)
	}
	return out
}

func (k *Kube) Logs(ctx context.Context, ref Ref, opts LogOptions) (io.ReadCloser, error) {
	po := &corev1.PodLogOptions{
		Container:  opts.Container,
		Follow:     opts.Follow,
		Previous:   opts.Previous,
		Timestamps: opts.Timestamps,
	}
	if opts.TailLines > 0 {
		po.TailLines = &opts.TailLines
	}
	return k.stream.CoreV1().Pods(ref.Namespace).GetLogs(ref.Name, po).Stream(ctx)
}

func (k *Kube) Ports(ctx context.Context, ref Ref) ([]Port, error) {
	switch ref.Res.Kind {
	case "Pod":
		pod, err := k.client.CoreV1().Pods(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		return containerPorts(pod.Spec.Containers), nil
	case "Service":
		svc, err := k.client.CoreV1().Services(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		var out []Port
		for _, p := range svc.Spec.Ports {
			out = append(out, Port{Name: Clean(p.Name), Port: p.Port, Protocol: string(p.Protocol)})
		}
		return out, nil
	default:
		pod, err := k.podFor(ctx, ref)
		if err != nil {
			return nil, err
		}
		return containerPorts(pod.Spec.Containers), nil
	}
}

func containerPorts(cs []corev1.Container) []Port {
	var out []Port
	for _, c := range cs {
		for _, p := range c.Ports {
			out = append(out, Port{Name: Clean(p.Name), Port: p.ContainerPort, Protocol: string(p.Protocol)})
		}
	}
	return out
}

// undeletable are kinds ktrapp refuses to delete, because too much goes with
// them: a namespace takes everything in it, a CRD every custom resource of its
// type, and a PV or PVC can take the data. Use kubectl for those.
var undeletable = map[string]bool{
	"Namespace":                true,
	"CustomResourceDefinition": true,
	"PersistentVolume":         true,
	"PersistentVolumeClaim":    true,
	"Node":                     true,
}

// CanDelete reports whether ktrapp will delete objects of a kind at all.
func CanDelete(res Resource) error {
	if undeletable[res.Kind] {
		return fmt.Errorf("ktrapp does not delete %s objects: too much goes with them. Use kubectl if you mean it", strings.ToLower(res.Kind))
	}
	if len(res.Verbs) > 0 && !res.Can("delete") {
		return fmt.Errorf("%s cannot be deleted", res.ID())
	}
	return nil
}

// Manages reports whether deleting an object can delete others too. An Argo CD
// Application or a Flux Kustomization prunes what it deployed, a HelmRelease is
// uninstalled, and a Cluster API Cluster is torn down.
func Manages(res Resource) bool {
	switch res.Group {
	case "argoproj.io":
		return res.Kind == "Application" || res.Kind == "ApplicationSet"
	case "kustomize.toolkit.fluxcd.io":
		return res.Kind == "Kustomization"
	case "helm.toolkit.fluxcd.io":
		return res.Kind == "HelmRelease"
	case "cluster.x-k8s.io":
		return res.Kind == "Cluster"
	}
	return false
}

func (k *Kube) Delete(ctx context.Context, ref Ref, force bool) error {
	if err := CanDelete(ref.Res); err != nil {
		return err
	}
	policy := metav1.DeletePropagationBackground
	opts := metav1.DeleteOptions{PropagationPolicy: &policy}
	if force {
		if ref.Res.Kind != "Pod" {
			return errors.New("only pods can be force-deleted")
		}
		zero := int64(0)
		opts.GracePeriodSeconds = &zero
	}
	return k.resourceClient(ref).Delete(ctx, ref.Name, opts)
}

// CanRestart reports whether a rollout restart applies to the resource.
func CanRestart(res Resource) bool {
	return res.Group == "apps" && (res.Kind == "Deployment" || res.Kind == "StatefulSet" || res.Kind == "DaemonSet")
}

// CanScale reports whether ktrapp offers scaling for the resource.
func CanScale(res Resource) bool {
	return res.Group == "apps" && (res.Kind == "Deployment" || res.Kind == "StatefulSet" || res.Kind == "ReplicaSet")
}

// MaxReplicas is there to catch typos, like 30 instead of 3.
const MaxReplicas = 20

func (k *Kube) Restart(ctx context.Context, ref Ref) error {
	if !CanRestart(ref.Res) {
		return fmt.Errorf("%s cannot be restarted", ref.Res.ID())
	}
	// Exactly what kubectl rollout restart does.
	patch := fmt.Sprintf(`{"spec":{"template":{"metadata":{"annotations":{"kubectl.kubernetes.io/restartedAt":%q}}}}}`,
		time.Now().Format(time.RFC3339))
	_, err := k.resourceClient(ref).Patch(ctx, ref.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	return err
}

func (k *Kube) Scale(ctx context.Context, ref Ref, n int32) error {
	if !CanScale(ref.Res) {
		return fmt.Errorf("%s cannot be scaled", ref.Res.ID())
	}
	if n < 0 || n > MaxReplicas {
		return fmt.Errorf("replicas must be between 0 and %d", MaxReplicas)
	}
	// Use the scale subresource, so RBAC that only grants deployments/scale is
	// enough.
	patch := fmt.Sprintf(`{"spec":{"replicas":%d}}`, n)
	_, err := k.resourceClient(ref).Patch(ctx, ref.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}, "scale")
	return err
}

func (k *Kube) Cordon(ctx context.Context, node string, on bool) error {
	patch := fmt.Sprintf(`{"spec":{"unschedulable":%t}}`, on)
	_, err := k.client.CoreV1().Nodes().Patch(ctx, node, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	return err
}

// Drain works like kubectl drain --ignore-daemonsets --delete-emptydir-data.
// Pods go through the eviction API, so PodDisruptionBudgets are kept. A pod
// without a controller stops the drain before anything is evicted, because
// nothing would bring it back.
func (k *Kube) Drain(ctx context.Context, node string) (DrainState, error) {
	var st DrainState
	list, err := k.client.CoreV1().Pods("").List(ctx, metav1.ListOptions{
		FieldSelector: fields.OneTermEqualSelector("spec.nodeName", node).String(),
	})
	if err != nil {
		return st, err
	}
	var evict []*corev1.Pod
	for i := range list.Items {
		p := &list.Items[i]
		if _, static := p.Annotations[corev1.MirrorPodAnnotationKey]; static {
			continue
		}
		owner := metav1.GetControllerOf(p)
		switch {
		case owner != nil && owner.Kind == "DaemonSet":
			continue
		case owner == nil:
			return st, fmt.Errorf("pod %s/%s has no controller, so evicting it would delete it for good: move or delete it first",
				Clean(p.Namespace), Clean(p.Name))
		}
		st.Left++
		if p.DeletionTimestamp == nil {
			evict = append(evict, p)
		}
	}
	for _, p := range evict {
		err := k.client.PolicyV1().Evictions(p.Namespace).Evict(ctx, &policyv1.Eviction{
			ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: p.Namespace},
		})
		switch {
		case err == nil:
		case apierrors.IsNotFound(err):
			st.Left--
		case apierrors.IsTooManyRequests(err): // a PodDisruptionBudget says not yet
			if st.Blocked == "" {
				st.Blocked = Clean(p.Namespace + "/" + p.Name)
			}
		default:
			return st, fmt.Errorf("evict %s/%s: %w", Clean(p.Namespace), Clean(p.Name), err)
		}
	}
	return st, nil
}

func (k *Kube) NodeBoot(ctx context.Context, node string) (string, bool, error) {
	n, err := k.client.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		return "", false, err
	}
	ready := false
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			ready = c.Status == corev1.ConditionTrue
		}
	}
	return n.Status.NodeInfo.BootID, ready, nil
}

// podFor picks the pod to use for a workload or service: running, ready, and
// the oldest one, so repeated forwards go to the same pod.
func (k *Kube) podFor(ctx context.Context, ref Ref) (*corev1.Pod, error) {
	var selector map[string]string
	switch ref.Res.Kind {
	case "Service":
		svc, err := k.client.CoreV1().Services(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		selector = svc.Spec.Selector
	default:
		obj, err := k.resourceClient(ref).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		selector = objectSelector(ref.Res.Kind, obj.Object)
	}
	if len(selector) == 0 {
		return nil, fmt.Errorf("%s has no pod selector", ref)
	}

	pods, err := k.client.CoreV1().Pods(ref.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: metav1.FormatLabelSelector(&metav1.LabelSelector{MatchLabels: selector}),
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(pods.Items, func(i, j int) bool {
		return pods.Items[i].CreationTimestamp.Before(&pods.Items[j].CreationTimestamp)
	})
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil && podReady(p) {
			return p, nil
		}
	}
	return nil, fmt.Errorf("no running, ready pod behind %s", ref.Name)
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func (k *Kube) PortForward(ctx context.Context, ref Ref, local, remote int) (*Forward, error) {
	if local < 1024 || local > 65535 || remote < 1 || remote > 65535 {
		return nil, fmt.Errorf("invalid ports %d:%d", local, remote)
	}

	var pod *corev1.Pod
	podPort := remote
	switch ref.Res.Kind {
	case "Pod":
		p, err := k.client.CoreV1().Pods(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		if p.Status.Phase != corev1.PodRunning {
			return nil, fmt.Errorf("pod %s is %s, not Running", ref.Name, p.Status.Phase)
		}
		pod = p
	case "Service":
		svc, err := k.client.CoreV1().Services(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, err
		}
		p, err := k.podFor(ctx, ref)
		if err != nil {
			return nil, err
		}
		pod = p
		resolved, err := servicePodPort(svc, p, remote)
		if err != nil {
			return nil, err
		}
		podPort = resolved
	default:
		p, err := k.podFor(ctx, ref)
		if err != nil {
			return nil, err
		}
		pod = p
	}

	podRef := Ref{Res: ResPods, Namespace: Clean(pod.Namespace), Name: Clean(pod.Name)}
	reqURL := k.client.CoreV1().RESTClient().Post().
		Resource("pods").Namespace(pod.Namespace).Name(pod.Name).SubResource("portforward").URL()

	dialer, err := k.dialer(reqURL)
	if err != nil {
		return nil, err
	}

	stopCh := make(chan struct{})
	readyCh := make(chan struct{})
	errOut := &LastLine{}

	pf, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"},
		[]string{fmt.Sprintf("%d:%d", local, podPort)}, stopCh, readyCh, io.Discard, errOut)
	if err != nil {
		return nil, err
	}

	var once sync.Once
	fwd := NewForward(k.context, ref, podRef, local, remote, func() {
		once.Do(func() { close(stopCh) })
	})

	failed := make(chan error, 1)
	go func() {
		defer func() {
			// Port-forwarding runs library code on its own goroutine. A panic
			// there would leave the terminal in raw mode.
			if r := recover(); r != nil {
				fwd.Finish(fmt.Errorf("port-forward crashed: %v", r))
			}
		}()
		err := pf.ForwardPorts()
		if err == nil && errOut.String() != "" {
			err = errors.New(errOut.String())
		}
		select {
		case failed <- err:
		default:
		}
		fwd.Finish(err)
	}()

	select {
	case <-readyCh:
		return fwd, nil
	case err := <-failed:
		if err == nil {
			err = errors.New("port-forward ended before it was ready")
		}
		return nil, err
	case <-time.After(15 * time.Second):
		fwd.Stop()
		return nil, errors.New("port-forward did not become ready in 15s")
	case <-ctx.Done():
		fwd.Stop()
		return nil, ctx.Err()
	}
}

// dialer does the same as kubectl: websockets first, then SPDY if the server or
// a proxy can't upgrade.
func (k *Kube) dialer(u *url.URL) (httpstream.Dialer, error) {
	transport, upgrader, err := spdy.RoundTripperFor(k.streamCfg)
	if err != nil {
		return nil, err
	}
	spdyDialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, u)
	ws, err := portforward.NewSPDYOverWebsocketDialer(u, k.streamCfg)
	if err != nil {
		return spdyDialer, nil
	}
	return portforward.NewFallbackDialer(ws, spdyDialer, func(err error) bool {
		return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
	}), nil
}

// servicePodPort maps a service port to the pod port behind it, resolving
// named target ports against the chosen pod, as kubectl does.
func servicePodPort(svc *corev1.Service, pod *corev1.Pod, port int) (int, error) {
	for _, sp := range svc.Spec.Ports {
		if int(sp.Port) != port {
			continue
		}
		switch sp.TargetPort.Type {
		case intstr.Int:
			if sp.TargetPort.IntVal == 0 {
				return port, nil
			}
			return int(sp.TargetPort.IntVal), nil
		case intstr.String:
			for _, c := range pod.Spec.Containers {
				for _, cp := range c.Ports {
					if cp.Name == sp.TargetPort.StrVal {
						return int(cp.ContainerPort), nil
					}
				}
			}
			return 0, fmt.Errorf("pod %s has no port named %q", pod.Name, sp.TargetPort.StrVal)
		}
	}
	return 0, fmt.Errorf("service %s has no port %d", svc.Name, port)
}

// LastLine keeps the most recent line written to it. Each connection through a
// port-forward writes from its own goroutine.
type LastLine struct {
	mu sync.Mutex
	s  string
}

func (l *LastLine) Write(p []byte) (int, error) {
	if s := strings.TrimSpace(Clean(string(p))); s != "" {
		l.mu.Lock()
		l.s = s
		l.mu.Unlock()
	}
	return len(p), nil
}

func (l *LastLine) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.s
}

// shellProbe uses bash if there is one and sh otherwise. It is a fixed string,
// nothing from the cluster goes into it.
const shellProbe = "command -v bash >/dev/null 2>&1 && exec bash || exec sh"

func (k *Kube) Command(kind CommandKind, ref Ref, container string) (*exec.Cmd, error) {
	return kubectlCommand(k.kubeconfig, k.context, kind, ref, container)
}

// kubectlCommand builds the argv for kubectl, without a shell. It pins
// --context, because another terminal may have changed current-context since
// ktrapp started. Values use the --flag=value form, so one that starts with a
// dash can't be read as a flag.
func kubectlCommand(kubeconfig, context string, kind CommandKind, ref Ref, container string) (*exec.Cmd, error) {
	bin, err := exec.LookPath("kubectl")
	if err != nil {
		return nil, errors.New("kubectl is not on PATH; it is needed for shell and edit")
	}

	var args []string
	if kubeconfig != "" {
		args = append(args, "--kubeconfig="+kubeconfig)
	}
	args = append(args, "--context="+context)

	switch kind {
	case CommandShell:
		if ref.Res.Kind != "Pod" {
			return nil, errors.New("shell needs a pod")
		}
		args = append(args, "exec", "--stdin", "--tty", "--namespace="+ref.Namespace)
		if container != "" {
			args = append(args, "--container="+container)
		}
		args = append(args, ref.Name, "--", "sh", "-c", shellProbe)
	case CommandEdit:
		if ref.Res.Namespaced {
			args = append(args, "--namespace="+ref.Namespace)
		}
		args = append(args, "edit", ref.Res.ID()+"/"+ref.Name)
	default:
		return nil, errors.New("unknown command")
	}
	return exec.Command(bin, args...), nil
}
