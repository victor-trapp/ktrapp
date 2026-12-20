package provider

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// GuestCommand is what Hypervisor.Command runs on a VM over ssh.
type GuestCommand int

const (
	GuestShell   GuestCommand = iota // the login shell
	GuestJournal                     // journalctl, following
	GuestTop                         // htop, or top when there is no htop
)

// remoteCommand is what ssh runs for each kind, none for a shell. They are
// fixed strings, nothing from Proxmox or the guest goes into them.
//
// The journal follows, so there's no pager: less quits on F once journalctl
// has written its lines and gone. ctrl+c is how you leave it, and journalctl
// dies of the signal, which ssh would report as a failure with 255. The trap
// makes it a clean exit.
var remoteCommand = map[GuestCommand]string{
	GuestJournal: `sh -c 'trap "exit 0" INT; journalctl -n 200 -f'`,
	GuestTop:     "sh -c 'command -v htop >/dev/null 2>&1 && exec htop || exec top'",
}

func (c GuestCommand) String() string {
	switch c {
	case GuestJournal:
		return "journal"
	case GuestTop:
		return "top"
	}
	return "shell"
}

// Program is what has to be installed on the guest, "" for a shell.
func (c GuestCommand) Program() string {
	switch c {
	case GuestJournal:
		return "journalctl"
	case GuestTop:
		return "top"
	}
	return ""
}

// Login is how Proxmox says a guest can be reached: the static address and the
// user cloud-init gives it. Either may be empty.
type Login struct {
	Addr string
	User string
}

// cloudInitLogin reads a guest's config. A VM's address is in ipconfig0 and
// its user in ciuser. A container's address is in net0, and its user is root,
// the only one a container template has.
func cloudInitLogin(guestType string, cfg map[string]any) Login {
	if guestType == "lxc" {
		return Login{Addr: staticIP(str(cfg["net0"])), User: "root"}
	}
	return Login{Addr: staticIP(str(cfg["ipconfig0"])), User: str(cfg["ciuser"])}
}

// staticIP finds ip=10.0.0.5/24 in a Proxmox network setting. ip=dhcp and
// anything else that isn't an address give "".
func staticIP(setting string) string {
	for _, kv := range strings.Split(setting, ",") {
		v, ok := strings.CutPrefix(strings.TrimSpace(kv), "ip=")
		if !ok {
			continue
		}
		if p, err := netip.ParsePrefix(v); err == nil {
			return p.Addr().String()
		}
		if a, err := netip.ParseAddr(v); err == nil {
			return a.String()
		}
	}
	return ""
}

// loginName is what a Linux user name may look like. Anything else isn't
// passed to ssh.
var loginName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,31}$`)

// sshProbeHost is a name no ssh config has a Host entry for. What ssh would do
// for it is what it does for a host it knows nothing about.
const sshProbeHost = "ktrapp-probe.invalid"

// sshCommand builds the ssh command for a guest, without a shell.
//
// Your ssh config wins. The address from login is only passed when the config
// has no HostName for this name, and the user only when it has no User for it.
// ssh -G says what ssh would use, and the user is compared with what it would
// use for a host it has never heard of, so a User under Host * doesn't count.
func sshCommand(ctx context.Context, name string, login Login, what GuestCommand) (*exec.Cmd, error) {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return nil, errors.New("ssh is not on PATH; it is needed for a shell, journal or top on a VM")
	}
	// The name starts with a letter or digit, so it can't be read as a flag,
	// and -- makes sure of it.
	if !safeSegment.MatchString(name) {
		return nil, fmt.Errorf("refusing to ssh to %q", name)
	}

	mine, err := sshConfig(ctx, bin, name)
	if err != nil {
		return nil, err
	}
	var args []string
	if a, err := netip.ParseAddr(login.Addr); err == nil && strings.EqualFold(mine["hostname"], name) {
		args = append(args, "-o", "HostName="+a.String())
	}
	if loginName.MatchString(login.User) {
		if base, err := sshConfig(ctx, bin, sshProbeHost); err == nil && mine["user"] == base["user"] {
			args = append(args, "-l", login.User)
		}
	}
	remote, ok := remoteCommand[what]
	if ok {
		args = append(args, "-t")
	}
	args = append(args, "--", name)
	if ok {
		args = append(args, remote)
	}
	return exec.Command(bin, args...), nil
}

// sshConfig is what ssh -G prints for a host: the settings it would use, one
// "key value" per line.
func sshConfig(ctx context.Context, bin, host string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var stderr LastLine
	cmd := exec.CommandContext(ctx, bin, "-G", "--", host)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if s := stderr.String(); s != "" {
			return nil, fmt.Errorf("ssh config: %s", s)
		}
		return nil, fmt.Errorf("ssh -G: %w", err)
	}
	conf := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), " "); ok {
			if _, seen := conf[k]; !seen {
				conf[k] = v
			}
		}
	}
	return conf, nil
}
