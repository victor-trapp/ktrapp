// Package provider has the types that describe a lab and the code that fetches
// them.
//
// The UI only uses these types and interfaces, so it works the same with a real
// cluster, Proxmox, the demo data or any mix of them.
package provider

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Health is ok, warning, down or unknown. Each adapter maps its own states onto
// these, so the UI doesn't need to know Kubernetes phases or Proxmox VM states.
type Health int

const (
	HealthUnknown Health = iota
	HealthOK
	HealthWarning
	HealthDown
)

func (h Health) String() string {
	switch h {
	case HealthOK:
		return "ok"
	case HealthWarning:
		return "warn"
	case HealthDown:
		return "down"
	default:
		return "unknown"
	}
}

// Worst returns the more severe of two health values.
func Worst(a, b Health) Health {
	if rank(a) < rank(b) {
		return a
	}
	return b
}

// Host is a Proxmox node. It is called Host so it doesn't get mixed up with
// Kubernetes nodes, which usually run inside one.
type Host struct {
	Name    string
	Health  Health
	Status  string  // "online", "offline"
	CPU     float64 // 0..1 of MaxCPU
	MaxCPU  int
	Mem     int64
	MaxMem  int64
	Disk    int64 // root filesystem
	MaxDisk int64
	Uptime  time.Duration
	Storage []Storage
}

// Storage is one Proxmox storage pool on one host.
type Storage struct {
	Name   string
	Host   string
	Status string
	Used   int64
	Total  int64
}

// VM is a guest on a hypervisor, either a QEMU VM or an LXC container.
//
// A stopped VM is HealthUnknown and not HealthDown, because some of them are
// meant to be off.
type VM struct {
	ID      int
	Name    string
	Host    string // hypervisor it lives on
	Type    string // "qemu" or "lxc"
	Health  Health
	Status  string  // "running", "stopped", ...
	CPU     float64 // fraction of allocated CPU in use, 0..1
	MaxCPU  int
	Mem     int64 // bytes in use
	MaxMem  int64 // bytes allocated
	MaxDisk int64
	Uptime  time.Duration
	Tags    []string
	NetIn   int64
	NetOut  int64

	// KubeNode is the Kubernetes node this VM runs, matched by name in
	// Snapshot.Link.
	KubeNode string
}

// Node is a Kubernetes node.
type Node struct {
	Name          string
	Health        Health
	Status        string // "Ready", "NotReady", ...
	Roles         string // "control-plane", "worker"
	Version       string // kubelet version
	Internal      string // internal IP
	Created       time.Time
	Unschedulable bool
	Pressure      []string // MemoryPressure, DiskPressure, ... that are True
	OS            string
	Runtime       string
	Kernel        string

	// Usage comes from metrics.k8s.io and is absent without metrics-server.
	HasMetrics bool
	CPUUsed    int64 // millicores
	CPUAlloc   int64 // millicores
	MemUsed    int64 // bytes
	MemAlloc   int64 // bytes

	// VM is "host/vmid" of the guest this node runs in, filled by Link.
	VM string
}

// Pod is one workload instance.
type Pod struct {
	ResourceVersion string
	Namespace       string
	Name            string
	Health          Health
	Status          string // what kubectl's STATUS column would say
	Phase           string
	ReadyN          int
	TotalN          int
	Restarts        int32
	Node            string
	IP              string
	Created         time.Time
	Owner           string // "ReplicaSet/web-api-7d4c9f8b6"
	Labels          map[string]string

	Containers       []string
	DefaultContainer string

	// Waiting is the reason a container is not running, e.g. CrashLoopBackOff.
	Waiting        string
	WaitingMessage string

	// NotReadySince is when the Ready condition last went False. Zero when the
	// pod is ready.
	NotReadySince time.Time

	// LastTermination describes the most recent container exit, e.g.
	// "OOMKilled (exit 137)", with LastTerminatedAt saying when.
	LastTermination  string
	LastTerminatedAt time.Time

	HasMetrics bool
	CPU        int64 // millicores
	Mem        int64 // bytes
	CPUReq     int64
	CPULim     int64
	MemReq     int64
	MemLim     int64
}

// Ready renders the familiar "1/2".
func (p Pod) Ready() string { return itoa(p.ReadyN) + "/" + itoa(p.TotalN) }

// Workload is a Deployment, StatefulSet or DaemonSet, summarised.
type Workload struct {
	Kind      string // "Deployment", "StatefulSet", "DaemonSet"
	Namespace string
	Name      string
	Health    Health
	Desired   int32
	Ready     int32
	Available int32
	Updated   int32
	Reason    string // why it is unhealthy, when it is
	Created   time.Time
	Selector  map[string]string
}

// Event is a Kubernetes event.
type Event struct {
	UID       string // the Event object's own UID: stable identity across refreshes
	Namespace string
	Type      string // "Normal" | "Warning"
	Reason    string
	Kind      string // kind of the involved object
	Name      string // name of the involved object
	Message   string
	Count     int32
	Last      time.Time
}

// Object renders "pod/name" the way kubectl does.
func (e Event) Object() string { return strings.ToLower(e.Kind) + "/" + e.Name }

// Severity orders alerts.
type Severity int

const (
	SeverityInfo Severity = iota
	SeverityWarning
	SeverityCritical
)

func (s Severity) String() string {
	switch s {
	case SeverityCritical:
		return "critical"
	case SeverityWarning:
		return "warning"
	default:
		return "info"
	}
}

// Alert is a problem someone should look at. Most come from package alert.
// Alertmanager's arrive in Snapshot.Alerts already filled in.
type Alert struct {
	Severity Severity
	Source   string // "kubernetes", "proxmox", "alertmanager", "ktrapp"
	Rule     string // "PodCrashLooping", "HostMemoryHigh", ...
	Subject  string // "pod demo-lab/web-api-6b9977c5f-2lm8d"
	Summary  string
	Since    time.Time
	Target   Target
}

// Target says what an alert is about, so the UI can jump to it.
type Target struct {
	Kind      string // "pod", "node", "vm", "host", "deployment", ...
	Namespace string
	Name      string
	Host      string // for vm and host targets
	VMID      int
}

// Meta describes where a snapshot came from.
type Meta struct {
	KubeContext   string
	KubeVersion   string
	Namespace     string // empty means all namespaces
	KubeMetrics   bool
	PodsOnly      bool // focused watch, other cluster alerts are not evaluated
	WatchStale    bool // a watch disconnected or the account has only list access
	CachedMetrics bool
	MetricsAt     time.Time
	ProxmoxName   string
	PVEVersion    string
	TLSUnverified bool // Proxmox certificate checking is off
}

// Snapshot is everything one refresh collects.
//
// Errors are part of it, so when Proxmox is down the Kubernetes views still
// have their data and the failure is shown next to it.
type Snapshot struct {
	Hosts     []Host
	VMs       []VM
	Nodes     []Node
	Pods      []Pod
	Workloads []Workload
	Events    []Event
	Alerts    []Alert // from external alert sources only
	Errors    []error
	Meta      Meta
	TakenAt   time.Time
}

// Merge adds another snapshot to this one. Combine uses it to put the providers
// together.
func (s *Snapshot) Merge(other Snapshot) {
	s.Hosts = append(s.Hosts, other.Hosts...)
	s.VMs = append(s.VMs, other.VMs...)
	s.Nodes = append(s.Nodes, other.Nodes...)
	s.Pods = append(s.Pods, other.Pods...)
	s.Workloads = append(s.Workloads, other.Workloads...)
	s.Events = append(s.Events, other.Events...)
	s.Alerts = append(s.Alerts, other.Alerts...)
	s.Errors = append(s.Errors, other.Errors...)
	s.Meta.merge(other.Meta)
}

func (m *Meta) merge(o Meta) {
	if o.KubeContext != "" {
		m.KubeContext, m.KubeVersion, m.Namespace = o.KubeContext, o.KubeVersion, o.Namespace
		m.KubeMetrics = o.KubeMetrics
		m.PodsOnly, m.WatchStale = o.PodsOnly, o.WatchStale
		m.CachedMetrics, m.MetricsAt = o.CachedMetrics, o.MetricsAt
	}
	if o.ProxmoxName != "" {
		m.ProxmoxName, m.PVEVersion, m.TLSUnverified = o.ProxmoxName, o.PVEVersion, o.TLSUnverified
	}
}

// Provider is a source of lab state.
type Provider interface {
	// Name identifies the source in the UI, e.g. "homelab" or "fixtures".
	Name() string

	// Fetch collects everything in one pass. It must respect ctx, so a hung API
	// can't block the refresh.
	Fetch(ctx context.Context) Snapshot
}

// Combine merges what each source returned, in the given order, then links and
// sorts the result. The inputs are not modified, so one source can be replaced
// and the rest combined again. TakenAt is the oldest input's.
func Combine(parts ...Snapshot) Snapshot {
	var out Snapshot
	for _, p := range parts {
		out.Merge(p)
		if out.TakenAt.IsZero() || p.TakenAt.Before(out.TakenAt) {
			out.TakenAt = p.TakenAt
		}
	}
	out.Prepare()
	return out
}

// Prepare links and sorts a merged snapshot. Call it once per refresh, after
// every provider has contributed.
func (s *Snapshot) Prepare() {
	s.Link()
	s.Sort()
}

// Link joins VMs to the Kubernetes nodes running in them.
//
// It goes by name: the VM k8s-cp-01 is the node k8s-cp-01, which is
// what cloud-init and Talos do by default. Matching on IP would need the QEMU
// guest agent on every VM. Anything that doesn't match exactly is left
// unlinked.
func (s *Snapshot) Link() {
	byName := make(map[string]int, len(s.Nodes))
	for i, n := range s.Nodes {
		byName[linkKey(n.Name)] = i
	}
	for i := range s.VMs {
		vm := &s.VMs[i]
		vm.KubeNode = ""
		if j, ok := byName[linkKey(vm.Name)]; ok {
			vm.KubeNode = s.Nodes[j].Name
			s.Nodes[j].VM = vm.Host + "/" + itoa(vm.ID)
		}
	}
}

// linkKey normalises a machine name: case-insensitive, without a domain.
func linkKey(name string) string {
	name = strings.ToLower(name)
	if i := strings.IndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	return name
}

// rank puts the worst health first.
func rank(h Health) int {
	switch h {
	case HealthDown:
		return 0
	case HealthWarning:
		return 1
	case HealthUnknown:
		return 2
	default:
		return 3
	}
}

// Sort puts a snapshot in display order. It is done here and not in the
// adapters, so the demo and the real lab sort the same way.
func (s *Snapshot) Sort() {
	sort.SliceStable(s.Hosts, func(i, j int) bool { return s.Hosts[i].Name < s.Hosts[j].Name })

	sort.SliceStable(s.VMs, func(i, j int) bool {
		a, b := s.VMs[i], s.VMs[j]
		if a.Health != b.Health {
			return rank(a.Health) < rank(b.Health)
		}
		return a.Name < b.Name
	})

	sort.SliceStable(s.Nodes, func(i, j int) bool {
		a, b := s.Nodes[i], s.Nodes[j]
		if a.Health != b.Health {
			return rank(a.Health) < rank(b.Health)
		}
		return a.Name < b.Name
	})

	sort.SliceStable(s.Pods, func(i, j int) bool {
		a, b := s.Pods[i], s.Pods[j]
		if a.Health != b.Health {
			return rank(a.Health) < rank(b.Health)
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})

	sort.SliceStable(s.Workloads, func(i, j int) bool {
		a, b := s.Workloads[i], s.Workloads[j]
		if a.Health != b.Health {
			return rank(a.Health) < rank(b.Health)
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.Name < b.Name
	})

	// Events are chronological: newest first, regardless of severity.
	sort.SliceStable(s.Events, func(i, j int) bool { return s.Events[i].Last.After(s.Events[j].Last) })
}

func itoa(n int) string { return strconv.Itoa(n) }
