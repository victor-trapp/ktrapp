package provider

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// The demo's stand-ins for what ssh opens on a VM: a pretend shell, journal
// and top, made from the fixture's own numbers so they agree with the rest of
// the demo. Nothing typed into them runs. Every name and number is passed as
// an argument and never put into the script text.

// demoShell answers a few commands with made-up output, like a login over ssh.
// Arguments: host, user, address, last login, uptime, load, free -h.
const demoShell = `host=$1 user=$2 addr=$3 last=$4 up=$5 load=$6 mem=$7
trap '' INT
printf 'Welcome to Ubuntu 24.04.1 LTS (GNU/Linux 6.8.0-49-generic x86_64)\n\n'
printf 'Last login: %s from 10.0.0.5\n' "$last"
printf '\033[2mktrapp demo: a pretend shell, nothing you type runs. Try uptime, free -h or exit.\033[m\n'
while :; do
	printf '%s@%s:~$ ' "$user" "$host"
	read -r line || { echo; break; }
	case $line in
	'') ;;
	exit | 'exit '* | logout) break ;;
	uptime*) printf ' %s up %s,  1 user,  load average: %s\n' "$(date +%H:%M:%S)" "$up" "$load" ;;
	free*) printf '%s\n' "$mem" ;;
	hostname*) printf '%s\n' "$host" ;;
	whoami*) printf '%s\n' "$user" ;;
	*) printf '%s: not in the demo, try uptime, free -h or exit\n' "${line%% *}" ;;
	esac
done
printf 'logout\nConnection to %s closed.\n' "$addr"
`

// demoJournal prints the journal and waits, like journalctl -f, until ctrl+c.
// Arguments: the lines.
const demoJournal = `trap 'exit 0' INT
printf '%s\n' "$@"
read -r _
`

// demoTop redraws a top screen every 3 seconds until q or ctrl+c. Without a
// terminal it draws once. Arguments: the rest of the first line, then frames.
const demoTop = `head=$1
shift
frame() {
	printf '\033[H\033[2J'
	printf 'top - %s %s\n%s' "$(date +%H:%M:%S)" "$head" "$1"
}
old=$(stty -g 2>/dev/null) || old=
if [ -z "$old" ]; then
	frame "$1"
	exit 0
fi
quit() {
	stty "$old"
	printf '\033[?25h\033[?1049l'
	exit 0
}
trap quit INT TERM
stty -icanon -echo min 0 time 30
printf '\033[?1049h\033[?25l'
while :; do
	for f in "$@"; do
		frame "$f"
		case $(dd bs=1 count=1 2>/dev/null) in q | Q) quit ;; esac
	done
done
`

// Command runs a harmless local stand-in for the shell, journal or top that
// ssh would open on the VM.
func (h *FixtureHypervisor) Command(ctx context.Context, vm VM, what GuestCommand, addr string) (*exec.Cmd, error) {
	login := Login{Addr: addr, User: "demo"}
	if vm.Type == "lxc" {
		login.User = "root"
	}
	if login.Addr == "" {
		login.Addr = vm.Name
	}
	procs, events := h.f.onGuest(vm)
	load := float64(vm.MaxCPU) * vm.CPU
	loads := fmt.Sprintf("%.2f, %.2f, %.2f", load, load*0.9, load*0.8)
	up := uptimeText(vm.Uptime)

	var script string
	var args []string
	switch what {
	case GuestJournal:
		script, args = demoJournal, journalLines(vm, login.User, events)
	case GuestTop:
		script = demoTop
		args = append([]string{fmt.Sprintf("up %s,  1 user,  load average: %s", up, loads)}, topFrames(vm, procs)...)
	default:
		last := time.Now().Add(-37 * time.Minute).Format("Mon Jan _2 15:04:05 2006")
		script, args = demoShell, []string{vm.Name, login.User, login.Addr, last, up, loads, freeText(vm)}
	}
	return exec.Command("sh", append([]string{"-c", script, "ktrapp-demo"}, args...)...), nil
}

// guestProc is a line in the pretend top.
type guestProc struct {
	pid     int
	user    string
	cpu     float64 // % of one core
	res     int64   // bytes
	cpuTime time.Duration
	command string
}

// onGuest is what runs on a VM and what was logged about it. A VM that is a
// Kubernetes node runs k3s and the containers of the pods on it.
func (f *Fixture) onGuest(vm VM) ([]guestProc, []Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	up := vm.Uptime
	cpuTime := func(cpu float64) time.Duration { return time.Duration(cpu / 100 * float64(up)) }
	procs := []guestProc{
		{1, "root", 0.1, 13 * mib, cpuTime(0.1), "systemd"},
		{412, "root", 0.0, 22 * mib, cpuTime(0.02), "systemd-journal"},
		{788, "root", 0.0, 9 * mib, cpuTime(0.01), "sshd"},
	}
	if vm.KubeNode == "" {
		return append(procs, guestProc{903, "root", 0.0, 3 * mib, cpuTime(0.01), "cron"}), nil
	}
	k3s := "k3s-agent"
	if strings.Contains(strings.Join(vm.Tags, " "), "control-plane") {
		k3s = "k3s-server"
	}
	procs = append(procs,
		guestProc{1182, "root", 6.3, 312 * mib, cpuTime(6.3), k3s},
		guestProc{1206, "root", 1.7, 71 * mib, cpuTime(1.7), "containerd"})
	pid := 2140
	for _, p := range f.pods {
		if p.Node != vm.KubeNode || p.Phase != "Running" || p.Mem == 0 {
			continue
		}
		pid += 97
		cpu := float64(p.CPU) / 10
		age := min(time.Since(p.Created), up)
		procs = append(procs, guestProc{pid, "65532", cpu, p.Mem,
			time.Duration(cpu / 100 * float64(age)), p.DefaultContainer})
	}
	var events []Event
	for _, e := range f.events {
		if (e.Kind == "Node" && e.Name == vm.KubeNode) || (e.Kind == "Pod" && f.podOn(e.Namespace, e.Name, vm.KubeNode)) {
			events = append(events, e)
		}
	}
	return procs, events
}

func (f *Fixture) podOn(ns, name, node string) bool {
	for _, p := range f.pods {
		if p.Namespace == ns && p.Name == name {
			return p.Node == node
		}
	}
	return false
}

// uptimeText is how uptime and top say how long a machine has been up.
func uptimeText(d time.Duration) string {
	days, h, m := int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60
	clock := fmt.Sprintf("%2d:%02d", h, m)
	if days == 0 && h == 0 {
		clock = fmt.Sprintf("%d min", m)
	}
	switch {
	case days == 1:
		return "1 day, " + clock
	case days > 1:
		return fmt.Sprintf("%d days, %s", days, clock)
	}
	return clock
}

// guestSize is a size the way free -h writes it.
func guestSize(n int64) string {
	for _, u := range []struct {
		suffix string
		size   int64
	}{{"Gi", gib}, {"Mi", mib}, {"Ki", 1 << 10}} {
		if n >= u.size {
			v := float64(n) / float64(u.size)
			if v < 10 {
				return fmt.Sprintf("%.1f%s", v, u.suffix)
			}
			return fmt.Sprintf("%.0f%s", v, u.suffix)
		}
	}
	return fmt.Sprintf("%dB", n)
}

func freeText(vm VM) string {
	rest := vm.MaxMem - vm.Mem
	cache := rest * 6 / 10
	row := "%-5s%15s%12s%12s%12s%12s%12s\n"
	return fmt.Sprintf(row, "", "total", "used", "free", "shared", "buff/cache", "available") +
		fmt.Sprintf(row, "Mem:", guestSize(vm.MaxMem), guestSize(vm.Mem), guestSize(rest-cache),
			guestSize(4300*1024), guestSize(cache), guestSize(rest*9/10)) +
		fmt.Sprintf(strings.TrimSuffix(row, "%12s%12s%12s\n"), "Swap:", "0B", "0B", "0B")
}

// topFrames are three screens of top, the busiest first, with the CPU moving a
// little between them.
func topFrames(vm VM, procs []guestProc) []string {
	mb := func(n int64) float64 { return float64(n) / float64(mib) }
	rest := vm.MaxMem - vm.Mem
	cols := "%7s %-9s %2s %3s %7s %6s %6s %s %5s %5s %9s %s"
	var frames []string
	for k, wobble := range []float64{1, 1.2, 0.85} {
		var b strings.Builder
		cpu := vm.CPU * 100 * wobble
		fmt.Fprintf(&b, "Tasks: %3d total,   1 running, %3d sleeping,   0 stopped,   0 zombie\n", 118+len(procs), 117+len(procs))
		fmt.Fprintf(&b, "%%Cpu(s): %4.1f us, %4.1f sy,  0.0 ni, %4.1f id,  0.3 wa,  0.0 hi,  0.2 si,  0.0 st\n",
			cpu*0.7, cpu*0.3, 100-cpu-0.5)
		fmt.Fprintf(&b, "MiB Mem : %8.1f total, %8.1f free, %8.1f used, %8.1f buff/cache\n",
			mb(vm.MaxMem), mb(rest*4/10), mb(vm.Mem), mb(rest*6/10))
		fmt.Fprintf(&b, "MiB Swap: %8.1f total, %8.1f free, %8.1f used. %8.1f avail Mem\n\n", 0.0, 0.0, 0.0, mb(rest*9/10))
		fmt.Fprintf(&b, "\033[7m"+cols+"\033[m\n", "PID", "USER", "PR", "NI", "VIRT", "RES", "SHR", "S", "%CPU", "%MEM", "TIME+", "COMMAND")
		shown := make([]guestProc, len(procs))
		for i, p := range procs {
			p.cpu *= 0.75 + 0.5*float64((i*7+k*3)%5)/4
			shown[i] = p
		}
		sort.SliceStable(shown, func(i, j int) bool { return shown[i].cpu > shown[j].cpu })
		for i, p := range shown {
			state := "S"
			if i == 0 && k != 2 {
				state = "R"
			}
			secs := p.cpuTime.Seconds()
			fmt.Fprintf(&b, cols+"\n", fmt.Sprint(p.pid), p.user, "20", "0",
				fmt.Sprint(p.res/1024*3), fmt.Sprint(p.res/1024), fmt.Sprint(p.res/1024/5), state,
				fmt.Sprintf("%.1f", p.cpu), fmt.Sprintf("%.1f", float64(p.res)/float64(vm.MaxMem)*100),
				fmt.Sprintf("%d:%05.2f", int(secs)/60, secs-float64(int(secs)/60*60)), p.command)
		}
		frames = append(frames, b.String())
	}
	return frames
}

// journalLines is the end of the VM's journal: boot, what Kubernetes said
// about the node and its pods, and the login that opened it.
func journalLines(vm VM, user string, events []Event) []string {
	type entry struct {
		at  time.Time
		msg string
	}
	now, boot := time.Now(), time.Now().Add(-vm.Uptime)
	entries := []entry{
		{boot, "systemd[1]: Started ssh.service - OpenBSD Secure Shell server."},
		{boot.Add(2 * time.Second), "systemd[1]: Reached target multi-user.target - Multi-User System."},
		{now.Add(-37 * time.Minute), "CRON[3121]: (root) CMD (command -v debian-sa1 > /dev/null && debian-sa1 1 1)"},
		{now, "sshd[4242]: Accepted publickey for " + user + " from 10.0.0.5 port 52114 ssh2: ED25519 SHA256:dEm0kTrApPkEy"},
	}
	if vm.KubeNode != "" {
		entries = append(entries, entry{boot.Add(3 * time.Second), "systemd[1]: Started k3s.service - Lightweight Kubernetes."})
	}
	for _, e := range events {
		unit := "k3s[1182]: "
		if e.Reason == "OOMKilling" {
			unit = "kernel: "
		}
		entries = append(entries, entry{e.Last, unit + e.Message})
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	lines := make([]string, len(entries))
	for i, e := range entries {
		lines[i] = e.at.Format("Jan _2 15:04:05") + " " + vm.Name + " " + e.msg
	}
	return lines
}
