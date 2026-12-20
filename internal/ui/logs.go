package ui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/victor-trapp/ktrapp/internal/provider"
)

const (
	// logBuffer is how many lines are kept. Older ones are dropped.
	logBuffer = 5000
	// logLineMax cuts very long lines, like minified JSON or a base64 dump.
	logLineMax = 4096
	logTail    = 500
)

type logView struct {
	id         int
	ref        provider.Ref
	container  string
	containers []string
	previous   bool
	timestamps bool
	follow     bool // keep the view pinned to the newest line
	wrapOn     bool

	lines   []string
	dropped int
	err     error
	done    bool
	gen     int
	cancel  context.CancelFunc
	ch      chan logChunk

	offset  int // the line at the top, when not following
	width   int
	height  int
	search  string
	matches []int
	current int
}

type logChunk struct {
	gen   int
	lines []string
	err   error
	eof   bool
}

func newLogs(ref provider.Ref, container string, containers []string, previous bool) *logView {
	return &logView{ref: ref, container: container, containers: containers, previous: previous, follow: true}
}

func (v *logView) setID(id int) { v.id = id }
func (v *logView) viewID() int  { return v.id }
func (v *logView) Heading(a *App) heading {
	h := heading{title: v.ref.Name, subject: "logs"}
	if v.previous {
		h.subject = "logs of the previous run"
	}
	state := sOK.Render(glyphOK + " live")
	switch {
	case v.err != nil:
		state = sDown.Render(glyphDown + " stopped")
	case v.done:
		state = sMuted.Render(glyphUnknown + " ended")
	case !v.follow:
		state = sWarn.Render(glyphWarn + " paused, f follows")
	}
	c := "the default container"
	if v.container != "" {
		c = "container " + v.container
	}
	h.summary = []string{state, sMuted.Render(c + " in " + v.ref.Namespace)}
	return h
}

func (v *logView) Position(a *App) string {
	if len(v.lines) == 0 {
		return ""
	}
	s := fmt.Sprintf("line %d of %d", min(v.offset, len(v.lines)-1)+1, len(v.lines))
	if v.follow {
		s = plural(len(v.lines), "line", "lines")
	}
	if v.dropped > 0 {
		s += fmt.Sprintf(" · %d older ones let go", v.dropped)
	}
	if v.search != "" {
		s += " · " + matchCount(v.search, v.current, len(v.matches))
	}
	return s
}

func (v *logView) Init(a *App) tea.Cmd { return v.start(a) }

func (v *logView) start(a *App) tea.Cmd {
	v.stop()
	v.gen++
	v.lines, v.dropped, v.err, v.done = nil, 0, nil, false
	v.offset = 0
	if a.kube == nil {
		v.err = errors.New("kubernetes is not configured")
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	v.cancel = cancel
	v.ch = make(chan logChunk, 64)

	opts := provider.LogOptions{
		Container: v.container, Follow: !v.previous, Previous: v.previous,
		Timestamps: v.timestamps, TailLines: logTail,
	}
	go streamLogs(ctx, a.kube, v.ref, opts, v.gen, v.ch)
	return v.wait()
}

// streamLogs reads the stream on its own goroutine and sends lines to the UI in
// batches, so a burst of output is one repaint.
func streamLogs(ctx context.Context, kube provider.Cluster, ref provider.Ref, opts provider.LogOptions, gen int, ch chan<- logChunk) {
	defer close(ch) // has to be last, others wait on it
	defer func() {
		if r := recover(); r != nil {
			sendChunk(ctx, ch, logChunk{gen: gen, err: fmt.Errorf("log stream crashed: %v", r), eof: true})
		}
	}()

	rc, err := kube.Logs(ctx, ref, opts)
	if err != nil {
		sendChunk(ctx, ch, logChunk{gen: gen, err: err, eof: true})
		return
	}
	defer rc.Close()

	lines := make(chan string, 256)
	readErr := make(chan error, 1)
	go func() {
		readErr <- readLines(ctx, rc, lines)
		close(lines)
	}()

	tick := time.NewTicker(80 * time.Millisecond)
	defer tick.Stop()
	var batch []string
	flush := func() bool {
		if len(batch) == 0 {
			return true
		}
		ok := sendChunk(ctx, ch, logChunk{gen: gen, lines: batch})
		batch = nil
		return ok
	}
	for {
		select {
		case <-ctx.Done():
			return
		case l, ok := <-lines:
			if !ok {
				flush()
				err := <-readErr
				if errors.Is(err, context.Canceled) {
					return
				}
				sendChunk(ctx, ch, logChunk{gen: gen, err: err, eof: true})
				return
			}
			batch = append(batch, l)
			if len(batch) >= 500 && !flush() {
				return
			}
		case <-tick.C:
			if !flush() {
				return
			}
		}
	}
}

func sendChunk(ctx context.Context, ch chan<- logChunk, c logChunk) bool {
	select {
	case ch <- c:
		return true
	case <-ctx.Done():
		return false
	}
}

// readLines splits a stream into sanitised, length-capped lines without
// ever holding more than one oversized line in memory.
func readLines(ctx context.Context, r io.Reader, out chan<- string) error {
	send := func(l string) error {
		select {
		case out <- l:
			return nil
		case <-ctx.Done(): // nobody is reading any more
			return ctx.Err()
		}
	}
	br := bufio.NewReaderSize(r, 64*1024)
	var cur []byte
	truncated := false
	for {
		chunk, isPrefix, err := br.ReadLine()
		if len(chunk) > 0 && !truncated {
			room := logLineMax - len(cur)
			if len(chunk) > room {
				chunk, truncated = chunk[:max(0, room)], true
			}
			cur = append(cur, chunk...)
		}
		if err != nil {
			if len(cur) > 0 {
				if err := send(finishLine(cur, truncated)); err != nil {
					return err
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if !isPrefix {
			if err := send(finishLine(cur, truncated)); err != nil {
				return err
			}
			cur, truncated = cur[:0], false
		}
	}
}

func finishLine(b []byte, truncated bool) string {
	s := provider.Clean(string(b))
	if truncated {
		s += " …[truncated]"
	}
	return s
}

func (v *logView) wait() tea.Cmd {
	ch, id := v.ch, v.id
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		c, ok := <-ch
		if !ok {
			return nil
		}
		return viewMsg{id: id, msg: c}
	}
}

func (v *logView) stop() {
	if v.cancel != nil {
		v.cancel()
		v.cancel = nil
	}
	v.ch = nil
}

func (v *logView) Close() { v.stop() }

func (v *logView) SetFilter(s string) {
	v.search = s
	v.findMatches()
	v.current = max(0, len(v.matches)-1) // the newest
	v.showMatch()
}

// showMatch scrolls the current match to the middle of the screen.
func (v *logView) showMatch() {
	if len(v.matches) == 0 {
		return
	}
	v.current = min(v.current, len(v.matches)-1)
	v.follow = false
	v.offset = v.above(v.matches[v.current]+1, v.height/2+1)
}

// above is the first line to show so that at least n rows come before line
// `end`, or line 0.
func (v *logView) above(end, n int) int {
	for rows := 0; end > 0 && rows < n; {
		end--
		rows += len(v.cut(v.lines[end]))
	}
	return end
}

// cut splits a line into the rows it takes on screen.
func (v *logView) cut(l string) []string {
	if v.wrapOn && lipgloss.Width(l) > v.width-2 {
		return hardWrap(l, v.width-2)
	}
	return []string{l}
}

func (v *logView) Filter() string { return v.search }

func (v *logView) findMatches() {
	v.matches = v.matches[:0]
	if v.search == "" {
		return
	}
	q := strings.ToLower(v.search)
	for i, l := range v.lines {
		if strings.Contains(strings.ToLower(l), q) {
			v.matches = append(v.matches, i)
		}
	}
}

func (v *logView) Update(a *App, msg tea.Msg) (bool, tea.Cmd) {
	switch msg := msg.(type) {
	case logChunk:
		if msg.gen != v.gen {
			return true, nil
		}
		if len(msg.lines) > 0 {
			v.lines = append(v.lines, msg.lines...)
			if over := len(v.lines) - logBuffer; over > 0 {
				v.lines = append([]string(nil), v.lines[over:]...)
				v.dropped += over
				v.offset = max(0, v.offset-over)
			}
			if v.search != "" {
				v.findMatches()
			}
		}
		if msg.eof {
			v.done = true
			if msg.err != nil {
				v.err = msg.err
			}
			return true, nil
		}
		return true, v.wait()

	case tea.KeyMsg:
		page := max(1, v.height-1)
		switch msg.String() {
		case "down", "j":
			v.scroll(1)
		case "up", "k":
			v.scroll(-1)
		case "pgdown", "ctrl+f":
			v.scroll(page)
		case "pgup", "ctrl+b":
			v.scroll(-page)
		case "ctrl+d":
			v.scroll(page / 2)
		case "ctrl+u":
			v.scroll(-page / 2)
		case "g", "home":
			v.follow, v.offset = false, 0
		case "G", "end":
			v.follow = true
		case "f":
			v.follow = !v.follow
		case "w":
			v.wrapOn = !v.wrapOn
		case "t":
			v.timestamps = !v.timestamps
			return true, v.start(a)
		case "p":
			v.previous = !v.previous
			return true, v.start(a)
		case "c":
			if len(v.containers) < 2 {
				return true, a.flashInfo("there is no other container to switch to")
			}
			for i, c := range v.containers {
				if c == v.container {
					v.container = v.containers[(i+1)%len(v.containers)]
					break
				}
			}
			return true, tea.Batch(v.start(a), a.flashInfo("container "+v.container))
		case "n":
			if n := len(v.matches); n > 0 {
				v.current = (v.current + 1) % n
				v.showMatch()
			}
		case "N":
			if n := len(v.matches); n > 0 {
				v.current = (v.current - 1 + n) % n
				v.showMatch()
			}
		case "s":
			return true, a.shell(v.ref, v.container)
		default:
			return false, nil
		}
		return true, nil
	}
	return false, nil
}

func (v *logView) scroll(n int) {
	bottom := v.above(len(v.lines), v.height)
	if v.follow {
		v.offset = bottom
	}
	v.offset = max(0, min(v.offset+n, bottom))
	v.follow = n > 0 && v.offset == bottom
}

func (v *logView) Render(a *App, width, height int) string {
	v.width, v.height = width, height
	if len(v.lines) == 0 {
		switch {
		case v.err != nil:
			return "\n" + sDown.Render("  "+glyphDown+" "+truncate(v.err.Error(), width-4))
		case v.done:
			return "\n" + sMuted.Render("  ∘ no log lines")
		default:
			return "\n" + sMuted.Render("  "+spinner(a.frame)+" waiting for log lines…")
		}
	}

	end := ""
	if v.err != nil && v.done {
		end = sDown.Render(" " + glyphDown + " " + truncate("stream ended: "+v.err.Error(), width-3))
		height--
	}

	bottom := v.above(len(v.lines), height)
	if v.follow || v.offset > bottom {
		v.offset = bottom
	}
	q := strings.ToLower(v.search)
	var out []string
	for i := v.offset; i < len(v.lines) && (v.follow || len(out) < height); i++ {
		mark := " "
		if q != "" && strings.Contains(strings.ToLower(v.lines[i]), q) {
			mark = sWarn.Render("▍")
		}
		for _, p := range v.cut(v.lines[i]) {
			out = append(out, truncate(mark+logStyle(p), width))
		}
	}
	// When following, keep the end of a long line.
	if over := len(out) - height; over > 0 {
		if v.follow {
			out = out[over:]
		} else {
			out = out[:height]
		}
	}
	if end != "" {
		out = append(out, end)
	}
	return strings.Join(out, "\n")
}

// logStyle colours the level words. The line is already sanitised here.
func logStyle(l string) string {
	low := strings.ToLower(l)
	switch {
	case strings.Contains(low, "panic") || strings.Contains(low, "fatal") ||
		strings.Contains(low, `"level":"error"`) || strings.Contains(low, "[error]") || strings.Contains(low, " error "):
		return sDown.Render(l)
	case strings.Contains(low, `"level":"warn`) || strings.Contains(low, "[warn]") || strings.Contains(low, " warn "):
		return sWarn.Render(l)
	case strings.Contains(low, `"level":"debug"`) || strings.Contains(low, "[debug]"):
		return sMuted.Render(l)
	}
	return sText.Render(l)
}

func (v *logView) Hints(a *App) []hint {
	h := []hint{{key: "esc", label: "back"}, {key: "f", label: "follow"}, {key: "w", label: "wrap"}}
	if v.search != "" {
		h = append(h, hint{key: "n N", label: "next, previous match"})
	}
	if len(v.containers) > 1 {
		h = append(h, hint{key: "c", label: "container"})
	}
	h = append(h, hint{key: "p", label: "previous run"}, hint{key: "t", label: "timestamps"})
	if !a.opt.ReadOnly {
		h = append(h, hint{key: "s", label: "shell", danger: true})
	}
	return h
}
