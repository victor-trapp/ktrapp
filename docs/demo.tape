# The recording at the top of the README, and the confirm screenshot further
# down. Regenerate both from the repo root with:
#
#   vhs docs/demo.tape
#
# It runs ktrapp --demo, so it needs no cluster and shows nothing real.

Output docs/demo.gif

Require go

Set Shell "bash"
Set FontSize 15
Set Width 1350
Set Height 828
Set Padding 12
Set Framerate 25
Set TypingSpeed 60ms
Set WaitTimeout 5m
Set Theme { "name": "Tokyo Night Moon", "background": "#1b1d2b", "foreground": "#c8d3f5", "selection": "#2d3f76", "cursor": "#c8d3f5", "black": "#1b1d2b", "red": "#ff757f", "green": "#c3e88d", "yellow": "#ffc777", "blue": "#82aaff", "magenta": "#c099ff", "cyan": "#86e1fc", "white": "#828bb8", "brightBlack": "#444a73", "brightRed": "#ff757f", "brightGreen": "#c3e88d", "brightYellow": "#ffc777", "brightBlue": "#82aaff", "brightMagenta": "#c099ff", "brightCyan": "#86e1fc", "brightWhite": "#c8d3f5" }

Hide
Type "d=$(mktemp -d) && go build -o $d/ktrapp . && PATH=$d:$PATH && clear"
Enter
Wait
Show

Type "ktrapp --demo"
Sleep 500ms
Enter
Sleep 3s

# walk out from the Sun past every planet to Neptune, then open the hosts
Right@700ms 6
Sleep 1s
Enter
Sleep 2.5s

# a VM that is a node: a shell and top over ssh, the pods on it, then shutting
# it down asks for its name
Type "3"
Sleep 1.5s
Type "/k8s-worker"
Sleep 300ms
Enter
Sleep 800ms
Type "s"
Sleep 1.5s
Type "uptime"
Enter
Sleep 1.2s
Type "free -h"
Enter
Sleep 2s
Type "exit"
Enter
Sleep 1s
Type "t"
Sleep 4s
Type "q"
Sleep 1s
Enter
Sleep 2.5s
Escape
Sleep 800ms
Type "D"
Sleep 500ms
Type "k8s-wo"
Sleep 1s
Screenshot docs/confirm.png
Sleep 1.5s
Escape
Sleep 500ms
Escape
Sleep 500ms

# the nodes, with the VM each one runs on
Type "4"
Sleep 2s

# pods, broken ones on top, then the logs of the crashlooping one
Type "5"
Sleep 1.5s
Down
Sleep 800ms
Type "l"
Sleep 3s
Escape
Sleep 500ms

# alerts and events
Type "6"
Sleep 2.5s
Type "7"
Sleep 2.5s

# any other resource: restart a deployment in a protected namespace
Type ":deploy"
Sleep 300ms
Enter
Sleep 2s
Type "/web"
Sleep 300ms
Enter
Sleep 800ms
Type "r"
Sleep 1.5s
Type "web"
Sleep 500ms
Enter
Sleep 4.5s
Ctrl+R
Sleep 2.5s
Escape
Sleep 500ms

# back to the system view
Type "1"
Sleep 3s
