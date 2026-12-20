// Command ktrapp is a terminal dashboard for a lab: Proxmox hosts and VMs,
// Kubernetes resources, alerts, logs and shells, drawn as a solar system.
//
// Settings come from flags, then ~/.ktrapp/config, then the environment. With
// --demo it runs against an in-memory lab and needs no cluster or network.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"regexp"
	"text/tabwriter"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/klog/v2"

	"github.com/victor-trapp/ktrapp/internal/config"
	"github.com/victor-trapp/ktrapp/internal/provider"
	"github.com/victor-trapp/ktrapp/internal/ui"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "ktrapp:", err)
		os.Exit(1)
	}
}

const usage = `ktrapp · a planetary dashboard for the lab

usage:
  ktrapp [flags]        open the dashboard
  ktrapp config init    set up Kubernetes and Proxmox, step by step
  ktrapp config view    show the settings in use and where each comes from

Settings are read from flags, then ~/.ktrapp/config (or $KTRAPP_CONFIG), then
the environment.

flags:
`

// flags are the command-line flags. The config file fills in the ones that were
// not given, so both go through the same checks.
type flags struct {
	set   *flag.FlagSet
	given map[string]bool

	demo, noKube, noProxmox, insecure, readOnly, noAnim, version *bool
	kubeconfig, context, namespace, alertmanager, protect, view  *string
	endpoint, fingerprint, ca                                    *string
	interval                                                     *time.Duration
}

func newFlags() *flags {
	fs := flag.NewFlagSet("ktrapp", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // errors are returned and printed once, by main
	return &flags{
		set:          fs,
		given:        map[string]bool{},
		demo:         fs.Bool("demo", false, "use an in-memory demo lab instead of real infrastructure"),
		kubeconfig:   fs.String("kubeconfig", "", "path to kubeconfig (default: $KUBECONFIG, then ~/.kube/config)"),
		context:      fs.String("context", "", "kubeconfig context to use (default: current-context)"),
		namespace:    fs.String("namespace", "", "start scoped to one namespace (default: all)"),
		noKube:       fs.Bool("no-kube", false, "skip Kubernetes; show Proxmox only"),
		endpoint:     fs.String("proxmox", "", "Proxmox endpoint, e.g. https://10.0.0.10:8006"),
		fingerprint:  fs.String("proxmox-fingerprint", "", "pin the Proxmox certificate by SHA-256 fingerprint"),
		ca:           fs.String("proxmox-ca", "", "PEM file with the Proxmox CA (a copy of /etc/pve/pve-root-ca.pem)"),
		insecure:     fs.Bool("proxmox-insecure", false, "skip Proxmox TLS verification for this run (shown in the header)"),
		noProxmox:    fs.Bool("no-proxmox", false, "skip Proxmox even if configured"),
		alertmanager: fs.String("alertmanager", "", "Alertmanager URL to read alerts from, e.g. http://127.0.0.1:9093"),
		readOnly:     fs.Bool("readonly", false, "disable every action that changes something: delete, scale, restart, shell, top, edit, port-forward, VM power"),
		protect:      fs.String("protect", "(?i)prod", "regexp of contexts/namespaces where destructive actions need the name typed out; empty disables"),
		interval:     fs.Duration("interval", 5*time.Second, "refresh interval; 0 refreshes only on ctrl+r"),
		noAnim:       fs.Bool("no-anim", false, "keep the planets still"),
		view:         fs.String("view", "", "first view: system, hosts, vms, nodes, pods, alerts, events, or any resource"),
		version:      fs.Bool("version", false, "print version and exit"),
	}
}

func (f *flags) parse(args []string) error {
	if err := f.set.Parse(args); err != nil {
		return err
	}
	// Go's flag package stops at the first word that isn't a flag, so "ktrapp
	// pods --readonly" would ignore --readonly.
	if f.set.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q; see ktrapp --help", f.set.Arg(0))
	}
	f.set.Visit(func(x *flag.Flag) { f.given[x.Name] = true })
	return nil
}

// fill applies the config file to every flag the command line left alone.
func (f *flags) fill(c *config.Config) error {
	for name, value := range c.File.Flags() {
		if f.given[name] {
			continue
		}
		if err := f.set.Set(name, value); err != nil {
			return fmt.Errorf("%s: %s: %w", c.Path, name, err)
		}
	}
	return nil
}

func (f *flags) proxmox() config.ProxmoxFlags {
	return config.ProxmoxFlags{Endpoint: *f.endpoint, Fingerprint: *f.fingerprint, CAFile: *f.ca}
}

func run(args []string) error {
	// Before anything else, so no child process can inherit the token.
	env := config.TakeEnv()

	// client-go logs through klog to stderr, which would print over the UI and
	// can include request URLs. SetOutput is not enough, because klog copies
	// errors to stderr as well.
	klog.SetSlogLogger(slog.New(slog.DiscardHandler))

	if len(args) > 0 && args[0] == "config" {
		return runConfig(args[1:], env)
	}

	f := newFlags()
	if err := f.parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Print(usage)
			f.set.SetOutput(os.Stdout)
			f.set.PrintDefaults()
			return nil
		}
		return err
	}
	if *f.version {
		fmt.Println("ktrapp", version)
		return nil
	}

	// The demo touches nothing real, so a broken config must not stop it.
	cfg := &config.Config{}
	if !*f.demo {
		var err error
		if cfg, err = config.Load(); err != nil {
			return err
		}
		if err := f.fill(cfg); err != nil {
			return err
		}
	}

	opts, err := options(f, cfg, env)
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(ui.New(opts), tea.WithAltScreen()).Run()
	return err
}

func options(f *flags, cfg *config.Config, env config.Env) (ui.Options, error) {
	opts := ui.Options{ReadOnly: *f.readOnly, Interval: *f.interval, Animate: !*f.noAnim, Start: *f.view, Skipped: map[string]string{}}

	if *f.protect != "" {
		re, err := regexp.Compile(*f.protect)
		if err != nil {
			return opts, fmt.Errorf("protect: %w", err)
		}
		opts.Protect = re
	}

	// Anything faster only loads the API server.
	switch {
	case opts.Interval == 0:
		opts.Interval = -1
	case opts.Interval < 2*time.Second:
		opts.Interval = 2 * time.Second
	}

	if *f.demo {
		fx := provider.NewFixture()
		opts.Kube, opts.Hyper = fx.Cluster(), fx.Hypervisor()
		return opts, nil
	}

	if !*f.noKube {
		if *f.namespace != "" && !provider.ValidNamespace(*f.namespace) {
			return opts, fmt.Errorf("namespace %q is not a valid namespace name", *f.namespace)
		}
		kube, err := provider.NewKube(*f.kubeconfig, *f.context, *f.namespace)
		if err != nil {
			opts.Skipped["kubernetes"] = err.Error()
		} else {
			opts.Kube = kube
		}
	}
	if !*f.noProxmox {
		t, err := cfg.ResolveProxmox(f.proxmox(), env)
		switch {
		case errors.Is(err, config.ErrNoToken):
			// The cluster is still worth showing.
			opts.Skipped["proxmox"] = err.Error()
		case err != nil:
			return opts, err
		case t.Endpoint != "":
			px, err := provider.NewProxmox(t.Endpoint, t.Token, provider.TLSOptions{Fingerprint: t.Fingerprint, CA: t.CA, Insecure: *f.insecure})
			if err != nil {
				return opts, fmt.Errorf("proxmox: %w", err)
			}
			opts.Hyper = px
		}
	}
	if *f.alertmanager != "" {
		am, err := provider.NewAlertmanager(*f.alertmanager)
		if err != nil {
			return opts, fmt.Errorf("alertmanager: %w", err)
		}
		opts.Extra = append(opts.Extra, am)
	}
	if opts.Kube == nil && opts.Hyper == nil {
		msg := "nothing to show: no Kubernetes context and no Proxmox endpoint"
		for _, source := range []string{"kubernetes", "proxmox"} {
			if why := opts.Skipped[source]; why != "" {
				msg += "\n  " + source + ": " + why
			}
		}
		return opts, errors.New(msg + "\n\nrun ktrapp config init to set it up, or ktrapp --demo to try it with an in-memory lab")
	}
	return opts, nil
}

// --- ktrapp config ----------------------------------------------------------

func runConfig(args []string, env config.Env) error {
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "init":
		if len(args) > 1 {
			// Most likely a token or a password, so don't echo it.
			return errors.New("config init takes no arguments: it asks for what it needs")
		}
		cfg, err := config.Load()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		con, err := config.Terminal()
		if err != nil {
			return err
		}
		contexts, current := provider.KubeContexts(cfg.File.Kubernetes.Kubeconfig)
		return config.Setup(context.Background(), cfg, con, contexts, current)

	case "view":
		f := newFlags()
		if err := f.parse(args[1:]); err != nil {
			return err
		}
		return viewConfig(os.Stdout, f, env)
	}
	return errors.New("usage: ktrapp config init | view")
}

// viewConfig prints what ktrapp would run with and where each setting comes
// from. The token is shown by its public id only.
func viewConfig(out io.Writer, f *flags, env config.Env) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := f.fill(cfg); err != nil {
		return err
	}
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	row := func(name, value, from string) {
		if value == "" {
			value = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", name, value, from)
	}
	row("SETTING", "VALUE", "FROM")
	inFile := cfg.File.Flags()
	for _, name := range []string{"kubeconfig", "context", "namespace", "alertmanager", "readonly", "protect", "interval", "view", "no-anim"} {
		from := "default"
		if f.given[name] {
			from = "--" + name
		} else if _, ok := inFile[name]; ok {
			from = cfg.Path
		}
		row(name, f.set.Lookup(name).Value.String(), from)
	}

	t, perr := cfg.ResolveProxmox(f.proxmox(), env)
	row("proxmox", t.Endpoint, t.EndpointFrom)
	if t.Endpoint != "" {
		id, _ := provider.TokenID(t.Token)
		if id != "" {
			id += "=<hidden>"
		}
		row("proxmox token", id, t.TokenFrom)
		how := "certificate chain"
		if t.Fingerprint != "" {
			how = "pinned " + t.Fingerprint[:min(17, len(t.Fingerprint))] + "…"
		} else if *f.insecure {
			how, t.TrustFrom = "NOT VERIFIED", "--proxmox-insecure"
		}
		row("proxmox trust", how, t.TrustFrom)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if !cfg.Found {
		fmt.Fprintf(out, "\nThere is no %s yet; ktrapp config init creates it.\n", cfg.Path)
	}
	return perr
}
