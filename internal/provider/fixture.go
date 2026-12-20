package provider

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// Fixture is a made-up lab in memory: two Proxmox hosts, and a cluster running
// in two of their VMs.
//
// It is used by --demo and by the tests. Some things in it are broken on
// purpose, so the warning states get seen too. Actions work on it: delete a pod
// and its Deployment replaces it, shut a VM down and it stops.
type Fixture struct {
	mu        sync.Mutex
	hosts     []Host
	vms       []VM
	nodes     []Node
	pods      []Pod
	workloads []Workload
	events    []Event
	secrets   map[string]map[string]string // ns/name -> data
	nextID    int
}

// FixtureCluster and FixtureHypervisor are the two halves of a Fixture. They go
// in the same slots as the real adapters.
type FixtureCluster struct {
	f         *Fixture
	namespace string
}

type FixtureHypervisor struct{ f *Fixture }

func (f *Fixture) Cluster() *FixtureCluster       { return &FixtureCluster{f: f} }
func (f *Fixture) Hypervisor() *FixtureHypervisor { return &FixtureHypervisor{f: f} }

const (
	gib = int64(1) << 30
	mib = int64(1) << 20
)

func ago(d time.Duration) time.Time { return time.Now().Add(-d) }

// NewFixture builds the demo lab.
func NewFixture() *Fixture {
	day := 24 * time.Hour
	f := &Fixture{secrets: map[string]map[string]string{}}

	f.hosts = []Host{
		{Name: "pve1", Status: "online", Health: HealthOK, CPU: 0.22, MaxCPU: 8,
			Mem: 14_100 * mib, MaxMem: 15_488 * mib, Disk: 13 * gib, MaxDisk: 94 * gib, Uptime: 84 * time.Minute,
			Storage: []Storage{
				{Name: "local", Host: "pve1", Status: "available", Used: 13 * gib, Total: 94 * gib},
				{Name: "local-lvm", Host: "pve1", Status: "available", Used: 142 * gib, Total: 349 * gib},
			}},
		{Name: "pve2", Status: "online", Health: HealthOK, CPU: 0.04, MaxCPU: 12,
			Mem: 7 * gib, MaxMem: 15_700 * mib, Disk: 7 * gib, MaxDisk: 94 * gib, Uptime: 55 * day,
			Storage: []Storage{
				{Name: "local", Host: "pve2", Status: "available", Used: 7 * gib, Total: 94 * gib},
				{Name: "local-lvm", Host: "pve2", Status: "available", Used: 702 * gib, Total: 794 * gib},
			}},
	}

	f.vms = []VM{
		{ID: 101, Name: "bastion", Host: "pve1", Type: "qemu", Status: "running", CPU: 0.19, MaxCPU: 4,
			Mem: 2_822 * mib, MaxMem: 4 * gib, MaxDisk: 150 * gib, Uptime: 68 * time.Minute,
			Tags: []string{"control", "jump-host", "lab"}},
		{ID: 102, Name: "k8s-cp-01", Host: "pve1", Type: "qemu", Status: "running", CPU: 0.32, MaxCPU: 2,
			Mem: 3_418 * mib, MaxMem: 4 * gib, MaxDisk: 40 * gib, Uptime: 84 * time.Minute,
			Tags: []string{"control-plane", "kubernetes", "lab"}},
		{ID: 103, Name: "k8s-worker-01", Host: "pve1", Type: "qemu", Status: "running", CPU: 0.12, MaxCPU: 2,
			Mem: 3_092 * mib, MaxMem: 4 * gib, MaxDisk: 40 * gib, Uptime: 84 * time.Minute,
			Tags: []string{"kubernetes", "lab", "worker"}},
		{ID: 201, Name: "ci-runner", Host: "pve2", Type: "qemu", Status: "running", CPU: 0.01, MaxCPU: 2,
			Mem: 2_615 * mib, MaxMem: 4 * gib, MaxDisk: 40 * gib, Uptime: 12 * day,
			Tags: []string{"ci", "lab"}},
		{ID: 202, Name: "edge-cp-01", Host: "pve2", Type: "qemu", Status: "running", CPU: 0.09, MaxCPU: 1,
			Mem: 1_868 * mib, MaxMem: 2 * gib, MaxDisk: 50 * gib, Uptime: 12 * day,
			Tags: []string{"control-plane", "edge", "lab"}},
		{ID: 203, Name: "edge-worker-01", Host: "pve2", Type: "qemu", Status: "stopped", MaxCPU: 2,
			MaxMem: 2 * gib, MaxDisk: 50 * gib, Tags: []string{"edge", "lab", "worker"}},
		{ID: 204, Name: "staging", Host: "pve2", Type: "qemu", Status: "paused", MaxCPU: 2,
			Mem: 1_200 * mib, MaxMem: 4 * gib, MaxDisk: 40 * gib, Tags: []string{"lab", "staging"}},
		{ID: 210, Name: "dns", Host: "pve2", Type: "lxc", Status: "running", CPU: 0.02, MaxCPU: 1,
			Mem: 180 * mib, MaxMem: 512 * mib, MaxDisk: 8 * gib, Uptime: 55 * day, Tags: []string{"dns", "lab"}},
	}
	for i := range f.vms {
		f.vms[i].Health = vmHealth(f.vms[i].Status)
	}

	f.nodes = []Node{
		{Name: "k8s-cp-01", Health: HealthOK, Status: "Ready", Roles: "control-plane", Version: "v1.36.7",
			Internal: "10.0.0.21", Created: ago(12 * day), OS: "Ubuntu 24.04.3 LTS", Runtime: "containerd://2.1.4-k3s1",
			Kernel: "6.8.0-85-generic", HasMetrics: true, CPUUsed: 647, CPUAlloc: 2000, MemUsed: 2_379 * mib, MemAlloc: 3_840 * mib},
		{Name: "k8s-worker-01", Health: HealthOK, Status: "Ready", Roles: "worker", Version: "v1.36.7",
			Internal: "10.0.0.22", Created: ago(12 * day), OS: "Ubuntu 24.04.3 LTS", Runtime: "containerd://2.1.4-k3s1",
			Kernel: "6.8.0-85-generic", HasMetrics: true, CPUUsed: 412, CPUAlloc: 2000, MemUsed: 2_267 * mib, MemAlloc: 3_840 * mib},
	}

	cp, wk := "k8s-cp-01", "k8s-worker-01"
	type podSpec struct {
		ns, name, owner, node string
		age                   time.Duration
		cpu, mem              int64
		containers            []string
		mutate                func(*Pod)
	}
	specs := []podSpec{
		{"argocd", "argocd-application-controller-0", "StatefulSet/argocd-application-controller", wk, 9 * day, 38, 210, nil, nil},
		{"argocd", "argocd-redis-b5c67fddd-rwd7m", "ReplicaSet/argocd-redis-b5c67fddd", wk, 11 * day, 4, 12, nil, nil},
		{"argocd", "argocd-repo-server-64f5889794-rg6tq", "ReplicaSet/argocd-repo-server-64f5889794", wk, 9 * day, 6, 64, nil, nil},
		{"argocd", "argocd-server-5b44fc6d4-7w964", "ReplicaSet/argocd-server-5b44fc6d4", cp, 9 * day, 3, 48, nil, nil},
		{"guestbook", "guestbook-8495b5f7cd-89mzh", "ReplicaSet/guestbook-8495b5f7cd", wk, 10 * day, 2, 38, nil, nil},
		{"external-secrets", "external-secrets-7fc64596f5-9gjlw", "ReplicaSet/external-secrets-7fc64596f5", cp, 9 * day, 3, 41, nil, nil},
		{"external-secrets", "external-secrets-webhook-6d8c7b5d9-kq2xv", "ReplicaSet/external-secrets-webhook-6d8c7b5d9", wk, 9 * day, 1, 22, nil, nil},
		{"falco", "falco-pbhnx", "DaemonSet/falco", cp, 9 * day, 31, 96, []string{"falco", "falcoctl-artifact-follow"}, nil},
		{"falco", "falco-x7d2m", "DaemonSet/falco", wk, 9 * day, 28, 92, []string{"falco", "falcoctl-artifact-follow"}, nil},
		{"falco", "falco-falcosidekick-cb8bdf58b-69c4p", "ReplicaSet/falco-falcosidekick-cb8bdf58b", wk, 9 * day, 1, 14, nil, nil},
		{"falco", "falco-falcosidekick-ui-6b75bb5495-tz8wq", "ReplicaSet/falco-falcosidekick-ui-6b75bb5495", wk, 9 * day, 1, 18, nil, nil},
		{"kube-system", "coredns-7db6d8ff4d-nk8wz", "ReplicaSet/coredns-7db6d8ff4d", cp, 12 * day, 4, 21, nil, nil},
		{"kube-system", "local-path-provisioner-6795b5f9d8-2hn8c", "ReplicaSet/local-path-provisioner-6795b5f9d8", cp, 12 * day, 1, 9, nil, nil},
		{"kube-system", "metrics-server-5985cbc9d7-v6x4k", "ReplicaSet/metrics-server-5985cbc9d7", cp, 12 * day, 9, 26, nil, nil},
		{"traefik", "traefik-6f7d8c9b5-m2kfx", "ReplicaSet/traefik-6f7d8c9b5", wk, 10 * day, 2, 34, nil, nil},
		{"data", "redis-0", "StatefulSet/redis", wk, 12 * day, 3, 11, nil, nil},
		{"sandbox", "nginx-7c79c4bf97-tl5w2", "ReplicaSet/nginx-7c79c4bf97", wk, 12 * day, 0, 4, nil, nil},
		{"production", "web-5d9f7b8c6d-4xk2p", "ReplicaSet/web-5d9f7b8c6d", wk, 8 * day, 12, 88, nil, nil},
		{"production", "web-5d9f7b8c6d-9qwer", "ReplicaSet/web-5d9f7b8c6d", cp, 8 * day, 10, 91, nil, nil},
		{"production", "api-7b6c5d4f3-hh2lm", "ReplicaSet/api-7b6c5d4f3", wk, 8 * day, 64, 402, nil, func(p *Pod) {
			p.Restarts = 2
			p.LastTermination, p.LastTerminatedAt = "OOMKilled (exit 137)", ago(18*time.Minute)
			p.MemLim = 512 * mib
		}},
		{"production", "web-6c4b9d7f8-zz9kp", "ReplicaSet/web-6c4b9d7f8", wk, 21 * time.Minute, 0, 0, nil, func(p *Pod) {
			p.Phase, p.Status, p.ReadyN = "Pending", "ImagePullBackOff", 0
			p.Waiting = "ImagePullBackOff"
			p.WaitingMessage = `Back-off pulling image "ghcr.io/example/web:v2.4.0-rc1"`
			p.NotReadySince = ago(21 * time.Minute)
			p.HasMetrics = false
		}},
		{"reporting", "reports-757b4fff7-fvf2v", "ReplicaSet/reports-757b4fff7", wk, 12 * day, 0, 0, nil, func(p *Pod) {
			p.Status, p.ReadyN, p.Restarts = "CrashLoopBackOff", 0, 3581
			p.Waiting = "CrashLoopBackOff"
			p.WaitingMessage = "back-off 5m0s restarting failed container=reports"
			p.LastTermination, p.LastTerminatedAt = "Error (exit 1)", ago(3*time.Minute)
			p.NotReadySince = ago(12 * day)
		}},
		{"vault", "vault-0", "StatefulSet/vault", cp, 10 * day, 7, 96, nil, func(p *Pod) {
			p.ReadyN = 0
			p.NotReadySince = ago(86 * time.Minute)
		}},
		{"batch", "memory-hog-5c8d7f6b9-8m2kd", "ReplicaSet/memory-hog-5c8d7f6b9", "", 14 * time.Minute, 0, 0, nil, func(p *Pod) {
			p.Phase, p.Status, p.ReadyN = "Pending", "Pending", 0
			p.NotReadySince = ago(14 * time.Minute)
			p.MemReq = 6 * gib
			p.HasMetrics = false
		}},
	}

	for _, s := range specs {
		containers := s.containers
		if containers == nil {
			containers = []string{containerName(s.name)}
		}
		p := Pod{
			Namespace: s.ns, Name: s.name, Owner: s.owner, Node: s.node, Created: ago(s.age),
			Phase: "Running", Status: "Running", ReadyN: len(containers), TotalN: len(containers),
			Containers: containers, DefaultContainer: containers[0],
			IP:         fmt.Sprintf("10.42.%d.%d", 1+len(s.name)%2, 10+len(s.name)*3%240),
			Labels:     map[string]string{"app.kubernetes.io/name": appName(s.owner)},
			HasMetrics: true, CPU: s.cpu, Mem: s.mem * mib,
			CPUReq: 50, MemReq: 64 * mib,
		}
		if s.node == "" {
			p.IP = ""
		}
		if s.mutate != nil {
			s.mutate(&p)
		}
		p.Health = fixturePodHealth(p)
		f.pods = append(f.pods, p)
	}

	f.workloads = []Workload{
		{Kind: "StatefulSet", Namespace: "argocd", Name: "argocd-application-controller", Desired: 1},
		{Kind: "Deployment", Namespace: "argocd", Name: "argocd-redis", Desired: 1},
		{Kind: "Deployment", Namespace: "argocd", Name: "argocd-repo-server", Desired: 1},
		{Kind: "Deployment", Namespace: "argocd", Name: "argocd-server", Desired: 1},
		{Kind: "Deployment", Namespace: "guestbook", Name: "guestbook", Desired: 1},
		{Kind: "Deployment", Namespace: "external-secrets", Name: "external-secrets", Desired: 1},
		{Kind: "Deployment", Namespace: "external-secrets", Name: "external-secrets-webhook", Desired: 1},
		{Kind: "DaemonSet", Namespace: "falco", Name: "falco", Desired: 2},
		{Kind: "Deployment", Namespace: "falco", Name: "falco-falcosidekick", Desired: 1},
		{Kind: "Deployment", Namespace: "falco", Name: "falco-falcosidekick-ui", Desired: 1},
		{Kind: "Deployment", Namespace: "kube-system", Name: "coredns", Desired: 1},
		{Kind: "Deployment", Namespace: "kube-system", Name: "local-path-provisioner", Desired: 1},
		{Kind: "Deployment", Namespace: "kube-system", Name: "metrics-server", Desired: 1},
		{Kind: "Deployment", Namespace: "traefik", Name: "traefik", Desired: 1},
		{Kind: "StatefulSet", Namespace: "data", Name: "redis", Desired: 1},
		{Kind: "Deployment", Namespace: "sandbox", Name: "nginx", Desired: 1},
		{Kind: "Deployment", Namespace: "production", Name: "web", Desired: 3},
		{Kind: "Deployment", Namespace: "production", Name: "api", Desired: 1},
		{Kind: "Deployment", Namespace: "reporting", Name: "reports", Desired: 1},
		{Kind: "StatefulSet", Namespace: "vault", Name: "vault", Desired: 1},
		{Kind: "Deployment", Namespace: "batch", Name: "memory-hog", Desired: 1},
	}
	for i := range f.workloads {
		w := &f.workloads[i]
		w.Created = ago(10 * day)
		w.Selector = map[string]string{"app.kubernetes.io/name": w.Name}
	}

	f.events = []Event{
		{Namespace: "reporting", Type: "Warning", Reason: "BackOff", Kind: "Pod", Name: "reports-757b4fff7-fvf2v",
			Message: "Back-off restarting failed container reports in pod reports-757b4fff7-fvf2v", Count: 3581, Last: ago(40 * time.Second)},
		{Namespace: "vault", Type: "Warning", Reason: "Unhealthy", Kind: "Pod", Name: "vault-0",
			Message: "Readiness probe failed: Key Value --- ----- Seal Type shamir Sealed true", Count: 517, Last: ago(65 * time.Second)},
		{Namespace: "batch", Type: "Warning", Reason: "FailedScheduling", Kind: "Pod", Name: "memory-hog-5c8d7f6b9-8m2kd",
			Message: "0/2 nodes are available: 2 Insufficient memory. preemption: 0/2 nodes are available: 2 No preemption victims found for incoming pod.",
			Count:   9, Last: ago(2 * time.Minute)},
		{Namespace: "production", Type: "Warning", Reason: "Failed", Kind: "Pod", Name: "web-6c4b9d7f8-zz9kp",
			Message: `Failed to pull image "ghcr.io/example/web:v2.4.0-rc1": not found`, Count: 7, Last: ago(3 * time.Minute)},
		{Namespace: "production", Type: "Normal", Reason: "ScalingReplicaSet", Kind: "Deployment", Name: "web",
			Message: "Scaled up replica set web-6c4b9d7f8 from 0 to 1", Count: 1, Last: ago(21 * time.Minute)},
		{Namespace: "production", Type: "Warning", Reason: "OOMKilling", Kind: "Node", Name: wk,
			Message: "Memory cgroup out of memory: Killed process 31337 (api)", Count: 1, Last: ago(18 * time.Minute)},
		{Namespace: "argocd", Type: "Normal", Reason: "ResourceUpdated", Kind: "Application", Name: "guestbook",
			Message: "Updated sync status: Synced -> Synced", Count: 3, Last: ago(30 * time.Minute)},
		{Namespace: "default", Type: "Normal", Reason: "NodeReady", Kind: "Node", Name: cp,
			Message: "Node k8s-cp-01 status is now: NodeReady", Count: 1, Last: ago(83 * time.Minute)},
	}

	f.secrets["production/db-credentials"] = map[string]string{"username": "app", "password": "correct-horse-battery-staple"}
	f.secrets["vault/vault-unseal"] = map[string]string{"key1": "demo-unseal-key-not-real"}

	return f
}

func containerName(pod string) string {
	parts := strings.Split(pod, "-")
	switch {
	case len(parts) > 2:
		return strings.Join(parts[:len(parts)-2], "-")
	case len(parts) == 2 && len(parts[1]) <= 2:
		return parts[0]
	default:
		return pod
	}
}

func appName(owner string) string {
	_, name, _ := strings.Cut(owner, "/")
	if strings.HasPrefix(owner, "ReplicaSet/") {
		if i := strings.LastIndexByte(name, '-'); i > 0 {
			name = name[:i]
		}
	}
	return name
}

func fixturePodHealth(p Pod) Health {
	switch {
	case IsBadWaiting(p.Waiting):
		return HealthDown
	case p.Phase == "Pending", p.ReadyN < p.TotalN:
		return HealthWarning
	default:
		return HealthOK
	}
}

// --- Snapshot ---------------------------------------------------------------

func (c *FixtureCluster) Name() string { return "homelab (demo)" }

func (c *FixtureCluster) Fetch(ctx context.Context) Snapshot {
	// Honour cancellation like the real adapters do.
	if err := ctx.Err(); err != nil {
		return Snapshot{Errors: []error{err}, TakenAt: time.Now()}
	}
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settle()

	snap := Snapshot{TakenAt: time.Now()}
	snap.Meta = Meta{KubeContext: "homelab (demo)", KubeVersion: "v1.36.7", Namespace: c.namespace, KubeMetrics: true}

	// Vary usage a little so the demo doesn't look frozen.
	t := float64(time.Now().UnixMilli()) / 9000
	for _, n := range f.nodes {
		n.CPUUsed = int64(float64(n.CPUUsed) * (1 + 0.18*math.Sin(t+float64(len(n.Name)))))
		snap.Nodes = append(snap.Nodes, n)
	}
	for _, p := range f.pods {
		if c.namespace != "" && p.Namespace != c.namespace {
			continue
		}
		if p.HasMetrics {
			p.CPU = int64(float64(p.CPU) * (1 + 0.25*math.Sin(t+float64(len(p.Name)))))
		}
		snap.Pods = append(snap.Pods, p)
	}
	for _, w := range f.workloads {
		if c.namespace != "" && w.Namespace != c.namespace {
			continue
		}
		w.Ready, w.Available, w.Updated = 0, 0, 0
		for _, p := range f.pods {
			if p.Namespace == w.Namespace && appName(p.Owner) == w.Name && p.ReadyN == p.TotalN && p.Phase == "Running" {
				w.Ready++
			}
		}
		w.Available, w.Updated = w.Ready, w.Ready
		w.Health, w.Reason = replicaHealth(w.Desired, w.Ready)
		snap.Workloads = append(snap.Workloads, w)
	}
	for _, e := range f.events {
		if c.namespace != "" && e.Namespace != c.namespace {
			continue
		}
		snap.Events = append(snap.Events, e)
	}
	return snap
}

// settle moves the fake controllers along: pods created by an action become
// ready after a few seconds.
func (f *Fixture) settle() {
	for i := range f.pods {
		p := &f.pods[i]
		if p.Phase == "Pending" && p.Status == "ContainerCreating" && time.Since(p.Created) > 4*time.Second {
			p.Phase, p.Status, p.ReadyN, p.Waiting = "Running", "Running", p.TotalN, ""
			p.NotReadySince = time.Time{}
			p.HasMetrics, p.CPU, p.Mem = true, 3, 40*mib
			p.Health = fixturePodHealth(*p)
		}
	}
}

func (h *FixtureHypervisor) Name() string { return "proxmox 10.0.0.10 (demo)" }

func (h *FixtureHypervisor) Fetch(ctx context.Context) Snapshot {
	if err := ctx.Err(); err != nil {
		return Snapshot{Errors: []error{err}, TakenAt: time.Now()}
	}
	f := h.f
	f.mu.Lock()
	defer f.mu.Unlock()

	snap := Snapshot{TakenAt: time.Now()}
	snap.Meta.ProxmoxName = h.Name()
	snap.Meta.PVEVersion = "8.4.6"
	snap.Hosts = append(snap.Hosts, f.hosts...)
	t := float64(time.Now().UnixMilli()) / 7000
	for _, vm := range f.vms {
		if vm.Status == "running" {
			vm.CPU = math.Max(0, vm.CPU*(1+0.3*math.Sin(t+float64(vm.ID))))
		}
		snap.VMs = append(snap.VMs, vm)
	}
	return snap
}

// --- Hypervisor actions -----------------------------------------------------

func (h *FixtureHypervisor) Power(ctx context.Context, vm VM, action PowerAction) (string, error) {
	f := h.f
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.vms {
		v := &f.vms[i]
		if v.ID != vm.ID || v.Host != vm.Host {
			continue
		}
		switch action {
		case PowerStart:
			if v.Status == "running" {
				return "", fmt.Errorf("VM %d is already running", v.ID)
			}
			v.Status, v.Uptime, v.CPU = "running", 0, 0.05
		case PowerShutdown:
			if v.Status != "running" {
				return "", fmt.Errorf("VM %d is not running", v.ID)
			}
			v.Status, v.Uptime, v.CPU, v.Mem = "stopped", 0, 0, 0
		case PowerReboot:
			if v.Status != "running" {
				return "", fmt.Errorf("VM %d is not running", v.ID)
			}
			v.Uptime = 0
		default:
			return "", fmt.Errorf("unsupported action %q", action)
		}
		v.Health = vmHealth(v.Status)
		return fmt.Sprintf("UPID:%s:demo:qm%s:%d:root@pam!ktrapp:", v.Host, action, v.ID), nil
	}
	return "", fmt.Errorf("VM %d not found", vm.ID)
}

func (h *FixtureHypervisor) Describe(ctx context.Context, vm VM) (string, error) {
	cfg := map[string]any{
		"name": vm.Name, "cores": vm.MaxCPU, "memory": vm.MaxMem / mib, "ostype": "l26",
		"scsi0": fmt.Sprintf("local-lvm:vm-%d-disk-0,size=%dG", vm.ID, vm.MaxDisk/gib),
		"net0":  "virtio=BC:24:11:5E:9A:" + fmt.Sprintf("%02X", vm.ID%256) + ",bridge=vmbr0",
		"agent": "1", "boot": "order=scsi0", "tags": strings.Join(vm.Tags, ";"),
		"cipassword": "**********", "ciuser": "demo",
		"sshkeys": "ssh-ed25519%20AAAAC3NzaC1lZDI1NTE5AAAAIDemo%20demo%40laptop",
	}
	if vm.Type == "lxc" {
		cfg = map[string]any{"hostname": vm.Name, "cores": vm.MaxCPU, "memory": vm.MaxMem / mib,
			"rootfs": fmt.Sprintf("local-lvm:vm-%d-disk-0,size=%dG", vm.ID, vm.MaxDisk/gib), "unprivileged": 1}
	}
	return renderGuest(vm, cfg, map[string]any{"qmpstatus": vm.Status, "ha": map[string]any{"managed": 0}}), nil
}

// Command runs a harmless local stand-in that says where ssh would go. Names
// are passed as arguments and never put into the script text.
func (h *FixtureHypervisor) Command(ctx context.Context, vm VM, what GuestCommand, addr string) (*exec.Cmd, error) {
	login := Login{Addr: addr, User: "demo"}
	if vm.Type == "lxc" {
		login.User = "root"
	}
	if login.Addr == "" {
		login.Addr = vm.Name
	}
	script := `printf '\n  ktrapp demo: this is where the %s on %s would open, over ssh %s@%s.\n\n  press enter to go back ' "$1" "$2" "$3" "$4"; read -r _`
	return exec.Command("sh", "-c", script, "ktrapp-demo", what.String(), vm.Name, login.User, login.Addr), nil
}

// --- Cluster ----------------------------------------------------------------

func (c *FixtureCluster) Context() string   { return "homelab (demo)" }
func (c *FixtureCluster) Namespace() string { return c.namespace }

func (c *FixtureCluster) Contexts() ([]string, string, error) {
	return []string{"edge", "homelab (demo)", "staging"}, "homelab (demo)", nil
}

func (c *FixtureCluster) Switch(name string) (Cluster, error) {
	if name == c.Context() {
		return &FixtureCluster{f: c.f}, nil
	}
	return nil, fmt.Errorf("demo mode has only one cluster; %q is unreachable", name)
}

func (c *FixtureCluster) Scoped(ns string) Cluster { return &FixtureCluster{f: c.f, namespace: ns} }

var (
	resConfigMaps = Resource{Version: "v1", Plural: "configmaps", Singular: "configmap", Kind: "ConfigMap",
		Namespaced: true, ShortNames: []string{"cm"}, Verbs: []string{"get", "list", "delete"}}
	resEvents = Resource{Version: "v1", Plural: "events", Singular: "event", Kind: "Event",
		Namespaced: true, ShortNames: []string{"ev"}, Verbs: []string{"get", "list"}}
	resReplicaSets = Resource{Group: "apps", Version: "v1", Plural: "replicasets", Singular: "replicaset",
		Kind: "ReplicaSet", Namespaced: true, ShortNames: []string{"rs"}, Verbs: []string{"get", "list", "delete", "patch"}}
	resPVCs = Resource{Version: "v1", Plural: "persistentvolumeclaims", Singular: "persistentvolumeclaim",
		Kind: "PersistentVolumeClaim", Namespaced: true, ShortNames: []string{"pvc"}, Verbs: []string{"get", "list", "delete"}}
	resArgoApps = Resource{Group: "argoproj.io", Version: "v1alpha1", Plural: "applications", Singular: "application",
		Kind: "Application", Namespaced: true, ShortNames: []string{"app", "apps"}, Verbs: []string{"get", "list", "delete", "patch"}}
	resExternalSecrets = Resource{Group: "external-secrets.io", Version: "v1", Plural: "externalsecrets",
		Singular: "externalsecret", Kind: "ExternalSecret", Namespaced: true, ShortNames: []string{"es"},
		Verbs: []string{"get", "list", "delete"}}
)

func (c *FixtureCluster) Resources(ctx context.Context) ([]Resource, error) {
	return []Resource{ResPods, ResNodes, ResNamespaces, ResServices, ResDeployments, ResStatefulSets,
		ResDaemonSets, resReplicaSets, resConfigMaps, ResSecrets, resEvents, resPVCs, resArgoApps, resExternalSecrets}, nil
}

func (c *FixtureCluster) List(ctx context.Context, res Resource, ns string) (Table, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()

	withNS := res.Namespaced && ns == ""
	in := func(n string) bool { return ns == "" || n == ns }
	t := Table{}
	add := func(namespace, name string, h Health, sel map[string]string, cells ...string) {
		row := Row{Ref: Ref{Res: res, Namespace: namespace, Name: name}, Health: h, Selector: sel}
		if withNS {
			row.Cells = append(row.Cells, namespace)
		}
		row.Cells = append(row.Cells, cells...)
		t.Rows = append(t.Rows, row)
	}
	cols := func(names ...string) {
		if withNS {
			t.Columns = append([]string{"NAMESPACE"}, names...)
		} else {
			t.Columns = names
		}
	}

	switch res.ID() {
	case "deployments.apps", "statefulsets.apps", "daemonsets.apps":
		cols("NAME", "READY", "UP-TO-DATE", "AVAILABLE", "AGE")
		for _, w := range f.workloads {
			if WorkloadResource(w.Kind).ID() != res.ID() || !in(w.Namespace) {
				continue
			}
			ready := int32(0)
			for _, p := range f.pods {
				if p.Namespace == w.Namespace && appName(p.Owner) == w.Name && p.ReadyN == p.TotalN && p.Phase == "Running" {
					ready++
				}
			}
			h, _ := replicaHealth(w.Desired, ready)
			add(w.Namespace, w.Name, h, w.Selector, w.Name, fmt.Sprintf("%d/%d", ready, w.Desired),
				fmt.Sprint(ready), fmt.Sprint(ready), ShortDuration(time.Since(w.Created)))
		}
	case "services":
		cols("NAME", "TYPE", "CLUSTER-IP", "EXTERNAL-IP", "PORT(S)", "AGE")
		for i, w := range f.workloads {
			if w.Kind == "DaemonSet" || !in(w.Namespace) {
				continue
			}
			port := fixturePort(w.Name)
			typ, ext := "ClusterIP", "<none>"
			if w.Name == "traefik" {
				typ, ext = "LoadBalancer", "10.0.0.240"
			}
			add(w.Namespace, w.Name, HealthOK, w.Selector, w.Name, typ, fmt.Sprintf("10.43.%d.%d", i%7, 10+i*11%240),
				ext, fmt.Sprintf("%d/TCP", port), ShortDuration(time.Since(w.Created)))
		}
	case "namespaces":
		cols("NAME", "STATUS", "AGE")
		seen := map[string]bool{"default": true, "kube-public": true, "kube-node-lease": true, "local-path-storage": true}
		for _, p := range f.pods {
			seen[p.Namespace] = true
		}
		var names []string
		for n := range seen {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			add("", n, HealthOK, nil, n, "Active", "12d")
		}
	case "nodes":
		cols("NAME", "STATUS", "ROLES", "AGE", "VERSION")
		for _, n := range f.nodes {
			add("", n.Name, n.Health, nil, n.Name, n.Status, n.Roles, ShortDuration(time.Since(n.Created)), n.Version)
		}
	case "pods":
		cols("NAME", "READY", "STATUS", "RESTARTS", "AGE")
		for _, p := range f.pods {
			if in(p.Namespace) {
				add(p.Namespace, p.Name, p.Health, nil, p.Name, p.Ready(), p.Status, fmt.Sprint(p.Restarts), ShortDuration(time.Since(p.Created)))
			}
		}
	case "secrets":
		cols("NAME", "TYPE", "DATA", "AGE")
		var keys []string
		for k := range f.secrets {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			n, name, _ := strings.Cut(k, "/")
			if in(n) {
				add(n, name, HealthUnknown, nil, name, "Opaque", fmt.Sprint(len(f.secrets[k])), "8d")
			}
		}
	case "configmaps":
		cols("NAME", "DATA", "AGE")
		for _, n := range []string{"argocd", "production", "vault", "kube-system"} {
			if in(n) {
				add(n, "kube-root-ca.crt", HealthUnknown, nil, "kube-root-ca.crt", "1", "12d")
			}
		}
	case "applications.argoproj.io":
		cols("NAME", "SYNC STATUS", "HEALTH STATUS")
		for _, a := range []struct {
			name, sync, health string
			h                  Health
		}{
			{"guestbook", "Synced", "Healthy", HealthOK},
			{"falco", "Synced", "Healthy", HealthOK},
			{"production-web", "Synced", "Degraded", HealthDown},
			{"vault", "OutOfSync", "Progressing", HealthWarning},
		} {
			if in("argocd") {
				add("argocd", a.name, a.h, nil, a.name, a.sync, a.health)
			}
		}
	case "events":
		cols("LAST SEEN", "TYPE", "REASON", "OBJECT", "MESSAGE")
		for _, e := range f.events {
			if in(e.Namespace) {
				h := HealthOK
				if e.Type == "Warning" {
					h = HealthWarning
				}
				add(e.Namespace, e.Name, h, nil, ShortDuration(time.Since(e.Last)), e.Type, e.Reason, e.Object(), e.Message)
			}
		}
	default:
		cols("NAME", "AGE")
	}
	return t, nil
}

func fixturePort(name string) int {
	switch {
	case strings.Contains(name, "redis"):
		return 6379
	case strings.Contains(name, "vault"):
		return 8200
	case strings.Contains(name, "repo-server"):
		return 8081
	case strings.Contains(name, "metrics"), strings.Contains(name, "webhook"):
		return 10250
	case name == "coredns":
		return 53
	default:
		return 8080
	}
}

func (c *FixtureCluster) findPod(ref Ref) (Pod, bool) {
	for _, p := range c.f.pods {
		if p.Namespace == ref.Namespace && p.Name == ref.Name {
			return p, true
		}
	}
	return Pod{}, false
}

func (c *FixtureCluster) Describe(ctx context.Context, ref Ref) (string, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()

	var b strings.Builder
	switch ref.Res.Kind {
	case "Pod":
		p, ok := c.findPod(ref)
		if !ok {
			return "", fmt.Errorf("pods %q not found", ref.Name)
		}
		fmt.Fprintf(&b, "Name:             %s\nNamespace:        %s\nPriority:         0\nNode:             %s\n", p.Name, p.Namespace, p.Node)
		fmt.Fprintf(&b, "Start Time:       %s\nLabels:           app.kubernetes.io/name=%s\n", p.Created.Format(time.RFC1123Z), appName(p.Owner))
		fmt.Fprintf(&b, "Status:           %s\nIP:               %s\nControlled By:    %s\n", p.Phase, p.IP, p.Owner)
		b.WriteString("Containers:\n")
		for _, cn := range p.Containers {
			fmt.Fprintf(&b, "  %s:\n    Image:          ghcr.io/example/%s:1.4.2\n", cn, cn)
			if p.Waiting != "" {
				fmt.Fprintf(&b, "    State:          Waiting\n      Reason:       %s\n", p.Waiting)
			} else {
				fmt.Fprintf(&b, "    State:          Running\n      Started:      %s\n", p.Created.Format(time.RFC1123Z))
			}
			if p.LastTermination != "" {
				fmt.Fprintf(&b, "    Last State:     Terminated\n      Reason:       %s\n", p.LastTermination)
			}
			fmt.Fprintf(&b, "    Ready:          %v\n    Restart Count:  %d\n", p.ReadyN == p.TotalN, p.Restarts)
			fmt.Fprintf(&b, "    Requests:\n      cpu:     %dm\n      memory:  %s\n", p.CPUReq, fixtureBytes(p.MemReq))
		}
		b.WriteString("Conditions:\n  Type              Status\n")
		fmt.Fprintf(&b, "  Ready             %v\n  ContainersReady   %v\n  PodScheduled      %v\n",
			p.ReadyN == p.TotalN, p.ReadyN == p.TotalN, p.Node != "")
		b.WriteString("Events:\n")
		n := 0
		for _, e := range f.events {
			if e.Kind == "Pod" && e.Name == p.Name {
				if n == 0 {
					b.WriteString("  Type     Reason   Age   From     Message\n  ----     ------   ----  ----     -------\n")
				}
				fmt.Fprintf(&b, "  %-8s %-8s %-5s kubelet  %s\n", e.Type, e.Reason, ShortDuration(time.Since(e.Last)), e.Message)
				n++
			}
		}
		if n == 0 {
			b.WriteString("  <none>\n")
		}
	default:
		fmt.Fprintf(&b, "Name:         %s\n", ref.Name)
		if ref.Namespace != "" {
			fmt.Fprintf(&b, "Namespace:    %s\n", ref.Namespace)
		}
		fmt.Fprintf(&b, "Kind:         %s\nAPI Version:  %s\n", ref.Res.Kind, groupVersion(ref.Res))
		b.WriteString("Labels:       app.kubernetes.io/managed-by=argocd\nAnnotations:  <none>\n")
		if ref.Res.Kind == "Secret" {
			b.WriteString("\nType:  Opaque\n\nData\n====\n")
			for k, v := range f.secrets[ref.Namespace+"/"+ref.Name] {
				fmt.Fprintf(&b, "%s:  %d bytes\n", k, len(v))
			}
		}
		b.WriteString("Events:       <none>\n")
	}
	return b.String(), nil
}

func groupVersion(r Resource) string {
	if r.Group == "" {
		return r.Version
	}
	return r.Group + "/" + r.Version
}

func fixtureBytes(n int64) string {
	if n >= gib {
		return fmt.Sprintf("%dGi", n/gib)
	}
	return fmt.Sprintf("%dMi", n/mib)
}

func (c *FixtureCluster) YAML(ctx context.Context, ref Ref, reveal bool) (string, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()

	meta := map[string]any{
		"name": ref.Name, "creationTimestamp": ago(8 * 24 * time.Hour).UTC().Format(time.RFC3339),
		"uid":             "6f1c2d9e-0000-4000-8000-" + fmt.Sprintf("%012d", len(ref.Name)),
		"resourceVersion": "184467", "managedFields": []any{map[string]any{"manager": "argocd-controller"}},
	}
	if ref.Namespace != "" {
		meta["namespace"] = ref.Namespace
	}
	obj := map[string]any{"apiVersion": groupVersion(ref.Res), "kind": ref.Res.Kind, "metadata": meta}

	switch ref.Res.Kind {
	case "Secret":
		data := map[string]any{}
		for k, v := range f.secrets[ref.Namespace+"/"+ref.Name] {
			data[k] = base64.StdEncoding.EncodeToString([]byte(v))
		}
		obj["type"], obj["data"] = "Opaque", data
		meta["annotations"] = map[string]any{
			"kubectl.kubernetes.io/last-applied-configuration": `{"data":{"password":"Y29ycmVjdC1ob3JzZQ=="}}`,
		}
	case "Pod":
		p, ok := c.findPod(ref)
		if !ok {
			return "", fmt.Errorf("pods %q not found", ref.Name)
		}
		var cs []any
		for _, n := range p.Containers {
			cs = append(cs, map[string]any{"name": n, "image": "ghcr.io/example/" + n + ":1.4.2",
				"resources": map[string]any{"requests": map[string]any{"cpu": fmt.Sprintf("%dm", p.CPUReq), "memory": fixtureBytes(p.MemReq)}}})
		}
		meta["labels"] = p.Labels
		obj["spec"] = map[string]any{"nodeName": p.Node, "containers": cs}
		obj["status"] = map[string]any{"phase": p.Phase, "podIP": p.IP}
	default:
		obj["spec"] = map[string]any{}
	}
	return renderYAML(obj, ref.Res, reveal)
}

func (c *FixtureCluster) Containers(ctx context.Context, ref Ref) ([]Container, error) {
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := c.findPod(ref)
	if !ok {
		return nil, fmt.Errorf("pods %q not found", ref.Name)
	}
	var out []Container
	if p.Namespace == "vault" {
		out = append(out, Container{Name: "init-config", Image: "busybox:1.37", Init: true,
			State: "Terminated: Completed", Health: HealthOK})
	}
	for _, n := range p.Containers {
		ct := Container{Name: n, Image: "ghcr.io/example/" + n + ":1.4.2", Ready: p.ReadyN == p.TotalN,
			Restarts: p.Restarts, LastTermination: p.LastTermination, Health: p.Health,
			Ports: []Port{{Name: "http", Port: int32(fixturePort(appName(p.Owner))), Protocol: "TCP"}}}
		switch {
		case p.Waiting != "":
			ct.State = "Waiting: " + p.Waiting
		case p.Phase == "Pending":
			ct.State = "Waiting: ContainerCreating"
		default:
			ct.State = "Running"
		}
		out = append(out, ct)
	}
	return out, nil
}

func (c *FixtureCluster) Ports(ctx context.Context, ref Ref) ([]Port, error) {
	name := ref.Name
	if ref.Res.Kind == "Pod" {
		c.f.mu.Lock()
		p, ok := c.findPod(ref)
		c.f.mu.Unlock()
		if ok {
			name = appName(p.Owner)
		}
	}
	return []Port{{Name: "http", Port: int32(fixturePort(name)), Protocol: "TCP"}}, nil
}

// Logs streams made-up lines: a crash loop for the broken pod, request logs for
// the rest. With Follow it keeps going until ctx ends.
func (c *FixtureCluster) Logs(ctx context.Context, ref Ref, opts LogOptions) (io.ReadCloser, error) {
	c.f.mu.Lock()
	p, ok := c.findPod(ref)
	c.f.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("pods %q not found", ref.Name)
	}
	if p.Phase == "Pending" && p.Waiting != "" {
		return nil, fmt.Errorf("container %q in pod %q is waiting to start: %s", p.DefaultContainer, p.Name, p.Waiting)
	}

	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		lines := fixtureLogLines(p, opts.Previous)
		start := time.Now().Add(-time.Duration(len(lines)) * 2 * time.Second)
		write := func(i int, at time.Time) bool {
			line := lines[i%len(lines)]
			if opts.Timestamps {
				line = at.UTC().Format(time.RFC3339Nano) + " " + line
			}
			_, err := io.WriteString(pw, line+"\n")
			return err == nil
		}
		for i := range lines {
			if !write(i, start.Add(time.Duration(i)*2*time.Second)) {
				return
			}
		}
		if !opts.Follow || opts.Previous {
			return
		}
		tick := time.NewTicker(900 * time.Millisecond)
		defer tick.Stop()
		for i := len(lines); ; i++ {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				if !write(i, now) {
					return
				}
			}
		}
	}()
	return pr, nil
}

func fixtureLogLines(p Pod, previous bool) []string {
	app := appName(p.Owner)
	switch {
	case p.Waiting == "CrashLoopBackOff" || previous:
		return []string{
			`{"level":"info","msg":"starting reports","version":"0.9.3"}`,
			`{"level":"info","msg":"connecting to postgres","host":"postgres.data.svc:5432"}`,
			`{"level":"error","msg":"dial tcp 10.43.88.12:5432: connect: connection refused","attempt":1}`,
			`{"level":"error","msg":"dial tcp 10.43.88.12:5432: connect: connection refused","attempt":2}`,
			`{"level":"error","msg":"dial tcp 10.43.88.12:5432: connect: connection refused","attempt":3}`,
			`{"level":"fatal","msg":"giving up on database","error":"max retries exceeded"}`,
		}
	case p.Namespace == "vault":
		return []string{
			"==> Vault server configuration:",
			"             Storage: raft (HA available)",
			"                 Version: Vault v1.20.4",
			"==> Vault server started! Log data will stream in below:",
			"[INFO]  core: security barrier not initialized",
			"[INFO]  core: seal configuration missing, not initialized",
			"[WARN]  core: vault is sealed",
		}
	default:
		paths := []string{"/healthz", "/api/v1/status", "/metrics", "/api/v1/items?page=2", "/"}
		var out []string
		for i := 0; i < 24; i++ {
			code := 200
			if i%11 == 7 {
				code = 404
			}
			out = append(out, fmt.Sprintf(`10.42.%d.%d - - "GET %s HTTP/1.1" %d %d "-" "%s-probe/1.0" %dms`,
				i%3, 20+i, paths[i%len(paths)], code, 120+i*17, app, 2+i%9))
		}
		return out
	}
}

func (c *FixtureCluster) Delete(ctx context.Context, ref Ref, force bool) error {
	if err := CanDelete(ref.Res); err != nil {
		return err
	}
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()

	switch ref.Res.Kind {
	case "Pod":
		for i, p := range f.pods {
			if p.Namespace != ref.Namespace || p.Name != ref.Name {
				continue
			}
			f.pods = append(f.pods[:i], f.pods[i+1:]...)
			// Owned pods come back, as they would under a controller.
			if strings.HasPrefix(p.Owner, "ReplicaSet/") || strings.HasPrefix(p.Owner, "StatefulSet/") || strings.HasPrefix(p.Owner, "DaemonSet/") {
				f.pods = append(f.pods, f.replacement(p))
			}
			return nil
		}
		return fmt.Errorf("pods %q not found", ref.Name)
	case "Secret":
		key := ref.Namespace + "/" + ref.Name
		if _, ok := f.secrets[key]; !ok {
			return fmt.Errorf("secrets %q not found", ref.Name)
		}
		delete(f.secrets, key)
		return nil
	default:
		for i, w := range f.workloads {
			if WorkloadResource(w.Kind).ID() == ref.Res.ID() && w.Namespace == ref.Namespace && w.Name == ref.Name {
				f.workloads = append(f.workloads[:i], f.workloads[i+1:]...)
				kept := f.pods[:0]
				for _, p := range f.pods {
					if !(p.Namespace == w.Namespace && appName(p.Owner) == w.Name) {
						kept = append(kept, p)
					}
				}
				f.pods = kept
				return nil
			}
		}
		return fmt.Errorf("%s %q not found", ref.Res.Plural, ref.Name)
	}
}

const suffixChars = "bcdfghjklmnpqrstvwxz2456789"

func (f *Fixture) replacement(old Pod) Pod {
	f.nextID++
	p := old
	if strings.HasPrefix(old.Owner, "StatefulSet/") {
		p.Name = old.Name
	} else {
		base := old.Name[:strings.LastIndexByte(old.Name, '-')+1]
		var sfx [5]byte
		n := f.nextID*7919 + len(old.Name)
		for i := range sfx {
			sfx[i] = suffixChars[n%len(suffixChars)]
			n /= len(suffixChars)
			n += 13
		}
		p.Name = base + string(sfx[:])
	}
	p.Created = time.Now()
	p.Phase, p.Status, p.ReadyN, p.Restarts = "Pending", "ContainerCreating", 0, 0
	p.Waiting, p.WaitingMessage, p.LastTermination, p.LastTerminatedAt = "", "", "", time.Time{}
	p.NotReadySince = time.Now()
	p.HasMetrics, p.CPU, p.Mem = false, 0, 0
	p.Health = HealthWarning
	return p
}

func (c *FixtureCluster) Restart(ctx context.Context, ref Ref) error {
	if !CanRestart(ref.Res) {
		return fmt.Errorf("%s cannot be restarted", ref.Res.ID())
	}
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	found := false
	for i, p := range f.pods {
		if p.Namespace == ref.Namespace && appName(p.Owner) == ref.Name {
			f.pods[i] = f.replacement(p)
			found = true
		}
	}
	if !found {
		return fmt.Errorf("%s %q has no pods", ref.Res.Plural, ref.Name)
	}
	return nil
}

func (c *FixtureCluster) Scale(ctx context.Context, ref Ref, n int32) error {
	if !CanScale(ref.Res) {
		return fmt.Errorf("%s cannot be scaled", ref.Res.ID())
	}
	if n < 0 || n > MaxReplicas {
		return fmt.Errorf("replicas must be between 0 and %d", MaxReplicas)
	}
	f := c.f
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.workloads {
		w := &f.workloads[i]
		if WorkloadResource(w.Kind).ID() != ref.Res.ID() || w.Namespace != ref.Namespace || w.Name != ref.Name {
			continue
		}
		w.Desired = n
		var mine []int
		for j, p := range f.pods {
			if p.Namespace == w.Namespace && appName(p.Owner) == w.Name {
				mine = append(mine, j)
			}
		}
		switch {
		case len(mine) > int(n):
			drop := map[int]bool{}
			for _, j := range mine[n:] {
				drop[j] = true
			}
			kept := f.pods[:0]
			for j, p := range f.pods {
				if !drop[j] {
					kept = append(kept, p)
				}
			}
			f.pods = kept
		case len(mine) < int(n) && len(mine) > 0:
			tmpl := f.pods[mine[0]]
			for k := len(mine); k < int(n); k++ {
				f.pods = append(f.pods, f.replacement(tmpl))
			}
		}
		return nil
	}
	return fmt.Errorf("%s %q not found", ref.Res.Plural, ref.Name)
}

// PortForward really listens on 127.0.0.1 and answers with a line saying where
// the traffic would have gone, so you can curl it in the demo.
func (c *FixtureCluster) PortForward(ctx context.Context, ref Ref, local, remote int) (*Forward, error) {
	if local < 1024 || local > 65535 || remote < 1 || remote > 65535 {
		return nil, fmt.Errorf("invalid ports %d:%d", local, remote)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", local))
	if err != nil {
		return nil, err
	}
	pod := ref
	if ref.Res.Kind != "Pod" {
		c.f.mu.Lock()
		for _, p := range c.f.pods {
			if p.Namespace == ref.Namespace && appName(p.Owner) == ref.Name && p.Phase == "Running" {
				pod = Ref{Res: ResPods, Namespace: p.Namespace, Name: p.Name}
				break
			}
		}
		c.f.mu.Unlock()
	}

	srv := &http.Server{
		ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "ktrapp demo: this would be %s:%d\n", pod.Name, remote)
		}),
	}
	fwd := NewForward(c.Context(), ref, pod, local, remote, func() { _ = srv.Close() })
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		fwd.Finish(err)
	}()
	return fwd, nil
}

// Command runs a harmless local stand-in. Names are passed as arguments and
// never put into the script text.
func (c *FixtureCluster) Command(kind CommandKind, ref Ref, container string) (*exec.Cmd, error) {
	what := "kubectl exec -it into"
	if kind == CommandEdit {
		what = "kubectl edit"
	}
	script := `printf '\n  ktrapp demo: this is where %s %s/%s (container %s) would run.\n\n  press enter to go back ' "$1" "$2" "$3" "$4"; read -r _`
	return exec.Command("sh", "-c", script, "ktrapp-demo", what, ref.Namespace, ref.Name, container), nil
}
