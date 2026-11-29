package holdings

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	runewidth "github.com/mattn/go-runewidth"
	"github.com/tranvictor/jarvis/ui"
	"golang.org/x/term"
)

// liveScreen paints a portfolio frame. On a terminal that can move the
// cursor it takes the alternate screen and rewrites a line by jumping to
// that row. A pipe or a dumb terminal prints the whole frame.
type liveScreen struct {
	out    io.Writer
	cursor bool
	alt    bool
	// rows and cols override the terminal size. Tests set both.
	rows, cols int
	prev       []string
	exitFrame  string
	// scroll is how many asset lines are hidden above the window.
	// maxScroll is the furthest that window can move.
	scroll, maxScroll int
}

func newLiveScreen(out io.Writer) *liveScreen {
	return &liveScreen{out: out, cursor: cursorMotionOK()}
}

func cursorMotionOK() bool {
	if !term.IsTerminal(int(os.Stdout.Fd())) {
		return false
	}
	name := strings.TrimSpace(os.Getenv("TERM"))
	return name != "" && name != "dumb"
}

// readWatchKeys puts stdin in raw mode and reports each byte. The restore
// func puts the terminal back. A non-terminal stdin is left alone.
func readWatchKeys() (restore func(), keys <-chan byte) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return nil, nil
	}
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, nil
	}
	ch := make(chan byte, 16)
	go func() {
		buf := make([]byte, 16)
		for {
			n, err := os.Stdin.Read(buf)
			for i := 0; i < n; i++ {
				ch <- buf[i]
			}
			if err != nil {
				close(ch)
				return
			}
		}
	}()
	return func() { _ = term.Restore(fd, state) }, ch
}

func (s *liveScreen) measure() (rows, cols int) {
	if s.rows > 0 && s.cols > 0 {
		return s.rows, s.cols
	}
	w, h, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || w < 2 || h < 1 {
		return 0, 0
	}
	return h, w
}

func (s *liveScreen) enter() {
	if !s.cursor || s.alt {
		return
	}
	fmt.Fprint(s.out, "\033[?1049h\033[H\033[2J\033[?25l")
	s.alt = true
}

func (s *liveScreen) leave() {
	if !s.alt {
		return
	}
	last := s.exitFrame
	fmt.Fprint(s.out, "\033[?25h\033[?1049l")
	s.alt = false
	if last == "" {
		return
	}
	if !strings.HasSuffix(last, "\n") {
		last += "\n"
	}
	fmt.Fprint(s.out, last)
}

func (s *liveScreen) paint(frame string) {
	lines := frameLines(frame)
	rows, cols := s.measure()
	if !s.cursor || rows < 1 || cols < 2 {
		var b bytes.Buffer
		for _, ln := range lines {
			b.WriteString(ln)
			b.WriteByte('\n')
		}
		_, _ = s.out.Write(b.Bytes())
		s.prev = nil
		return
	}
	if s.alt {
		s.exitFrame = frame
	}
	vis := s.window(lines, cols, rows)
	var b bytes.Buffer
	n := len(vis)
	if n > rows {
		n = rows
	}
	for i := 0; i < n; i++ {
		if i < len(s.prev) && s.prev[i] == vis[i] {
			continue
		}
		fmt.Fprintf(&b, "\033[%d;1H%s\033[K", i+1, vis[i])
	}
	clearTo := len(s.prev)
	if clearTo > rows {
		clearTo = rows
	}
	for i := n; i < clearTo; i++ {
		fmt.Fprintf(&b, "\033[%d;1H\033[K", i+1)
	}
	_, _ = s.out.Write(b.Bytes())
	s.prev = append([]string(nil), vis[:n]...)
}

func frameLines(frame string) []string {
	frame = strings.TrimRight(frame, "\n")
	if frame == "" {
		return nil
	}
	return strings.Split(frame, "\n")
}

// window fits the frame onto the screen. Each line stays one column
// short of the width, so the terminal never wraps it and a following
// cursor move cannot skip a row. A frame taller than the screen keeps
// the header and the status line, and shows a window of the asset rows.
// scroll chooses the first asset line in that window.
func (s *liveScreen) window(lines []string, cols, rows int) []string {
	max := cols - 1
	if max < 1 {
		max = 1
	}
	head, assets, foot := splitAssetFrame(lines)
	h := wrapLines(head, max)
	a := wrapLines(assets, max)
	f := wrapLines(foot, max)
	vis, scroll, maxScroll := fitScroll(h, a, f, s.scroll, rows, max)
	s.scroll = scroll
	s.maxScroll = maxScroll
	return vis
}

// nudge moves the asset window by delta lines. It does nothing at the
// top, at the bottom, and when every asset row already fits.
func (s *liveScreen) nudge(delta int) bool {
	if delta == 0 || s.maxScroll <= 0 {
		return false
	}
	next := s.scroll + delta
	if next < 0 {
		next = 0
	}
	if next > s.maxScroll {
		next = s.maxScroll
	}
	if next == s.scroll {
		return false
	}
	s.scroll = next
	return true
}

// applyKey handles watch-mode keys. j and J move down one asset line,
// k and K move up one. Ctrl-C quits.
func (s *liveScreen) applyKey(b byte) (moved, quit bool) {
	switch b {
	case 'j', 'J':
		return s.nudge(1), false
	case 'k', 'K':
		return s.nudge(-1), false
	case 3:
		return false, true
	default:
		return false, false
	}
}

// splitAssetFrame divides a frame into the fixed header, the asset rows,
// and the fixed footer. The footer ends with the status line. A table
// keeps its column header with the header and its bottom border with the
// footer. A frame with no table treats the first line as the header and
// the last line as the status.
func splitAssetFrame(lines []string) (header, assets, footer []string) {
	if len(lines) == 0 {
		return nil, nil, nil
	}
	top := -1
	for i, ln := range lines {
		if strings.HasPrefix(ansi.Strip(ln), "┌") {
			top = i
			break
		}
	}
	if top < 0 {
		if len(lines) == 1 {
			return lines, nil, nil
		}
		return lines[:1], lines[1 : len(lines)-1], lines[len(lines)-1:]
	}
	rule := -1
	bottom := -1
	for i := top + 1; i < len(lines); i++ {
		plain := ansi.Strip(lines[i])
		if strings.HasPrefix(plain, "└") {
			bottom = i
			break
		}
		if rule < 0 && strings.HasPrefix(plain, "├") {
			rule = i
		}
	}
	if bottom < 0 {
		if len(lines) == 1 {
			return lines, nil, nil
		}
		return lines[:1], lines[1 : len(lines)-1], lines[len(lines)-1:]
	}
	if rule < 0 || rule >= bottom {
		return lines[:top+1], lines[top+1 : bottom], lines[bottom:]
	}
	return lines[:rule+1], lines[rule+1 : bottom], lines[bottom:]
}

func wrapLines(lines []string, max int) []string {
	var out []string
	for _, ln := range lines {
		out = append(out, wrapCols(ln, max)...)
	}
	return out
}

// fitScroll keeps the header and the footer on screen and windows the
// asset lines. A book that fits is returned whole, with no scroll range.
func fitScroll(header, assets, footer []string, scroll, rows, maxWidth int) (vis []string, used, maxScroll int) {
	if rows < 1 || len(header)+len(assets)+len(footer) <= rows {
		return joinParts(header, assets, footer), 0, 0
	}
	if rows == 1 {
		first := header
		if len(first) == 0 {
			first = assets
		}
		if len(first) == 0 {
			first = footer
		}
		if len(first) == 0 {
			return nil, 0, 0
		}
		return []string{truncateCols(first[0], maxWidth)}, 0, 0
	}
	budget := rows - len(header) - len(footer)
	if budget < 1 {
		var status []string
		if len(footer) > 0 {
			status = []string{truncateCols(footer[len(footer)-1], maxWidth)}
		}
		room := rows - len(status)
		head := header
		if room < len(head) {
			if room < 0 {
				room = 0
			}
			head = head[:room]
		}
		return joinParts(head, nil, status), 0, 0
	}
	maxScroll = len(assets) - budget
	if scroll < 0 {
		scroll = 0
	}
	if scroll > maxScroll {
		scroll = maxScroll
	}
	return joinParts(header, assets[scroll:scroll+budget], footer), scroll, maxScroll
}

func joinParts(header, assets, footer []string) []string {
	vis := make([]string, 0, len(header)+len(assets)+len(footer))
	vis = append(vis, header...)
	vis = append(vis, assets...)
	vis = append(vis, footer...)
	return vis
}

func wrapCols(s string, max int) []string {
	if max < 1 || visibleCols(s) <= max {
		return []string{s}
	}
	var lines []string
	var b strings.Builder
	width := 0
	open := ""
	flush := func() {
		if open != "" {
			b.WriteString("\033[0m")
		}
		lines = append(lines, b.String())
		b.Reset()
		width = 0
		if open != "" {
			b.WriteString(open)
		}
	}
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			seq, next := readCSI(s, i)
			if next == i {
				i++
				continue
			}
			b.WriteString(seq)
			if strings.HasSuffix(seq, "m") {
				if seq == "\033[0m" || seq == "\033[m" {
					open = ""
				} else {
					open = seq
				}
			}
			i = next
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		rw := runewidth.RuneWidth(r)
		if rw < 0 {
			rw = 0
		}
		if rw > max {
			if width > 0 {
				flush()
			}
			b.WriteRune(r)
			flush()
			i += size
			continue
		}
		if width+rw > max && width > 0 {
			flush()
		}
		b.WriteRune(r)
		width += rw
		i += size
	}
	if b.Len() > 0 || len(lines) == 0 {
		lines = append(lines, b.String())
	}
	return lines
}

func truncateCols(s string, max int) string {
	parts := wrapCols(s, max)
	if len(parts) == 0 {
		return ""
	}
	return parts[0]
}

func visibleCols(s string) int {
	return ui.VisibleWidth(s)
}

func readCSI(s string, i int) (seq string, next int) {
	if i >= len(s) || s[i] != 0x1b {
		return "", i
	}
	if i+1 < len(s) && s[i+1] == '[' {
		j := i + 2
		for j < len(s) {
			c := s[j]
			j++
			if c >= 0x40 && c <= 0x7e {
				return s[i:j], j
			}
		}
		return s[i:], len(s)
	}
	if i+1 < len(s) {
		return s[i : i+2], i + 2
	}
	return s[i:], len(s)
}
