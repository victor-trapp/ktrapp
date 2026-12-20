package config

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

// Console is the terminal Setup talks to.
type Console struct {
	in     *bufio.Reader
	out    io.Writer
	secret func() (string, error) // reads a line without echoing it
}

// Terminal is the real terminal. Piped input is refused, because a token that
// was piped in has usually been in the shell history or process list.
func Terminal() (*Console, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return nil, errors.New("config init asks questions, so it needs a terminal")
	}
	return &Console{in: bufio.NewReader(os.Stdin), out: os.Stdout, secret: func() (string, error) { return readSecret(fd) }}, nil
}

// readSecret reads without echo and turns echo back on if it is interrupted,
// otherwise ctrl+c would leave the shell without it.
func readSecret(fd int) (string, error) {
	old, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	sig, done := make(chan os.Signal, 1), make(chan struct{})
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer func() { signal.Stop(sig); close(done) }()
	go func() {
		select {
		case <-sig:
			_ = term.Restore(fd, old)
			fmt.Fprintln(os.Stderr, "\nnothing was saved")
			os.Exit(130)
		case <-done:
		}
	}()
	b, err := term.ReadPassword(fd)
	return strings.TrimSpace(string(b)), err
}

func (c *Console) say(format string, args ...any) { fmt.Fprintf(c.out, format+"\n", args...) }

// ask returns the answer, or def when it is empty.
func (c *Console) ask(question, def string) (string, error) {
	if def != "" {
		question += " [" + def + "]"
	}
	fmt.Fprint(c.out, question+": ")
	line, err := c.in.ReadString('\n')
	if err != nil {
		return "", errors.New("no answer; nothing was saved")
	}
	if line = strings.TrimSpace(line); line == "" {
		return def, nil
	}
	return line, nil
}

// Setup asks for the settings, tests them and then saves. If anything fails,
// the existing files are not touched.
func Setup(ctx context.Context, c *Config, con *Console, contexts []string, current string) error {
	con.say("This sets up %s.", c.Path)
	if c.Found {
		con.say("Settings already there are kept unless you change them; comments are not.")
	}
	con.say("")

	if err := setupKube(c, con, contexts, current); err != nil {
		return err
	}
	con.say("")
	token, err := setupProxmox(ctx, c, con)
	if err != nil {
		return err
	}

	if err := c.Save(token); err != nil {
		return err
	}
	con.say("\nSaved %s", c.Path)
	if token != "" {
		con.say("Saved %s (only you can read it)", c.TokenPath())
	}
	con.say("Run ktrapp to start, or ktrapp config view to see what it will use.")
	return nil
}

func setupKube(c *Config, con *Console, contexts []string, current string) error {
	if len(contexts) == 0 {
		con.say("No kubeconfig contexts found, so Kubernetes is left as it is.")
		return nil
	}
	const follow = "current"
	con.say("Kubernetes contexts: %s", strings.Join(contexts, ", "))
	con.say("%q follows kubectl's current-context, which is %s now.", follow, current)
	def := c.File.Kubernetes.Context
	if def == "" {
		def = follow
	}
	for {
		name, err := con.ask("Context", def)
		switch {
		case err != nil:
			return err
		case name == follow:
			c.File.Kubernetes.Context = ""
			return nil
		case slices.Contains(contexts, name):
			c.File.Kubernetes.Context = name
			return nil
		}
		con.say("There is no context called %q.", provider.Clean(name))
	}
}

// setupProxmox returns the token to store, or "" to leave the stored one be.
func setupProxmox(ctx context.Context, c *Config, con *Console) (string, error) {
	px := &c.File.Proxmox
	old := *px

	var endpoint string
	for {
		answer, err := con.ask("Proxmox address, e.g. 10.0.0.10 (enter to skip)", old.Endpoint)
		if err != nil {
			return "", err
		}
		if answer == "" {
			return "", nil
		}
		if !strings.Contains(answer, "://") {
			answer = "https://" + answer
			if !strings.Contains(strings.TrimPrefix(answer, "https://"), ":") {
				answer += ":8006"
			}
		}
		if endpoint, err = provider.Endpoint(answer); err == nil {
			break
		}
		con.say("%v", err)
	}
	if endpoint != old.Endpoint {
		*px = Proxmox{Endpoint: endpoint} // the old pin and CA were for another host
	}

	opts, err := trust(ctx, c, con, endpoint)
	if err != nil {
		return "", err
	}

	// Offer to keep a stored token only if it is for this same host.
	stored := ""
	if endpoint == old.Endpoint {
		if t, err := c.ResolveProxmox(ProxmoxFlags{}, Env{}); err == nil {
			stored = t.Token
		}
	}
	question := "API token, user@realm!id=secret (not shown as you type)"
	if stored != "" {
		id, _ := provider.TokenID(stored)
		question = "API token (enter to keep " + id + ")"
	}
	con.say("\nGive ktrapp a token of its own rather than root's; the README has the commands.")
	var token string
	for {
		fmt.Fprint(con.out, question+": ")
		token, err = con.secret()
		con.say("")
		if err != nil {
			return "", errors.New("no token; nothing was saved")
		}
		if token == "" && stored != "" {
			break
		}
		if _, err := provider.TokenID(token); err == nil {
			break
		}
		con.say("%s Nothing was sent.", tokenProblem(token))
	}

	use := token
	if use == "" {
		use = stored
	}
	client, err := provider.NewProxmox(endpoint, use, opts)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	privs, err := client.Privileges(ctx)
	if err != nil {
		return "", fmt.Errorf("proxmox did not accept it, so nothing was saved: %w", err)
	}
	con.say("%s", describePrivileges(privs))
	return token, nil
}

var secretOnly = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)

// tokenProblem says what is wrong with a rejected token without printing it.
// Proxmox shows the ID and the secret on separate lines, so pasting only one of
// them is the usual mistake.
func tokenProblem(token string) string {
	_, idOnly := provider.TokenID(token + "=x")
	switch {
	case token == "":
		return "Nothing was entered."
	case secretOnly.MatchString(token):
		return "That is only the secret. Put the full-tokenid and = in front of it, like ktrapp@pve!tui=<secret>."
	case idOnly == nil:
		return "That is only the token's ID. Add = and the secret after it, like ktrapp@pve!tui=<secret>."
	}
	return "That is not a Proxmox API token. It looks like ktrapp@pve!tui=<secret>, with no spaces."
}

// trust decides which certificate to accept for endpoint. It runs before the
// token is asked for.
func trust(ctx context.Context, c *Config, con *Console, endpoint string) (provider.TLSOptions, error) {
	px := &c.File.Proxmox
	if px.CAFile != "" {
		ca, err := read(px.CAFile, settings)
		return provider.TLSOptions{CA: ca}, err
	}

	got, trusted, err := provider.PeerCertificate(ctx, endpoint)
	if err != nil {
		return provider.TLSOptions{}, fmt.Errorf("cannot reach %s, so nothing was saved: %w", endpoint, err)
	}
	if same(got, px.Fingerprint) {
		con.say("The certificate is still the one you pinned.")
		return provider.TLSOptions{Fingerprint: px.Fingerprint}, nil
	}
	if trusted {
		con.say("This machine already trusts its certificate, so there is nothing to pin.")
		px.Fingerprint = ""
		return provider.TLSOptions{}, nil
	}

	if px.Fingerprint != "" {
		con.say("\nWARNING: this is NOT the certificate you pinned before. Either it was renewed,\n" +
			"or something else is answering at that address.")
	}
	con.say("\n%s presents a certificate with this SHA-256 fingerprint:\n\n  %s\n", endpoint, got)
	con.say("Anyone on the network could be answering, so compare it with the host itself: its")
	con.say("System > Certificates page (pveproxy-ssl.pem if it is listed, else pve-ssl.pem), or there")
	con.say("  openssl x509 -noout -fingerprint -sha256 -in /etc/pve/local/pve-ssl.pem\n")
	answer, err := con.ask("Type yes if they match, or paste the host's fingerprint", "")
	if err != nil {
		return provider.TLSOptions{}, err
	}
	if answer != "yes" && !same(got, answer) {
		return provider.TLSOptions{}, errors.New("the certificate was not confirmed, so nothing was sent or saved")
	}
	px.Fingerprint = got
	return provider.TLSOptions{Fingerprint: got}, nil
}

// same compares two fingerprints in any format, including openssl's "sha256
// Fingerprint=" prefix.
func same(a, b string) bool {
	if _, after, ok := strings.Cut(b, "="); ok {
		b = after
	}
	x, err1 := provider.NormalizeFingerprint(a)
	y, err2 := provider.NormalizeFingerprint(b)
	return err1 == nil && err2 == nil && x == y
}

// describePrivileges warns when the token can do more than ktrapp needs. It is
// only a warning, the token still works.
func describePrivileges(privs []string) string {
	if len(privs) == 0 {
		return "It works, but it cannot see anything yet. A token with privilege separation needs\n" +
			"permissions of its own: give it the PVEAuditor role on / in Proxmox."
	}
	power := false
	var extra []string
	for _, p := range privs {
		switch {
		case p == "VM.PowerMgmt":
			power = true
		case !strings.HasSuffix(p, ".Audit"):
			extra = append(extra, p)
		}
	}
	msg := "It works. It can read the lab"
	if power {
		msg += " and start, shut down and reboot VMs"
	}
	msg += "."
	if len(extra) > 0 {
		shown := strings.Join(extra[:min(4, len(extra))], ", ")
		if n := len(extra) - 4; n > 0 {
			shown += fmt.Sprintf(" and %d more", n)
		}
		msg += "\nIt can also do things ktrapp never does (" + shown + ").\n" +
			"A token with only PVEAuditor would do less damage if it ever leaked."
	}
	return msg
}
