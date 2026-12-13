package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCtrlVTogglesPreview(t *testing.T) {
	m := testModel(t, "/r/a.go")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 10})

	if m.paneShown() {
		t.Fatal("preview is on before ctrl+v; it must be off by default")
	}
	key(m, 'v', tea.ModCtrl)
	if !m.paneShown() || m.listWidth() != 60 {
		t.Errorf("after ctrl+v: shown %v, list width %d; want the left half, 60", m.paneShown(), m.listWidth())
	}
	key(m, 'v', tea.ModCtrl)
	if m.paneShown() {
		t.Error("a second ctrl+v did not switch the preview off")
	}
}

func TestPreviewNeedsRoom(t *testing.T) {
	m := testModel(t, "/r/a.go")
	key(m, 'v', tea.ModCtrl)

	for width, shown := range map[int]bool{99: false, 100: true, 101: true} {
		m.Update(tea.WindowSizeMsg{Width: width, Height: 10})
		if m.paneShown() != shown {
			t.Errorf("width %d: pane shown %v, want %v", width, m.paneShown(), shown)
		}
	}
}

func TestPreviewLayout(t *testing.T) {
	m := testModel(t, "/r/a.go", "/r/b.go")
	key(m, 'v', tea.ModCtrl)
	m.Update(tea.WindowSizeMsg{Width: 101, Height: 8})

	if !m.paneShown() {
		t.Fatal("pane not shown at width 101 with preview on")
	}
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	if len(lines) != 8 {
		t.Fatalf("%d lines, want 8", len(lines))
	}
	for i, l := range lines {
		if w := ansi.StringWidth(l); w != 101 {
			t.Errorf("line %d is %d cells wide, want 101: %q", i, w, l)
		}
	}
	lw := m.listWidth()
	if got := []rune(lines[1])[lw]; got != '┬' {
		t.Errorf("hairline has %q at the split, want ┬", got)
	}
	for i := 2; i < len(lines)-1; i++ {
		if got := []rune(lines[i])[lw]; got != '│' {
			t.Errorf("line %d has %q at the split, want │", i, got)
		}
	}
}

func TestPaneLoadsSelection(t *testing.T) {
	m, root := browseModel(t, "")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	m.selectName(t, "src")
	key(m, 'v', tea.ModCtrl) // runs the timer and the build, as the runtime would

	got, ok := m.paneCache[filepath.Join(root, "src")]
	if !ok || got.err != nil || len(got.p.Entries) != 2 {
		t.Errorf("pane for src = %+v (cached %v), want its two files", got, ok)
	}
}

func TestStalePaneTickIsDropped(t *testing.T) {
	m := testModel(t, "/r/a.go", "/r/b.go")
	m.paneWant = "/r/b.go" // the user has moved on from a.go

	if cmd := m.paneTick(paneTickMsg{path: "/r/a.go"}); cmd != nil {
		t.Error("a tick for a row no longer selected still reads the disk")
	}
	if cmd := m.paneTick(paneTickMsg{path: "/r/b.go"}); cmd == nil {
		t.Error("a tick for the selected row reads nothing")
	}
}

func TestHiddenPaneReadsNothing(t *testing.T) {
	m, _ := browseModel(t, "")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	key(m, 'n', tea.ModCtrl)
	key(m, 'n', tea.ModCtrl)

	if m.paneWant != "" || m.paneCache != nil {
		t.Errorf("preview off, yet want %q, cache %v", m.paneWant, m.paneCache)
	}
}

func TestEditorReturnRefreshesSelectedPreview(t *testing.T) {
	m, root := browseModel(t, "")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	m.selectName(t, "README.md")
	path := filepath.Join(root, "README.md")
	write(t, path, "before\n")
	_, start := m.Update(tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl})
	msgs := runCmd(start)
	if len(msgs) != 1 {
		t.Fatalf("preview start produced %d messages, want one timer", len(msgs))
	}
	_, read := m.Update(msgs[0])
	builds := runCmd(read)
	if len(builds) != 1 {
		t.Fatalf("preview timer produced %d messages, want one preview", len(builds))
	}
	old := builds[0]
	send(m, old)
	if got := paneShows(t, m)[0]; got != "before" {
		t.Fatalf("initial preview = %q", got)
	}

	write(t, path, "after\n")
	send(m, openedMsg{name: "README.md"})
	if got := paneShows(t, m)[0]; got != "after" {
		t.Errorf("preview after editor return = %q, want after", got)
	}
	if _, cmd := m.Update(msgs[0]); cmd != nil {
		t.Error("an old timer still scheduled a read after invalidation")
	}
	send(m, old)
	if got := paneShows(t, m)[0]; got != "after" || m.selectedPath() != path {
		t.Errorf("late preview changed the pane to %q, selection %q", got, m.selectedPath())
	}
}

func TestEditorReturnKeepsHiddenPreviewIdle(t *testing.T) {
	m, _ := browseModel(t, "")
	m.selectName(t, "README.md")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	if _, cmd := m.Update(openedMsg{name: "README.md"}); cmd != nil || m.paneWant != "" {
		t.Fatal("editor return scheduled a hidden preview")
	}
}

// paneShows returns the pane's side of the screen, one string per list line.
func paneShows(t *testing.T, m *Model) []string {
	t.Helper()
	lines := strings.Split(ansi.Strip(m.View().Content), "\n")
	lw := m.listWidth()
	body := lines[2 : len(lines)-1]
	out := make([]string, len(body))
	for i, l := range body {
		out[i] = strings.TrimSpace(string([]rune(l)[lw+1:]))
	}
	return out
}

func TestPaneDrawsFolder(t *testing.T) {
	m, _ := browseModel(t, "")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	m.selectName(t, "src")
	key(m, 'v', tea.ModCtrl)

	got := paneShows(t, m)
	if !strings.HasSuffix(got[0], "main.go") || !strings.HasSuffix(got[1], "util.go") {
		t.Errorf("pane = %q, want src's files", got[:3])
	}
}

func TestPaneDrawsText(t *testing.T) {
	m, root := browseModel(t, "")
	write(t, filepath.Join(root, "README.md"), "# fndr\n\tindented\n")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	m.selectName(t, "README.md")
	key(m, 'v', tea.ModCtrl)

	got := paneShows(t, m)
	if got[0] != "# fndr" || got[1] != "indented" {
		t.Errorf("pane = %q, want the file's lines", got[:3])
	}
}

// TestPaneFillsScreenExactly: the layout guarantee holds with the pane on,
// whatever it shows and however narrow the halves get.
func TestPaneFillsScreenExactly(t *testing.T) {
	m, root := browseModel(t, "")
	write(t, filepath.Join(root, "README.md"), "a\tb 日本語 "+strings.Repeat("long ", 80)+"\n")
	key(m, 'v', tea.ModCtrl)
	for _, name := range []string{"src", "README.md", "docs"} {
		for _, size := range [][2]int{{100, 6}, {101, 30}, {240, 50}} {
			m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			m.selectName(t, name)
			send(m, tea.KeyPressMsg{Code: 'x', Mod: tea.ModAlt}) // a no-op key: lets the pane load
			lines := strings.Split(m.View().Content, "\n")
			if len(lines) != size[1] {
				t.Fatalf("%s at %v: %d lines", name, size, len(lines))
			}
			for i, l := range lines {
				if w := ansi.StringWidth(l); w != size[0] {
					t.Errorf("%s at %v: line %d is %d cells: %q", name, size, i, w, ansi.Strip(l))
				}
			}
		}
	}
}

func TestPaneCard(t *testing.T) {
	m, root := browseModel(t, "")
	write(t, filepath.Join(root, "doc.pdf"), "%PDF-1.7\n\x00\x01")
	send(m, m.load(root)())
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	m.selectName(t, "doc.pdf")
	key(m, 'v', tea.ModCtrl)

	got := paneShows(t, m)
	if got[1] != "PDF document" || got[2] != "11 B" {
		t.Errorf("card = %q, want type and size", got[:4])
	}
}

func TestHumanSize(t *testing.T) {
	tests := map[int64]string{
		0:             "0 B",
		999:           "999 B",
		1000:          "1 KB",
		4200:          "4.2 KB",
		1_300_000:     "1.3 MB",
		5_000_000_000: "5 GB",
	}
	for n, want := range tests {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", n, got, want)
		}
	}
}

// TestPaneScrolls: ctrl+j and ctrl+k move the preview by half its height,
// never past either end; a new selection is seen from its top; with the
// pane off they do nothing.
func TestPaneScrolls(t *testing.T) {
	m, root := browseModel(t, "")
	var long strings.Builder
	for i := 1; i <= 100; i++ {
		long.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	write(t, filepath.Join(root, "long.txt"), long.String())
	send(m, m.load(m.cwd)())
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	key(m, 'j', tea.ModCtrl)
	if m.paneScroll != 0 {
		t.Fatalf("pane off: scrolled to %d", m.paneScroll)
	}
	m.selectName(t, "long.txt")
	key(m, 'v', tea.ModCtrl)
	h := m.listHeight()
	if first := paneShows(t, m)[0]; first != "line 1" {
		t.Fatalf("before: first line %q", first)
	}
	key(m, 'j', tea.ModCtrl)
	if first, want := paneShows(t, m)[0], "line "+strconv.Itoa(h/2+1); first != want {
		t.Errorf("ctrl+j: first line %q, want %q", first, want)
	}
	for range 20 {
		key(m, 'j', tea.ModCtrl)
	}
	end := m.paneScroll
	key(m, 'j', tea.ModCtrl)
	if !slices.Contains(paneShows(t, m), "line 100") || m.paneScroll != end {
		t.Errorf("at the end: %q, scroll %d then %d; want line 100 in sight and no further", paneShows(t, m), end, m.paneScroll)
	}
	for range 20 {
		key(m, 'k', tea.ModCtrl)
	}
	if first := paneShows(t, m)[0]; first != "line 1" {
		t.Errorf("back up: first line %q", first)
	}
	key(m, 'j', tea.ModCtrl)
	m.selectName(t, "README.md")
	key(m, 'v', tea.ModCtrl)
	key(m, 'v', tea.ModCtrl) // off and on: runs the selection's preview
	if m.paneScroll != 0 {
		t.Errorf("a new selection starts scrolled to %d", m.paneScroll)
	}
}

// TestPaneScrollsFolder: a folder's contents scroll as text does.
func TestPaneScrollsFolder(t *testing.T) {
	m, root := browseModel(t, "")
	for i := range 50 {
		write(t, filepath.Join(root, "docs", fmt.Sprintf("f%02d.md", i)), "")
	}
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	m.selectName(t, "docs")
	key(m, 'v', tea.ModCtrl)
	key(m, 'j', tea.ModCtrl)
	if first := paneShows(t, m)[0]; strings.Contains(first, "f00.md") || !strings.Contains(first, ".md") {
		t.Errorf("after ctrl+j the folder starts at %q", first)
	}
}
