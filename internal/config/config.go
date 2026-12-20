// Package config reads ~/.ktrapp: where the lab is and how to reach it.
//
// There are two files. "config" has the settings and "proxmox-token" has the
// API token, so the config can be shared without leaking anything.
//
// A broken file is an error. Falling back to the defaults would turn a mistyped
// "readonly" into a session that can delete things.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	k8sjson "sigs.k8s.io/json"
	"sigs.k8s.io/yaml"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// EnvPath points at a different config file, like $KUBECONFIG does. The token
// file is read from the same directory.
const EnvPath = "KTRAPP_CONFIG"

// Used for anything the config does not set. EnvToken is the variable the
// Terraform provider for Proxmox reads.
const (
	EnvEndpoint    = "PROXMOX_VE_ENDPOINT"
	EnvToken       = "PROXMOX_VE_API_TOKEN"
	EnvFingerprint = "PROXMOX_VE_FINGERPRINT"
)

// File is the config file. Pointers tell "not set" from a deliberate false or
// empty value.
type File struct {
	Kubernetes   Kubernetes `json:"kubernetes,omitzero"`
	Proxmox      Proxmox    `json:"proxmox,omitzero"`
	Alertmanager string     `json:"alertmanager,omitempty"`
	ReadOnly     *bool      `json:"readonly,omitempty"`
	Protect      *string    `json:"protect,omitempty"`
	Interval     string     `json:"interval,omitempty"`
	View         string     `json:"view,omitempty"`
	Animate      *bool      `json:"animate,omitempty"`
}

type Kubernetes struct {
	Kubeconfig string `json:"kubeconfig,omitempty"`
	Context    string `json:"context,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
}

// There is no "insecure" setting. Skipping TLS verification has to be asked for
// on every run, with --proxmox-insecure.
type Proxmox struct {
	Endpoint    string `json:"endpoint,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	CAFile      string `json:"caFile,omitempty"`
}

// Config is a loaded config file and where it came from.
type Config struct {
	Path  string
	Found bool
	File  File
}

// TokenPath is where the Proxmox token is kept.
func (c *Config) TokenPath() string { return filepath.Join(filepath.Dir(c.Path), "proxmox-token") }

// Load reads the config. A missing file is an empty config, unless $KTRAPP_CONFIG
// asked for it by name: then it is fs.ErrNotExist, with the empty config for a
// caller that is about to create it.
func Load() (*Config, error) {
	path := os.Getenv(EnvPath)
	named := path != ""
	if named {
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		path = abs
	} else {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("find your home directory: %w", err)
		}
		path = filepath.Join(home, ".ktrapp", "config")
	}

	c := &Config{Path: path}
	data, err := read(path, settings)
	if errors.Is(err, fs.ErrNotExist) && !named {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	c.Found = true
	if c.File, err = parse(data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

var (
	secretKey   = regexp.MustCompile(`(?i)token|secret|passw|apikey|credential`)
	secretValue = regexp.MustCompile(`![A-Za-z0-9._-]+=\S`)
	docStart    = regexp.MustCompile(`(?m)^---(\s|$)`)
)

func parse(data []byte) (File, error) {
	var f File

	// Check for a token first, so no other error can end up quoting it.
	var raw any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		if secretKey.Match(data) || secretValue.Match(data) {
			return f, errors.New("not valid YAML")
		}
		return f, err
	}
	if hasSecret(raw) {
		return f, errors.New("this file must not hold a token or password. Take it out and run " +
			"ktrapp config init, which stores the token in a file of its own")
	}

	// The parser stops after the first document and would ignore the rest.
	docs := 0
	for _, d := range docStart.Split(string(data), -1) {
		var x any
		if yaml.Unmarshal([]byte(d), &x) != nil || x != nil {
			docs++
		}
	}
	if docs > 1 {
		return f, errors.New("only one YAML document is allowed; everything after --- would be ignored")
	}

	js, err := yaml.YAMLToJSONStrict(data)
	if err != nil {
		return f, err // a key given twice
	}
	strict, err := k8sjson.UnmarshalStrict(js, &f)
	if err != nil {
		return f, err
	}
	if len(strict) > 0 {
		return f, errors.Join(strict...) // a key that does not exist
	}

	for _, p := range []*string{&f.Kubernetes.Kubeconfig, &f.Proxmox.CAFile} {
		if *p, err = absolute(*p); err != nil {
			return f, err
		}
	}
	if f.Proxmox.Endpoint != "" {
		if f.Proxmox.Endpoint, err = provider.Endpoint(f.Proxmox.Endpoint); err != nil {
			return f, err
		}
	}
	if f.Proxmox.Fingerprint != "" {
		if _, err := provider.NormalizeFingerprint(f.Proxmox.Fingerprint); err != nil {
			return f, err
		}
	}
	return f, nil
}

func hasSecret(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if secretKey.MatchString(k) || hasSecret(x) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if hasSecret(x) {
				return true
			}
		}
	case string:
		return secretValue.MatchString(v)
	}
	return false
}

// absolute expands ~/ and refuses relative paths, which would depend on the
// directory ktrapp is started from. A kubeconfig can name programs to run, so
// it has to be the right file.
func absolute(p string) (string, error) {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, rest), nil
	}
	if p != "" && !filepath.IsAbs(p) {
		return "", fmt.Errorf("%q must be an absolute path or start with ~/", p)
	}
	return p, nil
}

// Flags returns the file's settings as flag values, so both are parsed and
// checked by the same code. Proxmox is handled by ResolveProxmox.
func (f File) Flags() map[string]string {
	out := map[string]string{}
	for name, v := range map[string]string{
		"kubeconfig":   f.Kubernetes.Kubeconfig,
		"context":      f.Kubernetes.Context,
		"namespace":    f.Kubernetes.Namespace,
		"alertmanager": f.Alertmanager,
		"interval":     f.Interval,
		"view":         f.View,
	} {
		if v != "" {
			out[name] = v
		}
	}
	if f.Protect != nil {
		out["protect"] = *f.Protect
	}
	if f.ReadOnly != nil {
		out["readonly"] = fmt.Sprint(*f.ReadOnly)
	}
	if f.Animate != nil {
		out["no-anim"] = fmt.Sprint(!*f.Animate)
	}
	return out
}

// --- proxmox ----------------------------------------------------------------

// ErrNoToken means an endpoint is configured but no token goes with it.
var ErrNoToken = errors.New("no API token")

// Target is a Proxmox endpoint with the credentials that belong to it, and
// where each came from.
type Target struct {
	Endpoint, Token, Fingerprint string
	CA                           []byte

	EndpointFrom, TokenFrom, TrustFrom string
}

// ProxmoxFlags is what the command line said about Proxmox.
type ProxmoxFlags struct{ Endpoint, Fingerprint, CAFile string }

// Env is the part of the environment that concerns Proxmox.
type Env struct{ Endpoint, Token, Fingerprint string }

// TakeEnv reads the Proxmox variables and unsets the token, so kubectl, $EDITOR
// and kubeconfig credential plugins don't inherit it.
func TakeEnv() Env {
	e := Env{Endpoint: os.Getenv(EnvEndpoint), Token: os.Getenv(EnvToken), Fingerprint: os.Getenv(EnvFingerprint)}
	_ = os.Unsetenv(EnvToken)
	return e
}

// ResolveProxmox picks the endpoint and the credentials that go with it.
//
// Flags win over the config file, which wins over the environment. The stored
// token, pin and CA are only used with the stored endpoint, so --proxmox with
// another host never gets this one's token. A zero Target means Proxmox is not
// configured.
func (c *Config) ResolveProxmox(fl ProxmoxFlags, env Env) (Target, error) {
	var t Target
	var err error
	stored := c.File.Proxmox

	switch {
	case fl.Endpoint != "":
		t.Endpoint, t.EndpointFrom = fl.Endpoint, "--proxmox"
	case stored.Endpoint != "":
		t.Endpoint, t.EndpointFrom = stored.Endpoint, c.Path
	case env.Endpoint != "":
		t.Endpoint, t.EndpointFrom = env.Endpoint, "$"+EnvEndpoint
	default:
		return t, nil
	}
	if t.Endpoint, err = provider.Endpoint(t.Endpoint); err != nil {
		return t, fmt.Errorf("%s: %w", t.EndpointFrom, err)
	}
	ours := t.Endpoint == stored.Endpoint

	// What to trust. One source decides; they are never combined.
	caFile := ""
	switch {
	case fl.Fingerprint != "" || fl.CAFile != "":
		t.Fingerprint, caFile, t.TrustFrom = fl.Fingerprint, fl.CAFile, "command line"
	case ours && (stored.Fingerprint != "" || stored.CAFile != ""):
		t.Fingerprint, caFile, t.TrustFrom = stored.Fingerprint, stored.CAFile, c.Path
	case env.Fingerprint != "":
		t.Fingerprint, t.TrustFrom = env.Fingerprint, "$"+EnvFingerprint
	default:
		t.TrustFrom = "system CAs"
	}
	if caFile != "" {
		if t.CA, err = read(caFile, settings); err != nil {
			return t, err
		}
	}

	if ours {
		data, err := read(c.TokenPath(), secret)
		switch {
		case err == nil:
			t.Token, t.TokenFrom = strings.TrimSpace(string(data)), c.TokenPath()
			if _, err := provider.TokenID(t.Token); err != nil {
				return t, fmt.Errorf("%s: %w", c.TokenPath(), err)
			}
			return t, nil
		case !errors.Is(err, fs.ErrNotExist):
			return t, err
		}
	}
	if env.Token == "" {
		return t, fmt.Errorf("%w for %s: run ktrapp config init, or set %s", ErrNoToken, t.Endpoint, EnvToken)
	}
	t.Token, t.TokenFrom = env.Token, "$"+EnvToken
	return t, nil
}

// --- files ------------------------------------------------------------------

type sensitivity int

const (
	settings sensitivity = iota // others may read it, only you may change it
	secret                      // nobody else may do either
)

const maxSize = 1 << 20

// read opens a file and checks its owner and mode before using it.
//
// The checks run on the open file, so it can't be swapped in between. Files
// owned by root are accepted, since root can change everything here anyway.
func read(path string, s sensitivity) ([]byte, error) {
	// O_NONBLOCK, so a FIFO here is refused below instead of hanging on open.
	mode := os.O_RDONLY | syscall.O_NONBLOCK
	if s == secret {
		mode |= syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, mode, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s is a symlink; the token has to be a real file there", path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if err := checkOwner(path, fi); err != nil {
		return nil, err
	}
	perm := fi.Mode().Perm()
	switch {
	case s == secret && perm&0o077 != 0:
		return nil, fmt.Errorf("%s can be accessed by other users (mode %04o), so it was not used. Run: chmod 600 %s", path, perm, path)
	case perm&0o022 != 0:
		return nil, fmt.Errorf("%s can be changed by other users (mode %04o), so it was not used. Run: chmod 600 %s", path, perm, path)
	}
	if err := checkDir(filepath.Dir(path)); err != nil {
		return nil, err
	}

	data, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSize {
		return nil, fmt.Errorf("%s is too big to be what it should be", path)
	}
	return data, nil
}

func checkOwner(path string, fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot tell who owns %s", path)
	}
	if uid := int(st.Uid); uid != os.Geteuid() && uid != 0 {
		return fmt.Errorf("%s belongs to another user (uid %d), so it was not used", path, uid)
	}
	return nil
}

// checkDir makes sure nobody else can replace the files in a directory. Sticky
// directories like /tmp are fine, because others can't rename or delete your
// files there.
func checkDir(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if err := checkOwner(dir, fi); err != nil {
		return err
	}
	if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&fs.ModeSticky == 0 {
		return fmt.Errorf("other users can replace files in %s (mode %04o). Run: chmod 700 %s", dir, fi.Mode().Perm(), dir)
	}
	return nil
}

// Save writes the config file, and the token when there is a new one.
func (c *Config) Save(token string) error {
	data, err := yaml.Marshal(c.File)
	if err != nil {
		return err
	}
	// What is written has to be readable again, or the next start fails.
	if _, err := parse(data); err != nil {
		return err
	}
	if token != "" {
		if err := write(c.TokenPath(), []byte(token+"\n")); err != nil {
			return err
		}
	}
	path := c.Path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real // a config linked from a dotfiles repo stays linked
	}
	head := "# ktrapp. No secrets in here: the Proxmox token is in proxmox-token.\n"
	return write(path, append([]byte(head), bytes.TrimPrefix(data, []byte("{}\n"))...))
}

// write replaces a file with a rename, so a crash can't leave it half written.
// The new file is created with mode 0600, not chmodded afterwards.
func write(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := checkDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".ktrapp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // no-op once renamed
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
