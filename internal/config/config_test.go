package config

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	tokenA  = "ktrapp@pve!lab=11111111-aaaa-4aaa-8aaa-111111111111"
	tokenB  = "root@pam!tf=22222222-bbbb-4bbb-8bbb-222222222222"
	secretA = "11111111-aaaa"
	pinA    = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
)

// home gives the test its own ~ and, if body is not "", a config in it.
func home(t *testing.T, body string) *Config {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv(EnvPath, "")
	c := &Config{Path: filepath.Join(dir, ".ktrapp", "config")}
	if body != "" {
		put(t, c.Path, body, 0o600)
	}
	return c
}

func put(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // not subject to the umask
		t.Fatal(err)
	}
}

func wantErr(t *testing.T, err error, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error, want one mentioning %q", parts)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("error %q does not mention %q", err, p)
		}
	}
}

func TestMissingConfigIsFineUnlessNamed(t *testing.T) {
	home(t, "")
	if c, err := Load(); err != nil || c.Found {
		t.Errorf("Load = %+v, %v", c, err)
	}
	t.Setenv(EnvPath, filepath.Join(t.TempDir(), "nope"))
	c, err := Load()
	wantErr(t, err, "nope")
	// config init has to be able to create it there.
	if !errors.Is(err, fs.ErrNotExist) || c == nil || c.Path != os.Getenv(EnvPath) {
		t.Errorf("Load = %+v, %v", c, err)
	}
}

func TestConfigBecomesFlags(t *testing.T) {
	home(t, `
kubernetes: {kubeconfig: ~/.kube/lab, context: homelab, namespace: web}
readonly: true
protect: ""
interval: 10s
view: pods
animate: false
`)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"kubeconfig": filepath.Join(os.Getenv("HOME"), ".kube/lab"), "context": "homelab", "namespace": "web",
		"readonly": "true", "protect": "", "interval": "10s", "view": "pods", "no-anim": "true",
	}
	if got := c.File.Flags(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Flags() = %v\nwant      %v", got, want)
	}
}

// A mistyped safeguard has to be an error.
func TestMistakesAreErrorsNotDefaults(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"typo":            {"readonyl: true", "readonyl"},
		"wrong case":      {"readOnly: true", "readOnly"},
		"nested typo":     {"proxmox: {fingerprnt: x}", "fingerprnt"},
		"insecure":        {"proxmox: {insecure: true}", "insecure"},
		"twice":           {"readonly: true\nreadonly: false", "readonly"},
		"wrong type":      {"readonly: maybe", "readonly"},
		"second document": {"view: pods\n---\nreadonly: true", "one YAML document"},
		"relative path":   {"kubernetes: {kubeconfig: ./kubeconfig}", "absolute"},
		"plain http":      {"proxmox: {endpoint: 'http://pve:8006'}", "https"},
		"bad pin":         {"proxmox: {fingerprint: abcd}", "SHA-256"},
		"not yaml":        {"a: b: c", "yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			c := home(t, tc.body)
			_, err := Load()
			wantErr(t, err, tc.want, c.Path)
		})
	}
	home(t, "---\n# a leading marker is ordinary YAML\nreadonly: true\n")
	if _, err := Load(); err != nil {
		t.Error(err)
	}
}

func TestTokenInConfigIsRefusedWithoutRepeatingIt(t *testing.T) {
	for _, body := range []string{
		"proxmox: {token: '" + tokenA + "'}",
		"proxmox: {endpoint: 'https://pve:8006', apiToken: '" + tokenA + "'}",
		"view: '" + tokenA + "'",
		"proxmox:\n  token: " + tokenA + "\n bad indent: x",
		tokenA,
	} {
		home(t, body)
		_, err := Load()
		wantErr(t, err)
		if strings.Contains(err.Error(), secretA) {
			t.Errorf("the error repeats the token: %v", err)
		}
	}
}

func TestUnsafeFilesAreRefused(t *testing.T) {
	const body = "proxmox: {endpoint: 'https://pve:8006', fingerprint: " + pinA + "}"
	load := func() error {
		c, err := Load()
		if err != nil {
			return err
		}
		_, err = c.ResolveProxmox(ProxmoxFlags{}, Env{Token: tokenB})
		return err
	}
	for name, tc := range map[string]struct {
		change func(c *Config)
		want   string
	}{
		"config writable by group": {func(c *Config) { os.Chmod(c.Path, 0o660) }, "chmod 600"},
		"config writable by all":   {func(c *Config) { os.Chmod(c.Path, 0o602) }, "chmod 600"},
		"token readable by group":  {func(c *Config) { os.Chmod(c.TokenPath(), 0o640) }, "chmod 600"},
		"token readable by all":    {func(c *Config) { os.Chmod(c.TokenPath(), 0o604) }, "chmod 600"},
		"directory writable":       {func(c *Config) { os.Chmod(filepath.Dir(c.Path), 0o770) }, "chmod 700"},
		"token is a symlink": {func(c *Config) {
			real := filepath.Join(filepath.Dir(c.Path), "elsewhere")
			os.Rename(c.TokenPath(), real)
			os.Symlink(real, c.TokenPath())
		}, "symlink"},
		"token is a pipe": {func(c *Config) {
			os.Remove(c.TokenPath())
			syscall.Mkfifo(c.TokenPath(), 0o600)
		}, "regular file"},
		"token is a directory": {func(c *Config) {
			os.Remove(c.TokenPath())
			os.Mkdir(c.TokenPath(), 0o700)
		}, "regular file"},
		"token is something else": {func(c *Config) { put(t, c.TokenPath(), "-----BEGIN KEY-----\nhunter2", 0o600) }, "user@realm"},
	} {
		t.Run(name, func(t *testing.T) {
			c := home(t, body)
			put(t, c.TokenPath(), tokenA, 0o600)
			if err := load(); err != nil {
				t.Fatalf("refused before the change: %v", err)
			}
			tc.change(c)
			err := load()
			// Falling back to the environment would hide the problem.
			wantErr(t, err, tc.want)
			if strings.Contains(err.Error(), secretA) || strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the error repeats the file: %v", err)
			}
		})
	}
	t.Run("readable config is fine", func(t *testing.T) {
		c := home(t, body)
		os.Chmod(c.Path, 0o644)
		if err := load(); err != nil {
			t.Error(err)
		}
	})
}

func TestCredentialsStayWithTheirEndpoint(t *testing.T) {
	c := home(t, "proxmox: {endpoint: 'https://pve:8006', fingerprint: "+pinA+"}")
	put(t, c.TokenPath(), tokenA+"\n", 0o600)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	env := Env{Endpoint: "https://env:8006", Token: tokenB, Fingerprint: strings.Repeat("ee", 32)}

	for name, tc := range map[string]struct {
		flags                ProxmoxFlags
		env                  Env
		endpoint, token, pin string
		err                  error
	}{
		"config beats environment": {env: env, endpoint: "https://pve:8006", token: tokenA, pin: pinA},
		"same host by flag":        {flags: ProxmoxFlags{Endpoint: "https://PVE:8006/"}, endpoint: "https://pve:8006", token: tokenA, pin: pinA},
		"other host gets nothing":  {flags: ProxmoxFlags{Endpoint: "https://other:8006"}, endpoint: "https://other:8006", err: ErrNoToken},
		"other port gets nothing":  {flags: ProxmoxFlags{Endpoint: "https://pve:9999"}, endpoint: "https://pve:9999", err: ErrNoToken},
		"other host, env token":    {flags: ProxmoxFlags{Endpoint: "https://other:8006"}, env: Env{Token: tokenB}, endpoint: "https://other:8006", token: tokenB},
		"pin by flag":              {flags: ProxmoxFlags{Fingerprint: strings.Repeat("ff", 32)}, endpoint: "https://pve:8006", token: tokenA, pin: strings.Repeat("ff", 32)},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := c.ResolveProxmox(tc.flags, tc.env)
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			if got.Endpoint != tc.endpoint || got.Token != tc.token || got.Fingerprint != tc.pin {
				t.Errorf("got endpoint %s, token from %q, pin %q", got.Endpoint, got.TokenFrom, got.Fingerprint)
			}
		})
	}

	t.Run("environment alone", func(t *testing.T) {
		got, err := (&Config{Path: filepath.Join(t.TempDir(), "config")}).ResolveProxmox(ProxmoxFlags{}, env)
		if err != nil || got.Endpoint != env.Endpoint || got.Token != tokenB || got.Fingerprint != env.Fingerprint {
			t.Errorf("got %s from %s, %v", got.Endpoint, got.EndpointFrom, err)
		}
	})
	t.Run("nothing configured", func(t *testing.T) {
		if got, err := (&Config{Path: "/nonexistent/config"}).ResolveProxmox(ProxmoxFlags{}, Env{Token: tokenB}); err != nil || got.Endpoint != "" {
			t.Errorf("got %q, %v", got.Endpoint, err)
		}
	})
}

func TestChildProcessesDoNotInheritTheToken(t *testing.T) {
	t.Setenv(EnvToken, tokenB)
	if TakeEnv().Token != tokenB {
		t.Fatal("token not read")
	}
	out, err := exec.Command("env").Output()
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte(EnvToken)) {
		t.Error("a child process can still see the token")
	}
}

// --- setup ------------------------------------------------------------------

// pve is a fake Proxmox that records every token it is sent.
func pve(t *testing.T, accept string) (srv *httptest.Server, sent *[]string) {
	t.Helper()
	sent = &[]string{}
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "PVEAPIToken=")
		*sent = append(*sent, token)
		if token != accept {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":{"/":{"VM.Audit":1,"Sys.Audit":1,"VM.PowerMgmt":1,"VM.Allocate":1}}}`)
	}))
	srv.Config.ErrorLog = nil
	t.Cleanup(srv.Close)
	return srv, sent
}

func fingerprint(srv *httptest.Server) string {
	return fmt.Sprintf("%x", sha256.Sum256(srv.Certificate().Raw))
}

// setup runs Setup with typed answers and one hidden answer per secret.
func setup(t *testing.T, c *Config, answers []string, secrets ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out bytes.Buffer
	con := &Console{
		in:  bufio.NewReader(strings.NewReader(strings.Join(answers, "\n") + "\n")),
		out: &out,
		secret: func() (string, error) {
			if len(secrets) == 0 {
				return "", errors.New("asked for a token too many times")
			}
			s := secrets[0]
			secrets = secrets[1:]
			return s, nil
		},
	}
	err := Setup(ctx, c, con, []string{"homelab", "prod"}, "homelab")
	if strings.Contains(out.String(), secretA) {
		t.Errorf("the token was printed:\n%s", out.String())
	}
	return out.String(), err
}

func TestSetupWritesPrivateFilesThatLoadBack(t *testing.T) {
	old := syscall.Umask(0) // the most permissive umask must not matter
	defer syscall.Umask(old)

	srv, _ := pve(t, tokenA)
	c := home(t, "")
	out, err := setup(t, c, []string{"nope", "homelab", srv.URL, "sha256 Fingerprint=" + fingerprint(srv)}, "garbage", tokenA)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for path, want := range map[string]os.FileMode{filepath.Dir(c.Path): 0o700, c.Path: 0o600, c.TokenPath(): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s has mode %04o, want %04o", path, got, want)
		}
	}
	if b, _ := os.ReadFile(c.Path); bytes.Contains(b, []byte(secretA)) {
		t.Error("the token ended up in the config file")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(c.Path), ".ktrapp-*")); len(left) > 0 {
		t.Errorf("left behind %v", left)
	}
	if !strings.Contains(out, "VM.Allocate") {
		t.Errorf("no warning about a token that can do too much:\n%s", out)
	}

	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	target, err := got.ResolveProxmox(ProxmoxFlags{}, Env{})
	if err != nil || target.Token != tokenA || target.Endpoint != srv.URL || got.File.Kubernetes.Context != "homelab" {
		t.Errorf("loaded back %+v, %v", got.File, err)
	}
}

func TestSetupSavesNothingUnlessEverythingWorked(t *testing.T) {
	for name, tc := range map[string]struct {
		confirm, token, want string
		requests             int
	}{
		"fingerprint does not match": {strings.Repeat("00", 32), tokenA, "not confirmed", 0},
		"y is not yes":               {"y", tokenA, "not confirmed", 0},
		"empty is not yes":           {"", tokenA, "not confirmed", 0},
		"token refused":              {"yes", tokenB, "401", 1},
	} {
		t.Run(name, func(t *testing.T) {
			srv, sent := pve(t, tokenA)
			c := home(t, "")
			_, err := setup(t, c, []string{"", srv.URL, tc.confirm}, tc.token)
			wantErr(t, err, tc.want)
			if len(*sent) != tc.requests {
				t.Errorf("sent %d requests, want %d", len(*sent), tc.requests)
			}
			if _, err := os.Stat(filepath.Dir(c.Path)); !os.IsNotExist(err) {
				t.Error("something was written")
			}
		})
	}
}

func TestSetupAgainKeepsWhatIsThere(t *testing.T) {
	srv, sent := pve(t, tokenA)
	c := home(t, "readonly: true\nproxmox: {endpoint: '"+srv.URL+"', fingerprint: "+fingerprint(srv)+"}")
	put(t, c.TokenPath(), tokenA, 0o600)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	out, err := setup(t, c, []string{"", ""}, "") // enter, enter, enter
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "still the one you pinned") {
		t.Errorf("known certificate was questioned again:\n%s", out)
	}
	if c, err = Load(); err != nil || c.File.ReadOnly == nil || !*c.File.ReadOnly {
		t.Errorf("readonly was lost: %+v, %v", c, err)
	}

	// A different host: the stored token must be neither offered nor sent.
	other, otherSent := pve(t, tokenB)
	before := len(*sent)
	out, err = setup(t, c, []string{"", other.URL, "yes"}, "", tokenB)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if strings.Contains(out, "keep ktrapp@pve!lab") || len(*sent) != before || fmt.Sprint(*otherSent) != fmt.Sprint([]string{tokenB}) {
		t.Errorf("the old token was offered or sent to a new host:\n%s", out)
	}
}

func TestSetupWarnsWhenAPinnedCertificateChanged(t *testing.T) {
	srv, sent := pve(t, tokenA)
	home(t, "proxmox: {endpoint: '"+srv.URL+"', fingerprint: "+pinA+"}")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	out, err := setup(t, c, []string{"", "", "no"}, tokenA)
	wantErr(t, err, "not confirmed")
	if !strings.Contains(out, "WARNING") || len(*sent) != 0 {
		t.Errorf("no warning, or a request was made (%d):\n%s", len(*sent), out)
	}
}

func TestRejectedTokenSaysWhichPartIsMissing(t *testing.T) {
	id, secret, _ := strings.Cut(tokenA, "=")
	for in, want := range map[string]string{
		"":                    "Nothing was entered",
		secret:                "only the secret",
		id:                    "only the token's ID",
		"│ value │ " + secret: "not a Proxmox API token",
	} {
		got := tokenProblem(in)
		if !strings.Contains(got, want) || strings.Contains(got, secretA) {
			t.Errorf("got %q, want it to say %q and not repeat the token", got, want)
		}
	}
}
