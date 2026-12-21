package provider

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Cluster is what the UI needs from Kubernetes besides the snapshot: listing
// any resource, reading objects, and the actions.
//
// Methods that change something take a Ref captured when the row was picked. A
// Cluster is tied to one context and switching context makes a new one, so an
// action confirmed on homelab can't run on another cluster because the user
// switched while the dialog was open.
type Cluster interface {
	Provider

	Context() string
	Namespace() string // "" means all namespaces

	// Contexts lists kubeconfig contexts and which one this Cluster is using.
	Contexts() (names []string, current string, err error)
	// Switch returns a Cluster for another context, scoped to all namespaces.
	Switch(context string) (Cluster, error)
	// Scoped returns a Cluster limited to one namespace ("" for all).
	Scoped(namespace string) Cluster

	// Resources lists every listable resource type the API server offers,
	// CRDs included.
	Resources(ctx context.Context) ([]Resource, error)
	// List returns kubectl-get style columns for any resource type.
	List(ctx context.Context, res Resource, namespace string) (Table, error)

	Describe(ctx context.Context, ref Ref) (string, error)
	// YAML renders the object. Secret values are masked unless reveal is set.
	YAML(ctx context.Context, ref Ref, reveal bool) (string, error)
	Containers(ctx context.Context, ref Ref) ([]Container, error)
	Logs(ctx context.Context, ref Ref, opts LogOptions) (io.ReadCloser, error)
	// Ports suggests forwardable ports for a pod, service or workload.
	Ports(ctx context.Context, ref Ref) ([]Port, error)

	Delete(ctx context.Context, ref Ref, force bool) error
	Restart(ctx context.Context, ref Ref) error
	Scale(ctx context.Context, ref Ref, replicas int32) error
	PortForward(ctx context.Context, ref Ref, local, remote int) (*Forward, error)

	// Cordon stops new pods from going to a node, or with false lets them
	// again.
	Cordon(ctx context.Context, node string, on bool) error
	// Drain asks every pod on a node to leave, once, except DaemonSet and
	// static pods, which stay. Call it again until nothing is left.
	Drain(ctx context.Context, node string) (DrainState, error)
	// NodeBoot says which boot of a node the API server has heard of, and
	// whether the node is Ready. A reboot changes the boot ID.
	NodeBoot(ctx context.Context, node string) (bootID string, ready bool, err error)

	// Command builds a kubectl command for things that need a real terminal: a
	// shell in a container, or $EDITOR on an object.
	Command(kind CommandKind, ref Ref, container string) (*exec.Cmd, error)
}

// DrainState is how far a drain has got.
type DrainState struct {
	Left int // pods still on the node, the ones on their way out included
	// Blocked is a pod that a PodDisruptionBudget keeps there for now, or "".
	Blocked string
}

// CommandKind selects what Cluster.Command builds.
type CommandKind int

const (
	CommandShell CommandKind = iota
	CommandEdit
)

// Hypervisor is the Proxmox side. Inventory comes through Fetch and these are
// the only actions. Delete, hard stop and console are left out on purpose, use
// the Proxmox UI for those.
type Hypervisor interface {
	Provider
	Power(ctx context.Context, vm VM, action PowerAction) (task string, err error)
	Describe(ctx context.Context, vm VM) (string, error)
	// Command builds an ssh command that runs a shell, the journal or top on
	// a guest. addr is an address already known for it, such as its
	// Kubernetes node's, or "".
	Command(ctx context.Context, vm VM, what GuestCommand, addr string) (*exec.Cmd, error)
}

// PowerAction is a graceful VM state change.
type PowerAction string

const (
	PowerStart    PowerAction = "start"
	PowerShutdown PowerAction = "shutdown" // ACPI, the guest decides
	PowerReboot   PowerAction = "reboot"
)

// Resource is one listable API resource type.
type Resource struct {
	Group      string
	Version    string
	Plural     string // "deployments"
	Singular   string // "deployment"
	Kind       string // "Deployment"
	Namespaced bool
	ShortNames []string
	Verbs      []string
}

// ID is the resource name kubectl always understands: "deployments.apps", or
// just "pods" for the core group.
func (r Resource) ID() string {
	if r.Group == "" {
		return r.Plural
	}
	return r.Plural + "." + r.Group
}

// Can reports whether the API server advertises a verb for the resource.
func (r Resource) Can(verb string) bool {
	for _, v := range r.Verbs {
		if v == verb {
			return true
		}
	}
	return false
}

// Ref identifies one Kubernetes object.
type Ref struct {
	Res       Resource
	Namespace string
	Name      string
}

func (r Ref) String() string {
	if r.Namespace == "" {
		return r.Res.ID() + "/" + r.Name
	}
	return r.Res.ID() + "/" + r.Namespace + "/" + r.Name
}

// Well-known resources the UI refers to directly. Group and version match what
// discovery returns, so a Ref built from these is the same as one from a listed
// row.
var (
	ResPods = Resource{Version: "v1", Plural: "pods", Singular: "pod", Kind: "Pod",
		Namespaced: true, ShortNames: []string{"po"},
		Verbs: []string{"get", "list", "delete"}}
	ResNodes = Resource{Version: "v1", Plural: "nodes", Singular: "node", Kind: "Node",
		ShortNames: []string{"no"}, Verbs: []string{"get", "list"}}
	ResNamespaces = Resource{Version: "v1", Plural: "namespaces", Singular: "namespace",
		Kind: "Namespace", ShortNames: []string{"ns"}, Verbs: []string{"get", "list"}}
	ResDeployments = Resource{Group: "apps", Version: "v1", Plural: "deployments",
		Singular: "deployment", Kind: "Deployment", Namespaced: true,
		ShortNames: []string{"deploy"}, Verbs: []string{"get", "list", "delete", "patch"}}
	ResStatefulSets = Resource{Group: "apps", Version: "v1", Plural: "statefulsets",
		Singular: "statefulset", Kind: "StatefulSet", Namespaced: true,
		ShortNames: []string{"sts"}, Verbs: []string{"get", "list", "delete", "patch"}}
	ResDaemonSets = Resource{Group: "apps", Version: "v1", Plural: "daemonsets",
		Singular: "daemonset", Kind: "DaemonSet", Namespaced: true,
		ShortNames: []string{"ds"}, Verbs: []string{"get", "list", "delete", "patch"}}
	ResServices = Resource{Version: "v1", Plural: "services", Singular: "service",
		Kind: "Service", Namespaced: true, ShortNames: []string{"svc"},
		Verbs: []string{"get", "list", "delete"}}
	ResSecrets = Resource{Version: "v1", Plural: "secrets", Singular: "secret",
		Kind: "Secret", Namespaced: true, Verbs: []string{"get", "list", "delete"}}
)

// WorkloadResource maps a Workload kind to its Resource.
func WorkloadResource(kind string) Resource {
	switch kind {
	case "StatefulSet":
		return ResStatefulSets
	case "DaemonSet":
		return ResDaemonSets
	default:
		return ResDeployments
	}
}

// Table is a resource listing with kubectl-get columns.
type Table struct {
	ResourceVersion string
	Columns         []string
	Rows            []Row
	More            bool // the server had more rows than were asked for
}

// Row is one object in a Table.
type Row struct {
	Ref    Ref
	Cells  []string // one per Table column
	Health Health
	// Selector is the pod selector of a workload or service, used to list its
	// pods.
	Selector map[string]string
}

// Container is one container of a pod, init containers included.
type Container struct {
	Name            string
	Image           string
	Init            bool
	Ready           bool
	State           string // "Running", "Waiting: CrashLoopBackOff", "Terminated: Completed"
	Health          Health
	Restarts        int32
	LastTermination string
	Ports           []Port
}

// Port is a forwardable port.
type Port struct {
	Name     string
	Port     int32
	Protocol string
}

// LogOptions mirrors the kubectl logs flags the log view exposes.
type LogOptions struct {
	Container  string
	Follow     bool
	Previous   bool
	Timestamps bool
	TailLines  int64
}

// Forward is a running port-forward. It only listens on 127.0.0.1, because
// ktrapp runs on a VM that the rest of the LAN can reach.
type Forward struct {
	ID      int
	Context string
	Target  Ref // what the user picked: a pod, service or workload
	Pod     Ref // the pod actually carrying the traffic
	Local   int
	Remote  int
	Started time.Time

	stop func()
	done chan struct{}

	mu  sync.Mutex
	err error
}

// NewForward is for adapters: stop must end the forward, and the adapter must
// call Finish exactly once when it does.
func NewForward(context string, target, pod Ref, local, remote int, stop func()) *Forward {
	return &Forward{
		Context: context, Target: target, Pod: pod, Local: local, Remote: remote,
		Started: time.Now(), stop: stop, done: make(chan struct{}),
	}
}

// Finish records how the forward ended.
func (f *Forward) Finish(err error) {
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
	close(f.done)
}

// Stop ends the forward and waits briefly for it to wind down.
func (f *Forward) Stop() {
	f.stop()
	select {
	case <-f.done:
	case <-time.After(2 * time.Second):
	}
}

// Active reports whether the forward is still running.
func (f *Forward) Active() bool {
	select {
	case <-f.done:
		return false
	default:
		return true
	}
}

// Err is why the forward stopped, if it stopped on its own.
func (f *Forward) Err() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

// Address is where to point a browser or client.
func (f *Forward) Address() string { return fmt.Sprintf("127.0.0.1:%d", f.Local) }

// ParsePortPair reads "8080:80", or "80" for the same port on both sides. Local
// ports below 1024 are refused because they need root.
func ParsePortPair(s string) (local, remote int, err error) {
	s = strings.TrimSpace(s)
	l, r, found := strings.Cut(s, ":")
	if !found {
		r = l
	}
	if local, err = parsePort(l); err != nil {
		return 0, 0, fmt.Errorf("local port: %w", err)
	}
	if remote, err = parsePort(r); err != nil {
		return 0, 0, fmt.Errorf("remote port: %w", err)
	}
	if local < 1024 {
		return 0, 0, fmt.Errorf("local port %d is privileged; pick one above 1023", local)
	}
	return local, remote, nil
}

func parsePort(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 5 {
		return 0, fmt.Errorf("%q is not a port", s)
	}
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("%q is not a port", s)
		}
		n = n*10 + int(c-'0')
	}
	if n < 1 || n > 65535 {
		return 0, fmt.Errorf("%d is out of range", n)
	}
	return n, nil
}

// SelectorMatches reports whether labels satisfy an equality selector.
func SelectorMatches(selector, labels map[string]string) bool {
	if len(selector) == 0 {
		return false
	}
	for k, v := range selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}
