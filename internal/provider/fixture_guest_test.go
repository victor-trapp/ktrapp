package provider

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestDemoGuestCommandsPretend(t *testing.T) {
	h := NewFixture().Hypervisor()
	worker := VM{Name: "k8s-worker-01", Type: "qemu", Status: "running", KubeNode: "k8s-worker-01",
		CPU: 0.12, MaxCPU: 2, Mem: 3 * gib, MaxMem: 4 * gib, Uptime: 84 * time.Minute}
	run := func(vm VM, what GuestCommand, input string) string {
		t.Helper()
		cmd, err := h.Command(context.Background(), vm, what, "10.0.0.22")
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", what, err, out)
		}
		return string(out)
	}
	expect := func(what, out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: no %q in\n%s", what, w, out)
			}
		}
	}

	expect("shell", run(worker, GuestShell, "uptime\nfree -h\nrm -rf /\nexit\n"),
		"demo@k8s-worker-01:~$", "up  1:24,", "Mem:           4.0Gi       3.0Gi",
		"rm: not in the demo", "Connection to 10.0.0.22 closed.")
	expect("top", run(worker, GuestTop, ""), "up  1:24,", "k3s-agent", "containerd", "argocd-application")
	expect("journal", run(worker, GuestJournal, "\n"),
		"k8s-worker-01 kernel: Memory cgroup out of memory", "Back-off restarting failed container reports")

	// A VM that isn't a node runs no Kubernetes, and its name is only ever data.
	odd := VM{Name: `$(echo pwned)'"`, Type: "lxc", Status: "running", MaxCPU: 1, Mem: 180 * mib, MaxMem: 512 * mib}
	shell := run(odd, GuestShell, "")
	expect("odd shell", shell, `root@$(echo pwned)'"`)
	if top := run(odd, GuestTop, ""); strings.Contains(top, "k3s") {
		t.Errorf("k3s on a VM that isn't a node:\n%s", top)
	}
}
