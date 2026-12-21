<div align="center">

# ktrapp

Your Proxmox and Kubernetes lab in one terminal screen, drawn as a solar system.

![Go](https://img.shields.io/badge/Go-1.26-00ADD8?style=flat-square&logo=go&logoColor=white)
![Kubernetes](https://img.shields.io/badge/Kubernetes-326CE5?style=flat-square&logo=kubernetes&logoColor=white)
![Proxmox VE](https://img.shields.io/badge/Proxmox_VE-E57000?style=flat-square&logo=proxmox&logoColor=white)
![Linux and macOS](https://img.shields.io/badge/Linux_%7C_macOS-444444?style=flat-square)

[Install](#install) · [Set it up](#set-it-up) · [How to use it](#how-to-use-it) · [Keys](#keys) · [Safety](#safety) · [Settings](#settings) · [Problems](#if-something-isnt-working)

<img src="docs/demo.gif" alt="ktrapp --demo: the solar system view, then every view in turn: hosts, VMs with a shell and top over ssh, nodes, pods with the logs of a crashlooping one, alerts, events, and a deployment restart" width="900">

</div>

I wanted my VMs, nodes, pods and alerts in one place, so I made this. You can check
what's broken, read logs, get a shell in a pod or a VM, restart or scale things and
reboot a VM without leaving the terminal.

You don't need both Proxmox and Kubernetes. If you only have one, it shows that one.

Each planet is a view:

| Planet | View | What's in it |
|---|---|---|
| ☼ Sun | system | the whole lab |
| ♆ Neptune | hosts | Proxmox hosts |
| ♃ Jupiter | vms | VMs and LXC containers |
| ♄ Saturn | nodes | Kubernetes nodes |
| ⊕ Earth | pods | pods |
| ♂ Mars | alerts | what needs fixing |
| ☿ Mercury | events | Kubernetes events |
| ♅ Uranus | `:anything` | any other resource, CRDs too |

Moons are problems. Amber needs a look and red is failing. If a planet has no moons,
everything on it is fine. The overview shows up to five moons per planet,
with critical alerts first. The small portraits in the header show just the planet.

After a few refreshes the CPU and memory bars next to the planets turn into small graphs
covering up to half an hour, newest on the right. Each series keeps up to 361
readings, so faster refreshes cover less time. At 32,768 series, new ones wait
until older ones expire.
The pods panel says whether a failing pod is still restarting, and describing a VM, node
or pod starts with the same history. It's only kept in memory, so it starts again each
time you open ktrapp.

### Live updates and read-only access

For a shared cluster, start with a dedicated read-only account. A RoleBinding
to the [pod reader](docs/pod-reader.yaml) in one namespace grants only
`list` and `watch` on pods. Set the same namespace in the UI.

```sh
: "${READONLY_KUBECONFIG:?Set the path to a read-only kubeconfig}"
: "${NAMESPACE:?Choose a namespace}"
empty=$(mktemp) || exit 1
KTRAPP_CONFIG="$empty" ktrapp --kubeconfig "$READONLY_KUBECONFIG" --no-proxmox \
  --readonly --namespace "$NAMESPACE" --view pods --interval 5s
rm -f "$empty"
```

* With Kubernetes alone, Pods uses a scoped LIST followed by a watch.
  The alert tile covers pods. Open Alerts or System for cluster-wide checks
  within your account’s scope. With Proxmox enabled, node links also need
  the full dashboard feed.
* The full feed watches pods, nodes, events, deployments, stateful sets and
  daemon sets. Grant `list` and `watch` only for the resources you intend
  to monitor. A **STALE** badge means at least one stream is unavailable.
  A disconnected watch backs off and resumes from its last version. If RBAC
  denies watching, use **Ctrl+R** to request a fresh snapshot.
* The interval controls how often the terminal samples the streams.
  Each active feed queries pod metrics at most twice per minute. The full
  feed also queries node metrics at that rate. Cached metrics do not count
  as new history readings.
  The footer shows the last sample time. An absent or forbidden API
  stays off for that feed until refresh or a view or scope change.
  The full feed samples in-cluster Alertmanager at most once a minute.
* A generic table reloads after a change notification. Container details
  refresh when the pod version changes. Describe, Secret tables and tables
  without a usable watch show a snapshot. Press **Ctrl+R** to reload.
  `--interval 0` disables background refresh and Kubernetes watches.
  A manual refresh still makes API calls. Repeated refresh keys while a
  request is running are coalesced.

`--readonly` disables write actions in the UI. Use RBAC to limit what can
be read, including Secrets, logs and `services/proxy`. The pod reader leaves
these out. An operator who can read a Secret can still reveal its values.

### Planet detail

[View the solar system with alert moons and constellations](docs/universe.png)

The planets use solid Unicode blocks and a retro game palette. The overview
places Cassiopeia, Orion, Crux, Lyra and the Big Dipper in Ursa Major in
open areas of the sky. These patterns move to fit your window and disappear
when space is tight. Their positions are decorative.

If your terminal supports Kitty graphics with Unicode placeholders, you can
switch to a 10 × 20 pixel image per cell with `KTRAPP_GRAPHICS=kitty ktrapp --demo`.
Set `KTRAPP_GRAPHICS=auto` to use images in Kitty and blocks elsewhere.

## Install

You'll need:

- Linux or macOS
- [Go](https://go.dev/dl/) 1.21 or newer, it downloads the exact version it needs by itself
- `git` and `make`
- `kubectl`, only for shell and edit
- `ssh`, only for a shell, the journal or top on a VM

```bash
git clone https://github.com/victor-trapp/ktrapp.git
cd ktrapp
make install
```

The first build takes a few minutes. It puts `ktrapp` in `~/.local/bin`, so you don't
need root. If that folder isn't on your `PATH`, it tells you what to add.

Now try the demo:

```bash
ktrapp --demo
```

It's a fake lab with a few things broken on purpose. Every action works and nothing
real is touched, so press whatever you want.

To update, run `git pull && make install`. To remove it, run `make uninstall`, which
keeps your config.

## Set it up

### 1. Kubernetes

Nothing to do here. If `kubectl get pods` works, ktrapp works, because it uses the same
kubeconfig.

### 2. Proxmox token

Skip this if you don't use Proxmox.

ktrapp needs an API token. Don't give it root's, or one that can create and destroy VMs.
Make one just for it, on the Proxmox host:

```bash
pveum role add Ktrapp --privs "VM.Audit VM.PowerMgmt Datastore.Audit Sys.Audit"
pveum user add ktrapp@pve
pveum acl modify / --users ktrapp@pve --roles Ktrapp
pveum user token add ktrapp@pve tui --privsep 0
```

The last command prints a `full-tokenid` and a `value`. Copy the value now, because
Proxmox only shows it once. Put them together with an `=` and that's your token:

```text
ktrapp@pve!tui=<value>
```

This one can read everything and start, shut down or reboot VMs. If you only want to
look, skip the first command and use `PVEAuditor` as the role in the third.

### 3. SSH to the VMs

Skip this if you don't need a shell on them. <kbd>s</kbd>, <kbd>j</kbd> and <kbd>t</kbd> on a
VM use your own `ssh`, so if `ssh <vm-name>` works, they work.

Your `~/.ssh/config` always wins. For a VM it doesn't know, ktrapp fills in:

- the address: the node's IP if the VM is a Kubernetes node, otherwise the static IP from
  cloud-init
- the user: the cloud-init user, or `root` for an LXC container

A VM on DHCP that isn't a node needs an entry in `~/.ssh/config`:

```text
Host my-vm
  HostName 10.0.0.30
  User debian
```

### 4. Run the setup

```bash
ktrapp config init
```

It asks for:

1. The Kubernetes context. Press enter to use whatever kubectl is using.
2. The Proxmox address, for example `10.0.0.10`.
3. If the certificate fingerprint is the right one. Compare it with the one on the host
   before you type `yes`, the command to get it is on the screen.
4. The token. It isn't shown while you paste it.

Then it tests everything, and only saves if it works.

### 5. Open it

```bash
ktrapp
```

> [!TIP]
> Use `ktrapp --readonly` the first time you point it at a real cluster. You can look at
> everything and can't change anything.

## How to use it

Pick a planet with the arrows and press <kbd>enter</kbd>, or go straight to a view with
<kbd>1</kbd> to <kbd>7</kbd>. <kbd>esc</kbd> goes back.

The line at the bottom always shows what you can press. The red keys change things. In
the menu at the top, a number next to a view is how many things in it need a look.

<div align="center">
<img src="docs/pods.png" alt="The pods view, with the failing pods at the top" width="900">
</div>

The broken ones are at the top. Some things you'll probably want to do:

| I want to | Do this |
|---|---|
| see why a pod is failing | <kbd>5</kbd>, select it, then <kbd>l</kbd> for logs or <kbd>d</kbd> to describe it |
| see why it crashed last time | <kbd>p</kbd> on the pod |
| get a shell in a pod | <kbd>s</kbd> on the pod |
| get a shell on a VM | <kbd>3</kbd>, select it, <kbd>s</kbd> |
| follow a VM's journal | <kbd>3</kbd>, select it, <kbd>j</kbd>, and <kbd>ctrl+c</kbd> to come back |
| see what's using a VM's CPU | <kbd>3</kbd>, select it, <kbd>t</kbd> for htop, or top if there's no htop |
| find something in a list | <kbd>/</kbd> and type part of the name |
| see only one namespace | `:ns my-namespace`, and `:ns all` to go back |
| open deployments, services, anything | `:deploy`, `:svc`, or the name of any CRD |
| restart a deployment | `:deploy`, select it, <kbd>r</kbd> |
| scale it | `:deploy`, select it, <kbd>s</kbd> |
| see which pods run on a VM | <kbd>3</kbd>, select it, <kbd>enter</kbd> |
| reboot a VM | <kbd>3</kbd>, select it, <kbd>R</kbd> |
| cordon or uncordon a node | <kbd>4</kbd>, select it, <kbd>c</kbd> |
| switch cluster | `:ctx` |

## Keys

Press <kbd>?</kbd> in the app to see them all.

| Key | What it does |
|---|---|
| <kbd>1</kbd> - <kbd>7</kbd>, <kbd>tab</kbd> | system, hosts, vms, nodes, pods, alerts, events |
| <kbd>enter</kbd> / <kbd>esc</kbd> | open / go back |
| <kbd>:</kbd> | go to any resource, `:svc kube-system` for one namespace |
| <kbd>/</kbd> | filter a list or search a text, `!text` for everything without it |
| <kbd>n</kbd> / <kbd>N</kbd> | next / previous match |
| <kbd>o</kbd> / <kbd>O</kbd> | sort by the next column / reverse |
| <kbd>ctrl+r</kbd> | refresh now |
| <kbd>q</kbd> | back, or quit from the first view |

<details>
<summary><b>Pods and other resources</b></summary>

| Key | What it does |
|---|---|
| <kbd>l</kbd> / <kbd>p</kbd> | logs / logs of the previous run |
| <kbd>d</kbd> / <kbd>y</kbd> / <kbd>e</kbd> | describe / YAML / edit |
| <kbd>s</kbd> | shell in a pod, scale a workload |
| <kbd>r</kbd> | rollout restart |
| <kbd>shift+f</kbd> | port-forward, `:pf` lists the open ones |
| <kbd>ctrl+d</kbd> | delete |
| <kbd>ctrl+k</kbd> | kill a pod without waiting |

</details>

<details>
<summary><b>VMs</b></summary>

| Key | What it does |
|---|---|
| <kbd>s</kbd> | shell, over ssh |
| <kbd>j</kbd> | follow the journal |
| <kbd>↓</kbd> | move down one VM |
| <kbd>t</kbd> | htop, or top |
| <kbd>U</kbd> | start |
| <kbd>D</kbd> | shut down, draining it first if it's a node |
| <kbd>R</kbd> | reboot, draining it first if it's a node |

</details>

<details>
<summary><b>Nodes</b></summary>

| Key | What it does |
|---|---|
| <kbd>c</kbd> | cordon or uncordon |

</details>

<details>
<summary><b>Logs and text</b></summary>

| Key | What it does |
|---|---|
| <kbd>f</kbd> | follow the newest line |
| <kbd>w</kbd> | wrap long lines |
| <kbd>t</kbd> | timestamps |
| <kbd>c</kbd> | next container |
| <kbd>x</kbd> | show or hide secret values |

</details>

## Safety

This can delete workloads and shut down VMs, so deleting, restarting, scaling and starting,
shutting down or rebooting a VM ask you first. <kbd>y</kbd> confirms and <kbd>enter</kbd> doesn't, because that one
is too easy to press by accident. Shell, top and edit open straight away, so be careful with
those.

For the risky ones you have to type the name:

<div align="center">
<img src="docs/confirm.png" alt="Shutting down a VM that is a Kubernetes node asks you to type its name" width="900">
</div>

That's for:

- deleting, restarting or scaling to zero in a context or namespace with `prod` in the name
  (you can change which ones with `protect`)
- shutting down or rebooting a VM that is a Kubernetes node
- deleting something that takes other things with it, like an Argo CD Application or a
  Flux Kustomization

Rebooting or shutting down a VM that's a Kubernetes node drains it first, like
`kubectl drain --ignore-daemonsets --delete-emptydir-data`. It cordons the node, evicts its
pods through the eviction API so PodDisruptionBudgets still hold, and only then asks Proxmox.
A reboot waits for the node to be Ready again and uncordons it. A shut-down node stays
cordoned, so press <kbd>c</kbd> on it once it's back. A pod with no controller stops the drain
before anything is evicted, because nothing would bring it back. If the drain fails or takes
over 5 minutes, the VM isn't touched and the node is uncordoned again. For this your
kubeconfig user needs to list pods in every namespace, patch nodes and create `pods/eviction`.

It won't delete namespaces, CRDs, volumes or nodes at all, and it can't force stop or
destroy a VM. Use kubectl or the Proxmox UI for those.

Your Proxmox token is kept in its own file that only you can read, and it's only sent to
the host you saved it for. Secrets are hidden in YAML until you ask to see them, and
port-forwards only listen on your own machine.

> [!IMPORTANT]
> `--readonly` protects you from mistakes, but it isn't a permission boundary. If you need
> a real one, use RBAC in Kubernetes and the `PVEAuditor` role in Proxmox. The token file
> isn't encrypted either, same as your kubeconfig.

## Alerts

You don't need Prometheus for this. ktrapp looks at the lab itself and tells you about
things like crash loops, images that won't pull, pods stuck for more than 5 minutes, nodes
under pressure, and hosts running out of memory or disk.

A stopped VM is only an alert if it should be a Kubernetes node. It works that out by name,
so give the VM and the node the same one.

If you have Alertmanager in the cluster, its alerts show up here too.

## Settings

`ktrapp config view` shows what's being used and where each setting came from. Flags win
over the config file, and the file wins over environment variables.

<details>
<summary><b>Config file</b></summary>

`config init` writes it for you, but you can edit it. Everything is optional.

```yaml
# ~/.ktrapp/config
kubernetes:
  context: my-cluster           # default: what kubectl is using
  kubeconfig: ~/.kube/config    # default: $KUBECONFIG, then this
  namespace: ""                 # default: all
proxmox:
  endpoint: https://10.0.0.10:8006
  fingerprint: "AB:CD:..."      # or caFile: ~/.ktrapp/pve-root-ca.pem
alertmanager: ""                # default: found in the cluster
readonly: false
protect: (?i)prod               # contexts and namespaces that need the name typed
interval: 5s
view: system
animate: true
```

The token is not in here, it's in `~/.ktrapp/proxmox-token`. Set `KTRAPP_CONFIG` to use a
different config, and the token file is read from the same folder.

If there's a typo in the config or other users can edit it, ktrapp stops and tells you what
to fix.

</details>

<details>
<summary><b>Flags</b></summary>

| Flag | Default | What it does |
|---|---|---|
| `--demo` | off | opens the fake lab |
| `--readonly` | off | turns off everything that changes something |
| `--context` | kubectl's | Kubernetes context |
| `--kubeconfig` | kubectl's | path to the kubeconfig |
| `--namespace` | all | start in one namespace |
| `--protect` | `(?i)prod` | regexp of contexts and namespaces that need the name typed, empty turns it off |
| `--proxmox` | from the config | Proxmox address, https only |
| `--proxmox-fingerprint` | from the config | SHA-256 of the certificate |
| `--proxmox-ca` | | file with the Proxmox CA |
| `--proxmox-insecure` | off | skips the certificate check for this run |
| `--alertmanager` | found in the cluster | URL of one that runs somewhere else |
| `--no-kube`, `--no-proxmox` | off | leaves one side out |
| `--interval` | `5s` | how often to sample live data, minimum `2s`, `0` is only with <kbd>ctrl+r</kbd> |
| `--view` | `system` | first view, can be any resource |
| `--no-anim` | off | planets stay still |

</details>

<details>
<summary><b>Environment variables</b></summary>

If you already have `PROXMOX_VE_ENDPOINT`, `PROXMOX_VE_FINGERPRINT` and
`PROXMOX_VE_API_TOKEN` set for Terraform, ktrapp uses them when there's no Proxmox in the
config.

</details>

## If something isn't working

| What you see | What to do |
|---|---|
| `command not found: ktrapp` | add `export PATH="$HOME/.local/bin:$PATH"` to your shell profile and open a new terminal |
| `no kubernetes context selected` | run `kubectl config use-context <name>`, or pick one in `ktrapp config init` |
| CPU and memory are `n/a` | check metrics-server and read access to metrics.k8s.io, then press **Ctrl+R** |
| Proxmox connects but the lists are empty | the token has no permissions, check the `pveum acl` command above |
| the fingerprint doesn't match the pinned one | if you renewed the certificate, run `ktrapp config init` again. If you didn't, find out what's answering on that address first |
| the colours look wrong over SSH | try `COLORTERM=truecolor ktrapp` |
| `ktrapp needs at least 72x16` | make the terminal bigger |
| `Could not resolve hostname` on a VM | it isn't a node and has no static IP in cloud-init. Add it to `~/.ssh/config`, see [SSH to the VMs](#3-ssh-to-the-vms) |
| `Connection refused` on a VM | sshd isn't running there. Talos has no SSH at all |

## Code

```text
main.go              flags and the config command
internal/config/     the config file and config init
internal/provider/   Kubernetes, Proxmox, Alertmanager and the demo lab
internal/alert/      alert rules
internal/ui/         the screens, made with Bubble Tea
```

`make test` runs the tests. You don't need a cluster for them.

The recording at the top and the confirm screenshot come from `docs/demo.tape`. After
changing the UI, run `vhs docs/demo.tape` to make them again.
