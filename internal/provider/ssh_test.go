package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSSH puts an ssh on PATH whose config knows one host, "known", and
// lowercases names the way the real one does.
func fakeSSH(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
[ "$1" = "-G" ] || exit 0
host=$(printf '%s' "$3" | tr 'A-Z' 'a-z')
case "$host" in
  broken) echo "line 3: Bad configuration option: nope" >&2; exit 255 ;;
  known)  echo "user alice"; echo "hostname 10.9.9.9" ;;
  *)      echo "user local"; echo "hostname $host" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func argv(t *testing.T, name string, login Login, what GuestCommand) string {
	t.Helper()
	cmd, err := sshCommand(context.Background(), name, login, what)
	if err != nil {
		t.Fatalf("sshCommand(%q): %v", name, err)
	}
	return strings.Join(cmd.Args[1:], " ")
}

func TestSSHLeavesYourConfigAlone(t *testing.T) {
	fakeSSH(t)
	ci := Login{Addr: "10.0.0.5", User: "ubuntu"}
	for _, c := range []struct {
		name  string
		login Login
		what  GuestCommand
		want  string
	}{
		{"fresh", ci, GuestShell, "-o HostName=10.0.0.5 -l ubuntu -- fresh"},
		{"Fresh", ci, GuestShell, "-o HostName=10.0.0.5 -l ubuntu -- Fresh"},
		{"known", ci, GuestShell, "-- known"}, // the config has a HostName and a User
		{"fresh", Login{}, GuestShell, "-- fresh"},
		{"fresh", ci, GuestJournal, `-o HostName=10.0.0.5 -l ubuntu -t -- fresh sh -c 'trap "exit 0" INT; journalctl -n 200 -f'`},
		{"fresh", Login{}, GuestTop, "-t -- fresh sh -c 'command -v htop >/dev/null 2>&1 && exec htop || exec top'"},
		// What came from Proxmox and doesn't look right is left out.
		{"fresh", Login{Addr: "10.0.0.5 -oProxyCommand=x", User: "-oProxyCommand=x"}, GuestShell, "-- fresh"},
		{"fresh", Login{Addr: "10.0.0.5", User: "a b"}, GuestShell, "-o HostName=10.0.0.5 -- fresh"},
	} {
		if got := argv(t, c.name, c.login, c.what); got != c.want {
			t.Errorf("%s %+v %s:\n got  %s\n want %s", c.name, c.login, c.what, got, c.want)
		}
	}

	for _, bad := range []string{"-oProxyCommand=x", "", "a b", "x;y"} {
		if _, err := sshCommand(context.Background(), bad, ci, GuestShell); err == nil {
			t.Errorf("ssh to %q was allowed", bad)
		}
	}
	if _, err := sshCommand(context.Background(), "broken", ci, GuestShell); err == nil ||
		!strings.Contains(err.Error(), "Bad configuration option") {
		t.Errorf("a broken ssh config should say why, got %v", err)
	}
}

func TestCloudInitLogin(t *testing.T) {
	for _, c := range []struct {
		typ  string
		cfg  map[string]any
		want Login
	}{
		{"qemu", map[string]any{"ipconfig0": "gw=192.168.0.1,ip=192.168.0.201/24", "ciuser": "trapp"}, Login{"192.168.0.201", "trapp"}},
		{"qemu", map[string]any{"ipconfig0": "ip=dhcp,ip6=auto"}, Login{}},
		{"qemu", map[string]any{"ipconfig0": "ip6=fd00::5/64"}, Login{}},
		{"qemu", map[string]any{}, Login{}},
		{"lxc", map[string]any{"net0": "name=eth0,bridge=vmbr0,ip=10.0.0.5/24,type=veth"}, Login{"10.0.0.5", "root"}},
		{"lxc", map[string]any{"net0": "name=eth0,ip=dhcp"}, Login{"", "root"}},
	} {
		if got := cloudInitLogin(c.typ, c.cfg); got != c.want {
			t.Errorf("%s %v = %+v, want %+v", c.typ, c.cfg, got, c.want)
		}
	}
}

func TestProxmoxCommandFillsInCloudInit(t *testing.T) {
	fakeSSH(t)
	status := http.StatusOK
	var gotPath string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"data":{"ipconfig0":"ip=10.0.0.21/24,gw=10.0.0.1","ciuser":"ubuntu"}}`))
	}))
	defer srv.Close()
	p, _ := NewProxmox(srv.URL, testToken, pinned(srv))
	vm := VM{ID: 102, Name: "k8s-cp-01", Host: "pve1", Type: "qemu", Status: "running"}

	run := func(addr string) string {
		cmd, err := p.Command(context.Background(), vm, GuestShell, addr)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(cmd.Args[1:], " ")
	}
	if got := run(""); got != "-o HostName=10.0.0.21 -l ubuntu -- k8s-cp-01" {
		t.Errorf("from cloud-init: %s", got)
	}
	if gotPath != "/api2/json/nodes/pve1/qemu/102/config" {
		t.Errorf("read %s", gotPath)
	}
	if got := run("10.0.0.99"); got != "-o HostName=10.0.0.99 -l ubuntu -- k8s-cp-01" {
		t.Errorf("the node's address should win: %s", got)
	}

	// Without the config, ssh still goes by the name.
	status = http.StatusForbidden
	if got := run(""); got != "-- k8s-cp-01" {
		t.Errorf("without the config: %s", got)
	}
}
