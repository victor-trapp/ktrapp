package provider

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// maxProxmoxBody limits the size of a response. The resource list of a large
// cluster is well under a megabyte.
const maxProxmoxBody = 16 << 20

// Proxmox reads inventory from the Proxmox VE API and can start, shut down and
// reboot guests. It only needs a handful of endpoints, so it uses net/http and
// no client library.
type Proxmox struct {
	endpoint   string
	token      string
	client     *http.Client
	unverified bool

	mu      sync.Mutex
	version string
}

// TLSOptions control how the Proxmox certificate is checked.
//
// Proxmox signs its certificate with its own cluster CA, which no system
// trusts. Without a check, anything that can answer on that IP would get the
// API token in the first request. So the certificate has to chain to a CA you
// name or match a fingerprint you pinned. Skipping the check is possible, and
// the header says so while it is on.
type TLSOptions struct {
	Fingerprint string // SHA-256 of the leaf certificate, hex, colons optional
	CA          []byte // PEM bundle, e.g. the contents of /etc/pve/pve-root-ca.pem
	Insecure    bool
}

// tokenShape is user@realm!tokenid=secret. Checking it here gives a clearer
// error than a 401 on every refresh.
var tokenShape = regexp.MustCompile(`^([^\s!=:/]+@[A-Za-z0-9._-]+![A-Za-z0-9._-]+)=[^\s=]+$`)

// TokenID returns the public part of an API token, user@realm!tokenid. The
// error never contains the token.
func TokenID(token string) (string, error) {
	m := tokenShape.FindStringSubmatch(token)
	if m == nil {
		return "", errors.New("a proxmox API token looks like user@realm!tokenid=secret")
	}
	return m[1], nil
}

// Endpoint validates a Proxmox URL and normalises it, so two spellings of the
// same host compare equal.
func Endpoint(s string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(s), "/"))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		// Plain HTTP would send the token in the clear. The parse error is left
		// out because it would repeat any password in the URL.
		return "", errors.New("proxmox endpoint must be https://host:8006")
	}
	if u.User != nil {
		return "", errors.New("proxmox endpoint must not contain credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("proxmox endpoint must be https://host:8006, with nothing after it")
	}
	path := strings.TrimRight(strings.TrimSuffix(u.Path, "/api2/json"), "/")
	return "https://" + strings.ToLower(u.Host) + path, nil
}

// NewProxmox builds an adapter. Which token goes with which host is decided in
// package config.
func NewProxmox(endpoint, token string, tlsOpts TLSOptions) (*Proxmox, error) {
	endpoint, err := Endpoint(endpoint)
	if err != nil {
		return nil, err
	}
	if _, err := TokenID(token); err != nil {
		return nil, err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, errors.New("proxmox endpoint must be https://host:8006")
	}
	tlsCfg, err := proxmoxTLS(u.Hostname(), tlsOpts)
	if err != nil {
		return nil, err
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsCfg

	return &Proxmox{
		endpoint:   endpoint,
		token:      token,
		unverified: tlsOpts.Insecure && tlsOpts.Fingerprint == "",
		client: &http.Client{
			Timeout:   10 * time.Second,
			Transport: transport,
			// A redirect could carry the Authorization header somewhere else.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return errors.New("redirects are not followed")
			},
		},
	}, nil
}

var hexOnly = regexp.MustCompile(`^[0-9a-f]{64}$`)

// NormalizeFingerprint accepts "AB:CD:..." or "abcd..." and returns lower hex.
func NormalizeFingerprint(fp string) (string, error) {
	fp = strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(fp)))
	if !hexOnly.MatchString(fp) {
		return "", errors.New("certificate fingerprint must be a SHA-256 hex string (64 hex digits, colons optional)")
	}
	return fp, nil
}

// formatFingerprint writes a certificate's SHA-256 the way openssl and the
// Proxmox UI do, so it can be compared by eye.
func formatFingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	parts := make([]string, 0, len(h)/2)
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

func proxmoxTLS(host string, o TLSOptions) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}

	var pin string
	if o.Fingerprint != "" {
		p, err := NormalizeFingerprint(o.Fingerprint)
		if err != nil {
			return nil, err
		}
		pin = p
	}

	var roots *x509.CertPool
	if len(o.CA) > 0 {
		roots = x509.NewCertPool()
		if !roots.AppendCertsFromPEM(o.CA) {
			return nil, errors.New("no certificates found in the proxmox CA file")
		}
	}

	if pin == "" && o.Insecure {
		cfg.InsecureSkipVerify = true //nolint:gosec // explicit --proxmox-insecure, flagged in the UI
		return cfg, nil
	}

	// Go's own check is off because VerifyConnection does it, so that the error
	// can say which certificate was presented. Every path below either verifies
	// a chain or matches a pin.
	cfg.InsecureSkipVerify = true //nolint:gosec // replaced by VerifyConnection below
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("proxmox presented no certificate")
		}
		leaf := cs.PeerCertificates[0]
		got := formatFingerprint(leaf.Raw)

		if pin != "" {
			sum := sha256.Sum256(leaf.Raw)
			if hex.EncodeToString(sum[:]) != pin {
				return fmt.Errorf("proxmox certificate fingerprint %s does not match the pinned one: "+
					"if the certificate was renewed, check it on the host and run ktrapp config init", got)
			}
			return nil
		}

		if err := verifyChain(cs.PeerCertificates, host, roots); err != nil {
			return &untrustedCertError{fingerprint: got, cause: err}
		}
		return nil
	}
	return cfg, nil
}

// verifyChain checks a presented chain for host; nil roots means the system's.
func verifyChain(chain []*x509.Certificate, host string, roots *x509.CertPool) error {
	opts := x509.VerifyOptions{DNSName: host, Roots: roots, Intermediates: x509.NewCertPool()}
	for _, c := range chain[1:] {
		opts.Intermediates.AddCert(c)
	}
	_, err := chain[0].Verify(opts)
	return err
}

// PeerCertificate returns the fingerprint of the certificate an endpoint
// presents and whether this machine already trusts it. It only does a TLS
// handshake. No request is made, so nothing secret is sent.
func PeerCertificate(ctx context.Context, endpoint string) (fingerprint string, trusted bool, err error) {
	endpoint, err = Endpoint(endpoint)
	if err != nil {
		return "", false, err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", false, err
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := tls.Dialer{Config: &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         u.Hostname(),
		InsecureSkipVerify: true, //nolint:gosec // the caller is asking what is there, not trusting it
	}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", false, err
	}
	defer conn.Close()
	chain := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(chain) == 0 {
		return "", false, errors.New("proxmox presented no certificate")
	}
	return formatFingerprint(chain[0].Raw), verifyChain(chain, u.Hostname(), nil) == nil, nil
}

// Privileges lists what the token may do anywhere in the Proxmox cluster.
func (p *Proxmox) Privileges(ctx context.Context) ([]string, error) {
	var byPath map[string]map[string]any
	if err := p.get(ctx, "/access/permissions", &byPath); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, privs := range byPath {
		for name := range privs {
			seen[Clean(name)] = true
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

type untrustedCertError struct {
	fingerprint string
	cause       error
}

func (e *untrustedCertError) Error() string {
	return fmt.Sprintf("proxmox certificate is not trusted (%v). It presented %s. "+
		"Run ktrapp config init to check it against the host and pin it", e.cause, e.fingerprint)
}

func (p *Proxmox) Name() string {
	if u, err := url.Parse(p.endpoint); err == nil && u.Host != "" {
		return "proxmox " + u.Hostname()
	}
	return "proxmox"
}

// get performs an authenticated GET and decodes the "data" envelope.
func (p *Proxmox) get(ctx context.Context, path string, into any) error {
	return p.do(ctx, http.MethodGet, path, into)
}

func (p *Proxmox) do(ctx context.Context, method, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, method, p.endpoint+"/api2/json"+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "PVEAPIToken="+p.token)

	resp, err := p.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			// url.Error repeats the URL; the cause is the useful part.
			return ue.Err
		}
		return err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return errors.New("401 unauthorized: check the token")
	case http.StatusForbidden:
		return errors.New("403 forbidden: the token lacks permission for this")
	default:
		return fmt.Errorf("unexpected status %s", resp.Status)
	}

	var payload struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxProxmoxBody)).Decode(&payload); err != nil {
		return fmt.Errorf("decode response: %w", err)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(payload.Data, into)
}

func (p *Proxmox) Fetch(ctx context.Context) Snapshot {
	snap := Snapshot{TakenAt: time.Now()}
	snap.Meta.ProxmoxName = Clean(p.Name())
	snap.Meta.TLSUnverified = p.unverified

	var resources []clusterResource
	if err := p.get(ctx, "/cluster/resources", &resources); err != nil {
		snap.Errors = append(snap.Errors, &SourceError{Source: "proxmox", Err: err})
		return snap
	}
	snap.Meta.PVEVersion = p.pveVersion(ctx)
	snap.Hosts, snap.VMs = convertResources(resources)
	return snap
}

func (p *Proxmox) pveVersion(ctx context.Context) string {
	p.mu.Lock()
	v := p.version
	p.mu.Unlock()
	if v != "" {
		return v
	}
	var out struct {
		Version string `json:"version"`
	}
	if err := p.get(ctx, "/version", &out); err != nil {
		return ""
	}
	p.mu.Lock()
	p.version = Clean(out.Version)
	p.mu.Unlock()
	return Clean(out.Version)
}

// clusterResource is the subset of /cluster/resources this tool reads. One
// request answers for every node of the Proxmox cluster.
type clusterResource struct {
	ID       string  `json:"id"`
	Type     string  `json:"type"` // qemu, lxc, node, storage, sdn, pool
	VMID     int     `json:"vmid"`
	Name     string  `json:"name"`
	Node     string  `json:"node"`
	Storage  string  `json:"storage"`
	Status   string  `json:"status"`
	CPU      float64 `json:"cpu"`
	MaxCPU   int     `json:"maxcpu"`
	Mem      int64   `json:"mem"`
	MaxMem   int64   `json:"maxmem"`
	Disk     int64   `json:"disk"`
	MaxDisk  int64   `json:"maxdisk"`
	Uptime   int64   `json:"uptime"`
	Template int     `json:"template"`
	Tags     string  `json:"tags"`
	NetIn    int64   `json:"netin"`
	NetOut   int64   `json:"netout"`
}

func convertResources(rs []clusterResource) ([]Host, []VM) {
	var (
		hosts   []Host
		vms     []VM
		storage = map[string][]Storage{}
	)

	for _, r := range rs {
		switch r.Type {
		case "node":
			h := Host{
				Name: Clean(r.Node), Status: Clean(r.Status),
				CPU: r.CPU, MaxCPU: r.MaxCPU, Mem: r.Mem, MaxMem: r.MaxMem,
				Disk: r.Disk, MaxDisk: r.MaxDisk, Uptime: time.Duration(r.Uptime) * time.Second,
			}
			h.Health = HealthOK
			if r.Status != "online" {
				h.Health = HealthDown
			}
			hosts = append(hosts, h)

		case "storage":
			s := Storage{Name: Clean(r.Storage), Host: Clean(r.Node), Status: Clean(r.Status), Used: r.Disk, Total: r.MaxDisk}
			storage[s.Host] = append(storage[s.Host], s)

		case "qemu", "lxc":
			// Templates are images, not running machines.
			if r.Template == 1 {
				continue
			}
			name := Clean(r.Name)
			if name == "" {
				name = fmt.Sprintf("vm-%d", r.VMID)
			}
			vm := VM{
				ID: r.VMID, Name: name, Host: Clean(r.Node), Type: r.Type,
				Status: Clean(r.Status), Health: vmHealth(r.Status),
				CPU: r.CPU, MaxCPU: r.MaxCPU, Mem: r.Mem, MaxMem: r.MaxMem, MaxDisk: r.MaxDisk,
				Uptime: time.Duration(r.Uptime) * time.Second,
				NetIn:  r.NetIn, NetOut: r.NetOut,
			}
			for _, t := range strings.FieldsFunc(r.Tags, func(c rune) bool { return c == ';' || c == ',' || c == ' ' }) {
				vm.Tags = append(vm.Tags, Clean(t))
			}
			vms = append(vms, vm)
		}
	}

	for i := range hosts {
		st := storage[hosts[i].Name]
		sort.Slice(st, func(a, b int) bool { return st[a].Name < st[b].Name })
		hosts[i].Storage = st
	}
	return hosts, vms
}

// vmHealth maps Proxmox states to a Health.
func vmHealth(status string) Health {
	switch strings.ToLower(status) {
	case "running":
		return HealthOK
	case "paused", "suspended", "prelaunch":
		return HealthWarning
	default:
		// Some VMs are meant to be off, so stopped is neutral.
		return HealthUnknown
	}
}

// safeSegment is what a node name or guest type may contain before it goes into
// an action URL. The values come from the API itself, but for actions they are
// checked anyway.
var safeSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)

func (p *Proxmox) guestPath(vm VM) (string, error) {
	if vm.Type != "qemu" && vm.Type != "lxc" {
		return "", fmt.Errorf("unknown guest type %q", vm.Type)
	}
	if !safeSegment.MatchString(vm.Host) || vm.ID <= 0 {
		return "", fmt.Errorf("refusing to act on %s/%d", vm.Host, vm.ID)
	}
	return fmt.Sprintf("/nodes/%s/%s/%d", url.PathEscape(vm.Host), vm.Type, vm.ID), nil
}

// Power asks Proxmox to change a guest's state. Only graceful actions exist;
// see Hypervisor.
func (p *Proxmox) Power(ctx context.Context, vm VM, action PowerAction) (string, error) {
	switch action {
	case PowerStart, PowerShutdown, PowerReboot:
	default:
		return "", fmt.Errorf("unsupported action %q", action)
	}
	base, err := p.guestPath(vm)
	if err != nil {
		return "", err
	}
	var upid string
	if err := p.do(ctx, http.MethodPost, base+"/status/"+string(action), &upid); err != nil {
		return "", err
	}
	return Clean(upid), nil
}

// Command reaches a guest over ssh. Proxmox has no shell into a guest that an
// API token can use, so this is the user's own ssh, with the address and user
// from cloud-init for when the ssh config doesn't know the VM. addr, when set,
// wins over the cloud-init address because it was seen working.
func (p *Proxmox) Command(ctx context.Context, vm VM, what GuestCommand, addr string) (*exec.Cmd, error) {
	var login Login
	if base, err := p.guestPath(vm); err == nil {
		// Without the config, ssh can still go by the name.
		var cfg map[string]any
		if p.get(ctx, base+"/config", &cfg) == nil {
			login = cloudInitLogin(vm.Type, cfg)
		}
	}
	if addr != "" {
		login.Addr = addr
	}
	return sshCommand(ctx, vm.Name, login, what)
}

// sensitiveKey matches config keys whose values should not be shown, even
// though Proxmox already masks some of them.
var sensitiveKey = regexp.MustCompile(`(?i)pass|secret|token|key$`)

// Describe renders a guest's configuration and live status.
func (p *Proxmox) Describe(ctx context.Context, vm VM) (string, error) {
	base, err := p.guestPath(vm)
	if err != nil {
		return "", err
	}
	var cfg map[string]any
	if err := p.get(ctx, base+"/config", &cfg); err != nil {
		return "", err
	}
	var status map[string]any
	_ = p.get(ctx, base+"/status/current", &status)
	return renderGuest(vm, cfg, status), nil
}

func renderGuest(vm VM, cfg, status map[string]any) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Name:       %s\n", vm.Name)
	fmt.Fprintf(&b, "VMID:       %d\n", vm.ID)
	fmt.Fprintf(&b, "Type:       %s\n", vm.Type)
	fmt.Fprintf(&b, "Host:       %s\n", vm.Host)
	fmt.Fprintf(&b, "Status:     %s\n", vm.Status)
	if vm.KubeNode != "" {
		fmt.Fprintf(&b, "K8s node:   %s\n", vm.KubeNode)
	}
	if len(vm.Tags) > 0 {
		fmt.Fprintf(&b, "Tags:       %s\n", strings.Join(vm.Tags, ", "))
	}

	section := func(title string, m map[string]any) {
		if len(m) == 0 {
			return
		}
		fmt.Fprintf(&b, "\n%s:\n", title)
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := str(m[k])
			if sensitiveKey.MatchString(k) && k != "sshkeys" {
				v = "<hidden>"
			}
			if k == "sshkeys" {
				v = "<" + fmt.Sprint(strings.Count(urlUnescape(v), "ssh-")) + " public key(s)>"
			}
			fmt.Fprintf(&b, "  %-14s %s\n", Clean(k)+":", Clean(v))
		}
	}
	section("Config", cfg)

	if len(status) > 0 {
		live := map[string]any{}
		for _, k := range []string{"qmpstatus", "pid", "ha", "running-machine", "running-qemu", "agent", "lock"} {
			if v, ok := status[k]; ok {
				live[k] = v
			}
		}
		section("Live status", live)
	}
	return b.String()
}

func urlUnescape(s string) string {
	if u, err := url.QueryUnescape(s); err == nil {
		return u
	}
	return s
}
