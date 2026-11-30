package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Drawing the screen. View only reads the model; every cell is laid out
// here or in row.go and pane.go.

// View renders the whole screen: exactly height lines of exactly width cells.
func (m *Model) View() tea.View {
	view := m.view()
	if m.tutor != nil && m.tutor.footerHeight > 0 {
		view.SetContent(view.Content + "\n" + m.tutor.footer(m.width))
	}
	return view
}

func (m *Model) view() tea.View {
	if m.width <= 0 || m.height <= 0 {
		return tea.NewView("") // before the first WindowSizeMsg
	}
	if m.oil != nil {
		return m.viewOil()
	}
	if m.help != nil {
		return m.viewHelp()
	}

	var prompt string
	var cursorX int
	cursorColor := colWarn
	if m.rename != nil {
		prompt, cursorX = m.renamePrompt()
	} else {
		prompt = m.viewPrompt()
		cursorColor = m.accent().prompt.GetForeground()
		cursorX = promptWidth + ansi.StringWidth(m.viewChips()) + ansi.StringWidth(safeText(m.query[:m.qpos]))
	}
	var b strings.Builder
	b.WriteString(finish(prompt, m.width))
	b.WriteByte('\n')
	b.WriteString(m.viewHairline())
	b.WriteByte('\n')
	m.viewList(&b)
	b.WriteString(m.viewStatus())

	v := tea.NewView(b.String())
	v.ReportFocus = true // back in fndr: catch up with the disk (catchup.go)
	v.AltScreen = true
	v.WindowTitle = "fndr"
	if frame := m.inline.Load(); frame != nil {
		v.WindowTitle = frame.title
	}
	v.Cursor = tea.NewCursor(min(cursorX, m.width-1), 0)
	v.Cursor.Shape = tea.CursorBar
	v.Cursor.Color = cursorColor
	return v
}

// viewPrompt renders the query line.
func (m *Model) viewPrompt() string {
	return " " + m.accent().prompt.Render("❯") + " " + m.viewChips() + stQuery.Render(m.query)
}

func (m *Model) renamePrompt() (prompt string, cursorX int) {
	line := m.rename.line
	room := max(m.width-promptWidth, 0)
	left := ""
	before, after := safeText(line.text[:line.pos]), safeText(line.text[line.pos:])
	reserve := max(1, min(3, ansi.StringWidth(after)))
	if room > reserve {
		left = shortenLeft(before, room-reserve)
	}
	x := ansi.StringWidth(left)
	right := ansi.Truncate(after, room-x, "…")
	return " " + stPromptRename.Render("❯") + " " + stQuery.Render(left+right), promptWidth + x
}

// viewList writes listHeight lines: the visible results, or an empty state
// that says what fndr is doing, so the screen is never silently blank.
func (m *Model) viewList(b *strings.Builder) {
	h, w := m.listHeight(), m.listWidth()
	pane := m.paneLines(h) // nil without the pane

	var hint string
	switch {
	case m.browsing() && m.globalOn:
		if m.homeHabits != nil && len(m.homeHabits) == 0 {
			hint = "type to search the whole home"
		}
	case m.browsing() && m.listErr != nil:
		hint = "cannot read this folder: " + safeText(m.listErr.Error())
	case m.browsing() && m.listing != nil && len(m.listing) == 0:
		hint = "empty folder"
	case !m.browsing() && len(m.results) == 0 && !m.searching:
		hint = "no matches"
	}
	if hint != "" {
		for i := range h {
			line := ""
			if i == h/3 {
				line = stEmptyState.Render(centered(hint, w))
			}
			b.WriteString(finish(line, w))
			writePaneLine(b, pane, i)
			b.WriteByte('\n')
		}
		return
	}

	root, scope, browsing := m.under(), m.accent(), m.browsing()
	for i := range h {
		if r := m.offset + i; r < len(m.results) {
			habit := browsing && (m.globalOn || r < m.habits) // GLOBAL's empty query is all habits
			look := rowLook{selected: r == m.cursor, habit: habit, icons: m.icons, aside: m.ghostAside(m.results[r].Entry.Path)}
			b.WriteString(renderRow(&m.results[r], root, w, look, scope))
		} else {
			b.WriteString(strings.Repeat(" ", w))
		}
		writePaneLine(b, pane, i)
		b.WriteByte('\n')
	}
}

// viewStatus renders the status bar: scope and directory on the left, honest
// counts and problems on the right.
//
// When space runs out things give way in a fixed order. The scope block
// always stays. The notice (what just happened) is cut rather than dropped,
// and the counts make room for it. The directory, which is also visible in
// every result row, shrinks from the left: "…/fndr/cmd".
func (m *Model) viewStatus() string {
	a := m.accent()
	mode := a.mode.Render(" " + a.name + " ")
	if m.icons {
		mode += a.barClose
	}
	if m.wide != nil {
		mode += stBarWarn.Render(" +ignored")
	}
	if m.rename != nil {
		mode = stModeInsert.Render(" RENAME ") // keys are text now, as in OIL's INSERT
		if m.icons {
			mode += editModeCap
		}
	}
	sep := stBar.Render("  ")
	// Cells left once the scope block, one cell of gap and one of right
	// padding are placed.
	avail := m.width - ansi.StringWidth(mode) - 2

	var right []string
	task := m.taskStatus()
	if task != "" {
		right = append(right, stBarText.Render(task))
	}
	s := m.current()
	if s.err != nil {
		right = append(right, stBarErr.Render(safeText(s.err.Error())))
	}
	if s.skipped > 0 {
		right = append(right, stBarWarn.Render(fmt.Sprintf("%d unreadable", s.skipped)))
	}
	count := humanCount(s.ix.Len())
	if !m.browsing() {
		count = humanCount(m.total) + "/" + count
	}
	if s.crawling && !s.ix.Refreshing() { // a refresh is quiet: what is searched is whole
		count = "indexing " + count
	} else if m.browsing() && m.cursor < len(m.results) {
		count = fmt.Sprintf("%d/%d", m.cursor+1, len(m.results))
	}
	if m.rename != nil {
		count = "enter rename · esc cancel" // what counts now is how to finish
	}
	right = append(right, stBar.Render(count))
	rest := strings.Join(right, sep)
	if m.notice == "" && task == "" && m.rename == nil && s.err == nil && m.cursor < len(m.results) {
		e := m.results[m.cursor].Entry
		if e.ModTime != 0 {
			details := time.Unix(0, e.ModTime).Format("2 Jan 2006")
			if !e.IsDir {
				details = humanSize(e.Size) + " · " + details
			}
			if ansi.StringWidth(details)+ansi.StringWidth(rest)+20 <= avail {
				rest = stBarText.Render(details) + sep + rest
			}
		}
	}

	if m.notice != "" {
		room := avail - ansi.StringWidth(rest) - ansi.StringWidth(sep)
		if room < 16 {
			rest, room = "", avail
		}
		if room > 0 {
			n := pick(m.noticeErr, &stBarErr, &stBarText).Render(ansi.Truncate(m.notice, room, "…"))
			if rest != "" {
				n += sep
			}
			rest = n + rest
		}
	}

	left := mode
	dir := safeText(m.tildify(m.under()))                      // where search runs: "~" in GLOBAL
	if room := avail - ansi.StringWidth(rest) - 2; room >= 4 { // 2: spaces around dir
		left += stBarText.Render(" " + shortenLeft(dir, room) + " ")
	}

	gap := m.width - ansi.StringWidth(left) - ansi.StringWidth(rest) - 1
	if gap < 1 {
		return finish(left, m.width) // too narrow even for the counts
	}
	return left + stBar.Render(strings.Repeat(" ", gap)) + rest + stBar.Render(" ")
}

// shortenLeft cuts a path to room cells from the left, keeping the end,
// which says the most: "…/fndr/cmd".
func shortenLeft(path string, room int) string {
	if w := ansi.StringWidth(path); w > room {
		return "…" + ansi.TruncateLeft(path, w-room+1, "")
	}
	return path
}

// tildify shortens paths under $HOME to "~/...".
func (m *Model) tildify(p string) string { return tildePath(m.home, p) }

// tildePath is p with home written as "~".
func tildePath(home, p string) string {
	if home != "" && (p == home || strings.HasPrefix(p, home+string(filepath.Separator))) {
		return "~" + p[len(home):]
	}
	return p
}

// humanCount formats counts the way they are read at a glance: 999, 12.4k,
// 1.2M.
func humanCount(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprint(n)
	case n < 1_000_000:
		return trimZero(fmt.Sprintf("%.1f", float64(n)/1e3)) + "k"
	default:
		return trimZero(fmt.Sprintf("%.1f", float64(n)/1e6)) + "M"
	}
}

func trimZero(s string) string { return strings.TrimSuffix(s, ".0") }

func centered(s string, width int) string {
	pad := max((width-ansi.StringWidth(s))/2, 0)
	return strings.Repeat(" ", pad) + s
}
