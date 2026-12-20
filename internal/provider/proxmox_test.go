package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testToken = "root@pam!ktrapp=00000000-0000-0000-0000-000000000000"

// pinned returns TLS options that trust exactly the test server's certificate.
func pinned(srv *httptest.Server) TLSOptions {
	return TLSOptions{Fingerprint: formatFingerprint(srv.Certificate().Raw)}
}

func TestNewProxmoxRejectsMalformedToken(t *testing.T) {
	for _, token := range []string{"nonsense", "root@pam", "root@pam!ktrapp", "root@pam!x=y\nX-Evil: 1", "!x=y", "root@pam!x="} {
		if _, err := NewProxmox("https://pve:8006", token, TLSOptions{Insecure: true}); err == nil {
			t.Errorf("token %q was accepted", token)
		}
	}
}

func TestNewProxmoxRequiresHTTPS(t *testing.T) {
	for _, ep := range []string{"http://pve:8006", "pve:8006", "https://", "https://user:pw@pve:8006"} {
		if _, err := NewProxmox(ep, testToken, TLSOptions{Insecure: true}); err == nil {
			t.Errorf("endpoint %q was accepted", ep)
		}
	}
}

func TestNewProxmoxRequiresEndpointAndToken(t *testing.T) {
	// Neither may be filled in from the environment behind the caller's back.
	t.Setenv("PROXMOX_VE_ENDPOINT", "https://env:8006")
	t.Setenv("PROXMOX_VE_API_TOKEN", testToken)

	if _, err := NewProxmox("", testToken, TLSOptions{}); err == nil {
		t.Error("missing endpoint was accepted")
	}
	if _, err := NewProxmox("https://pve:8006", "", TLSOptions{}); err == nil {
		t.Error("missing token was accepted")
	}
}

func TestEndpointIsCanonical(t *testing.T) {
	for _, in := range []string{"https://pve.lab:8006", " https://PVE.lab:8006/ ", "https://pve.lab:8006/api2/json/"} {
		if got, err := Endpoint(in); err != nil || got != "https://pve.lab:8006" {
			t.Errorf("Endpoint(%q) = %q, %v", in, got, err)
		}
	}
	_, err := Endpoint("https://root:hunter2@pve:8006:x")
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err = %v, want a refusal that does not repeat the password", err)
	}
}

func TestPeerCertificateSendsNoRequest(t *testing.T) {
	requests := 0
	srv := clusterServer(t, func(*http.Request) { requests++ })
	fp, trusted, err := PeerCertificate(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if fp != formatFingerprint(srv.Certificate().Raw) || trusted {
		t.Errorf("fingerprint %s, trusted %v", fp, trusted)
	}
	if requests != 0 {
		t.Errorf("made %d requests to a host nobody has vouched for yet", requests)
	}
}

func TestNormalizeFingerprint(t *testing.T) {
	in := "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF"
	got, err := NormalizeFingerprint(in)
	if err != nil || got != "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff" {
		t.Errorf("NormalizeFingerprint = %q, %v", got, err)
	}
	for _, bad := range []string{"", "abc", strings.Repeat("zz", 32), strings.Repeat("ab", 20)} {
		if _, err := NormalizeFingerprint(bad); err == nil {
			t.Errorf("fingerprint %q accepted", bad)
		}
	}
}

func clusterServer(t *testing.T, check func(r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if check != nil {
			check(r)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api2/json/version":
			_, _ = w.Write([]byte(`{"data":{"version":"8.4.6"}}`))
		case "/api2/json/cluster/resources":
			_, _ = w.Write([]byte(`{"data":[
				{"type":"node","node":"pve1","status":"online","cpu":0.2,"maxcpu":8,"mem":1,"maxmem":2,"uptime":60},
				{"type":"storage","node":"pve1","storage":"local-lvm","status":"available","disk":5,"maxdisk":10},
				{"type":"qemu","vmid":110,"name":"edge-cp-01","node":"pve1","status":"running",
				 "cpu":0.11,"maxcpu":2,"mem":2147483648,"maxmem":4294967296,"uptime":950400,"tags":"lab;edge"},
				{"type":"qemu","vmid":121,"name":"staging-01\u001b]0;pwned\u0007","node":"pve1","status":"stopped",
				 "maxcpu":2,"maxmem":4294967296},
				{"type":"lxc","vmid":210,"name":"dns","node":"pve1","status":"running","maxcpu":1},
				{"type":"qemu","vmid":900,"name":"ubuntu-template","node":"pve1","status":"stopped","template":1}
			]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestProxmoxFetchParsesClusterResources(t *testing.T) {
	var gotAuth string
	srv := clusterServer(t, func(r *http.Request) {
		if r.URL.Path == "/api2/json/cluster/resources" {
			gotAuth = r.Header.Get("Authorization")
		}
	})

	p, err := NewProxmox(srv.URL, testToken, pinned(srv))
	if err != nil {
		t.Fatalf("NewProxmox: %v", err)
	}

	snap := p.Fetch(context.Background())
	if len(snap.Errors) != 0 {
		t.Fatalf("Fetch returned errors: %v", snap.Errors)
	}
	if gotAuth != "PVEAPIToken="+testToken {
		t.Errorf("Authorization header = %q", gotAuth)
	}
	if len(snap.Hosts) != 1 || len(snap.Hosts[0].Storage) != 1 {
		t.Fatalf("hosts = %+v", snap.Hosts)
	}
	if len(snap.VMs) != 3 {
		t.Fatalf("got %d VMs, want 3 (template filtered out)", len(snap.VMs))
	}
	if snap.VMs[1].Name != "staging-01" {
		t.Errorf("VM name not sanitised: %q", snap.VMs[1].Name)
	}
	if snap.VMs[2].Type != "lxc" {
		t.Errorf("lxc guest type = %q", snap.VMs[2].Type)
	}
	if strings.Join(snap.VMs[0].Tags, ",") != "lab,edge" {
		t.Errorf("tags = %v", snap.VMs[0].Tags)
	}
	if snap.Meta.PVEVersion != "8.4.6" || snap.Meta.TLSUnverified {
		t.Errorf("meta = %+v", snap.Meta)
	}
}

// Verification is the default. An unpinned self-signed certificate is refused,
// and the error has the fingerprint to pin.
func TestProxmoxRefusesUntrustedCertificateAndSaysWhatToPin(t *testing.T) {
	srv := clusterServer(t, nil)
	p, err := NewProxmox(srv.URL, testToken, TLSOptions{})
	if err != nil {
		t.Fatalf("NewProxmox: %v", err)
	}
	snap := p.Fetch(context.Background())
	if len(snap.Errors) == 0 {
		t.Fatal("untrusted certificate was accepted")
	}
	want := formatFingerprint(srv.Certificate().Raw)
	if msg := snap.Errors[0].Error(); !strings.Contains(msg, want) || !strings.Contains(msg, "ktrapp config init") {
		t.Errorf("error does not offer the fingerprint to pin: %s", msg)
	}
}

func TestProxmoxRejectsWrongPin(t *testing.T) {
	srv := clusterServer(t, nil)
	var gotToken bool
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotToken = r.Header.Get("Authorization") != ""
	})
	p, err := NewProxmox(srv.URL, testToken, TLSOptions{Fingerprint: strings.Repeat("00", 32)})
	if err != nil {
		t.Fatalf("NewProxmox: %v", err)
	}
	snap := p.Fetch(context.Background())
	if len(snap.Errors) == 0 || !strings.Contains(snap.Errors[0].Error(), "does not match") {
		t.Fatalf("wrong pin accepted: %v", snap.Errors)
	}
	if gotToken {
		t.Error("token was sent to a server whose certificate did not match the pin")
	}
}

func TestProxmoxInsecureIsFlagged(t *testing.T) {
	srv := clusterServer(t, nil)
	p, err := NewProxmox(srv.URL, testToken, TLSOptions{Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	snap := p.Fetch(context.Background())
	if len(snap.Errors) != 0 {
		t.Fatalf("insecure mode failed: %v", snap.Errors)
	}
	if !snap.Meta.TLSUnverified {
		t.Error("insecure mode is not flagged in the snapshot meta")
	}
}

func TestProxmoxDoesNotFollowRedirects(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/steal", http.StatusFound)
	}))
	defer srv.Close()
	p, _ := NewProxmox(srv.URL, testToken, pinned(srv))
	if snap := p.Fetch(context.Background()); len(snap.Errors) == 0 {
		t.Error("redirect was followed")
	}
}

func TestProxmoxReportsUnauthorized(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()

	p, err := NewProxmox(srv.URL, testToken, pinned(srv))
	if err != nil {
		t.Fatalf("NewProxmox: %v", err)
	}
	snap := p.Fetch(context.Background())
	if len(snap.Errors) != 1 || !strings.Contains(snap.Errors[0].Error(), "401") {
		t.Errorf("errors = %v, want a single 401", snap.Errors)
	}
	if strings.Contains(snap.Errors[0].Error(), "00000000") {
		t.Error("the token leaked into an error message")
	}
}

func TestProxmoxPowerUsesAllowlistAndSafePaths(t *testing.T) {
	var gotPath, gotMethod string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		_, _ = w.Write([]byte(`{"data":"UPID:pve1:0001:qmshutdown:102:root@pam!ktrapp:"}`))
	}))
	defer srv.Close()
	p, _ := NewProxmox(srv.URL, testToken, pinned(srv))

	vm := VM{ID: 102, Host: "pve1", Type: "qemu"}
	upid, err := p.Power(context.Background(), vm, PowerShutdown)
	if err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api2/json/nodes/pve1/qemu/102/status/shutdown" {
		t.Errorf("request = %s %s", gotMethod, gotPath)
	}
	if !strings.HasPrefix(upid, "UPID:") {
		t.Errorf("upid = %q", upid)
	}

	for _, bad := range []struct {
		vm     VM
		action PowerAction
	}{
		{vm, "stop"},
		{vm, "destroy"},
		{VM{ID: 102, Host: "../../access", Type: "qemu"}, PowerStart},
		{VM{ID: 102, Host: "pve1", Type: "../x"}, PowerStart},
		{VM{ID: 0, Host: "pve1", Type: "qemu"}, PowerStart},
	} {
		if _, err := p.Power(context.Background(), bad.vm, bad.action); err == nil {
			t.Errorf("Power(%+v, %s) accepted", bad.vm, bad.action)
		}
	}
}

func TestGuestDescribeHidesSecrets(t *testing.T) {
	out := renderGuest(VM{Name: "x", ID: 1, Type: "qemu", Host: "h"},
		map[string]any{"cipassword": "hunter2", "sshkeys": "ssh-ed25519%20AAAA%20me", "cores": 2.0, "api_token": "t0k"},
		nil)
	for _, leak := range []string{"hunter2", "t0k", "AAAA"} {
		if strings.Contains(out, leak) {
			t.Errorf("describe leaked %q:\n%s", leak, out)
		}
	}
	if !strings.Contains(out, "1 public key(s)") {
		t.Errorf("ssh keys not summarised:\n%s", out)
	}
}

func TestCombineKeepsHealthySourcesWhenOneFails(t *testing.T) {
	broken := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()

	px, err := NewProxmox(broken.URL, testToken, pinned(broken))
	if err != nil {
		t.Fatalf("NewProxmox: %v", err)
	}

	ctx := context.Background()
	snap := Combine(px.Fetch(ctx), NewFixture().Cluster().Fetch(ctx))

	if len(snap.Pods) == 0 {
		t.Error("fixture pods missing: a failing source wiped out a healthy one")
	}
	if len(snap.Errors) == 0 {
		t.Error("proxmox failure was swallowed")
	}
}
