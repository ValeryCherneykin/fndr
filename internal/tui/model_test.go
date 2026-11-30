package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/ValeryCherneykin/fndr/internal/indexer"
)

// testModel returns a model over a fixed index, sized like a small terminal.
// No crawl runs: tests control exactly what is indexed.
func testModel(t testing.TB, paths ...string) *Model {
	t.Helper()
	var ix indexer.Index
	es := make([]indexer.Entry, len(paths))
	for i, p := range paths {
		es[i] = indexer.NewEntry(p, 0, 0, strings.HasSuffix(p, "/dir"))
	}
	ix.Add(es)

	m := newModel("/r", "", &ix)
	t.Cleanup(m.stop)
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 10})
	return m
}

// send delivers msg and then runs the resulting commands to completion,
// feeding their messages back, the way the Bubble Tea runtime would. It
// returns true if one of them asked to quit.
func send(m *Model, msg tea.Msg) (quit bool) {
	queue := []tea.Msg{msg}
	for len(queue) > 0 {
		msg, queue = queue[0], queue[1:]
		_, cmd := m.Update(msg)
		for _, out := range runCmd(cmd) {
			if _, ok := out.(tea.QuitMsg); ok {
				quit = true
				continue
			}
			queue = append(queue, out)
		}
	}
	return quit
}

// runCmd runs cmd and returns its messages, a batch's of every command in
// it, at any depth, as the runtime does: a batch inside a batch (a
// catch-up's, returned with a search) is opened too, not handed to Update
// as a message it would drop.
func runCmd(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch out := cmd().(type) {
	case nil:
		return nil
	case tea.BatchMsg:
		var msgs []tea.Msg
		for _, inner := range out {
			msgs = append(msgs, runCmd(inner)...)
		}
		return msgs
	default:
		return []tea.Msg{out}
	}
}

func flatten(cmd tea.Cmd) []tea.Cmd {
	if cmd == nil {
		return nil
	}
	return []tea.Cmd{cmd}
}

func typeText(m *Model, s string) {
	for _, r := range s {
		send(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func key(m *Model, code rune, mod tea.KeyMod) bool {
	return send(m, tea.KeyPressMsg{Code: code, Mod: mod})
}

func (m *Model) resultPaths() []string {
	ps := make([]string, len(m.results))
	for i := range m.results {
		ps[i] = m.results[i].Entry.Path
	}
	return ps
}

func TestTypingSearches(t *testing.T) {
	m := testModel(t, "/r/main/p.go", "/r/p/main.go", "/r/docs/readme.md")
	typeText(m, "main")

	if m.query != "main" {
		t.Fatalf("query = %q, want main", m.query)
	}
	if got := m.resultPaths(); len(got) != 2 || got[0] != "/r/p/main.go" {
		t.Errorf("results = %q, want /r/p/main.go first and readme excluded", got)
	}
	if m.total != 2 {
		t.Errorf("total = %d, want 2", m.total)
	}
}

func TestTrailingSlashFindsFolders(t *testing.T) {
	m := testModel(t, "/r/internal/dir", "/r/internal/model.go", "/r/internal.md")
	typeText(m, "internal/")
	if got := m.resultPaths(); len(got) != 1 || got[0] != "/r/internal/dir" {
		t.Errorf("results = %q, want only the folder", got)
	}
}

func TestSelectionMovesAndClamps(t *testing.T) {
	m := testModel(t, "/r/a1.go", "/r/a2.go", "/r/a3.go")
	typeText(m, "a")

	key(m, tea.KeyDown, 0)
	key(m, tea.KeyDown, 0)
	key(m, tea.KeyDown, 0) // past the end
	if m.cursor != 2 {
		t.Errorf("cursor = %d after moving past the end, want 2", m.cursor)
	}
	key(m, tea.KeyUp, 0)
	if m.cursor != 1 {
		t.Errorf("cursor = %d after up, want 1", m.cursor)
	}
	key(m, 'p', tea.ModCtrl)
	if m.cursor != 0 {
		t.Errorf("cursor = %d after ctrl+p, want 0", m.cursor)
	}
	key(m, 'n', tea.ModCtrl)
	if m.cursor != 1 {
		t.Errorf("cursor = %d after ctrl+n, want 1", m.cursor)
	}

	typeText(m, "1") // a new query starts at the top again
	if m.cursor != 0 {
		t.Errorf("cursor = %d after typing, want 0", m.cursor)
	}
}

// TestRefreshKeepsPickedRow: while the crawl runs, the same query is
// searched again and better matches push rows down. A row the user picked
// stays selected; untouched, the selection stays on the best match.
func TestRefreshKeepsPickedRow(t *testing.T) {
	m := testModel(t, "/r/a/notes.md", "/r/b/notes-old.md")
	typeText(m, "notes")
	best := m.selectedPath()
	m.local.ix.Add([]indexer.Entry{indexer.NewEntry("/r/notes", 0, 0, false)})
	send(m, m.search()()) // what the crawl's next batch does
	if got := m.selectedPath(); got == best {
		t.Errorf("untouched selection stayed on %s; want the new best match", got)
	}

	key(m, tea.KeyDown, 0)
	picked := m.selectedPath()
	m.local.ix.Add([]indexer.Entry{indexer.NewEntry("/r/c/notes", 0, 0, false)})
	send(m, m.search()())
	if got := m.selectedPath(); got != picked {
		t.Errorf("selection slid from %s to %s under the user", picked, got)
	}
}

func TestScrollKeepsSelectionVisible(t *testing.T) {
	paths := make([]string, 0, 30)
	for i := range 30 {
		paths = append(paths, "/r/f"+string(rune('a'+i%26))+".go")
	}
	m := testModel(t, paths...)
	typeText(m, "f")

	for range 20 {
		key(m, tea.KeyDown, 0)
	}
	if h := m.listHeight(); m.cursor < m.offset || m.cursor >= m.offset+h {
		t.Errorf("cursor %d outside viewport [%d, %d)", m.cursor, m.offset, m.offset+h)
	}
}

func TestEscStepsBack(t *testing.T) {
	m := testModel(t, "/r/main.go")
	typeText(m, "ma")

	if quit := key(m, tea.KeyEscape, 0); quit || m.query != "" {
		t.Fatalf("first esc: quit=%v query=%q, want the query cleared and no quit", quit, m.query)
	}
	if quit := key(m, tea.KeyEscape, 0); !quit {
		t.Error("second esc on an empty query must quit")
	}
	if m.ExitDir() != "" {
		t.Errorf("ExitDir = %q after esc, want no folder change", m.ExitDir())
	}
}

func TestCtrlEJumps(t *testing.T) {
	m := testModel(t, "/r/src/main.go", "/r/fndr/dir")
	if quit := key(m, 'e', tea.ModCtrl); !quit || m.ExitDir() != "/r" {
		t.Errorf("ctrl+e with nothing selected: quit=%v ExitDir=%q, want the current folder", quit, m.ExitDir())
	}

	m = testModel(t, "/r/src/main.go", "/r/fndr/dir")
	typeText(m, "fndrdir")
	key(m, 'e', tea.ModCtrl)
	if m.ExitDir() != "/r/fndr/dir" {
		t.Errorf("ctrl+e on a folder: ExitDir = %q, want the folder itself", m.ExitDir())
	}

	m = testModel(t, "/r/src/main.go", "/r/fndr/dir")
	typeText(m, "main")
	key(m, 'e', tea.ModCtrl)
	if m.ExitDir() != "/r/src" {
		t.Errorf("ctrl+e on a file: ExitDir = %q, want its folder", m.ExitDir())
	}
}

// TestCtrlEWhileBrowsingStaysPut: browsing, the selection after going up
// rests on the folder just left; ctrl+e must not jump back into it.
func TestCtrlEWhileBrowsingStaysPut(t *testing.T) {
	m, root := browseModel(t, "")
	m.selectName(t, "src")
	key(m, tea.KeyEnter, 0)
	typeText(m, "-") // back up; the selection rests on src
	key(m, 'e', tea.ModCtrl)
	if m.ExitDir() != root {
		t.Errorf("ExitDir = %q, want the folder being browsed %q", m.ExitDir(), root)
	}
}

func TestCtrlCLeavesTheShellWhereItWas(t *testing.T) {
	m := testModel(t, "/r/main.go")
	if quit := key(m, 'c', tea.ModCtrl); !quit || m.ExitDir() != "" {
		t.Errorf("ctrl+c: quit=%v ExitDir=%q, want quit and no folder change", quit, m.ExitDir())
	}
}

func TestEditingKeys(t *testing.T) {
	m := testModel(t, "/r/x")
	typeText(m, "foo bar")

	key(m, tea.KeyBackspace, 0)
	if m.query != "foo ba" {
		t.Errorf("after backspace: %q", m.query)
	}
	key(m, 'w', tea.ModCtrl)
	if m.query != "foo " {
		t.Errorf("after ctrl+w: %q", m.query)
	}
	key(m, 'u', tea.ModCtrl)
	if m.query != "" {
		t.Errorf("after ctrl+u: %q", m.query)
	}

	typeText(m, "отч") // multi-byte input and backspace by rune
	key(m, tea.KeyBackspace, 0)
	if m.query != "от" {
		t.Errorf("Cyrillic backspace: %q, want от", m.query)
	}
}

func TestCtrlChordsAreNotText(t *testing.T) {
	m := testModel(t, "/r/x")
	send(m, tea.KeyPressMsg{Code: 'j', Text: "j", Mod: tea.ModAlt})
	if m.query != "" {
		t.Errorf("alt+j typed %q into the query", m.query)
	}
}

// TestStaleSearchIsDropped checks the race the seq counter exists for: an
// old, slow search answering after the user has typed more must not
// overwrite newer results.
func TestStaleSearchIsDropped(t *testing.T) {
	m := testModel(t, "/r/main.go", "/r/other.go")
	// Finish the older command, but let the newer reply reach Update first.
	old := runCmd(m.setQuery("other"))
	if len(old) != 1 {
		t.Fatalf("older search returned %d replies, want one", len(old))
	}
	for _, msg := range runCmd(m.setQuery("main")) {
		send(m, msg)
	}
	want := "/r/main.go"
	if got := m.resultPaths(); len(got) != 1 || got[0] != want {
		t.Fatalf("newer reply produced %q, want [%q]", got, want)
	}
	narrow, total := m.narrow, m.total

	m.Update(old[0])
	if got := m.resultPaths(); len(got) != 1 || got[0] != want {
		t.Errorf("stale reply replaced results: got %q, want [%q]", got, want)
	}
	if m.narrow != narrow || m.total != total {
		t.Error("stale reply replaced the candidates or total of the current search")
	}
}

// TestIndexGrowthRefreshesResults covers searching while the crawl is still
// running: a file indexed after the search started must still appear.
func TestIndexGrowthRefreshesResults(t *testing.T) {
	m := testModel(t, "/r/a.go")
	beginFirstCrawl(m)
	m.local.stream = finishedStream(m.local.run, indexer.Stats{Entries: 2, Skipped: 1})
	typeText(m, "b")
	if len(m.results) != 0 {
		t.Fatalf("results = %q before b.go is indexed", m.resultPaths())
	}

	send(m, batchMsg{run: m.local.run, entries: []indexer.Entry{indexer.NewEntry("/r/b.go", 0, 0, false)}})
	if got := m.resultPaths(); len(got) != 1 || got[0] != "/r/b.go" {
		t.Errorf("results = %q after indexing b.go, want it found", got)
	}
	if m.local.crawling || m.local.skipped != 1 {
		t.Errorf("crawling=%v skipped=%d, want the crawl reported finished with 1 skipped", m.local.crawling, m.local.skipped)
	}
}

func TestSameLengthIndexChangeRefreshesResults(t *testing.T) {
	m := testModel(t, "/r/old.go")
	reply := m.setQuery(".go")()

	m.local.ix.Update([]string{"/r/old.go"}, []indexer.Entry{indexer.NewEntry("/r/new.go", 0, 0, false)})
	send(m, reply)

	if got := m.resultPaths(); len(got) != 1 || got[0] != "/r/new.go" {
		t.Errorf("results = %q after same-length index change, want /r/new.go", got)
	}
}

// beginFirstCrawl makes preloaded test entries act as an early crawl batch.
func beginFirstCrawl(m *Model) {
	entries := m.local.ix.Snapshot()
	m.local.ix = &indexer.Index{}
	m.local.run = m.local.ix.BeginCrawl(m.ctx)
	m.local.ix.AddCrawlBatch(m.local.run, entries)
	m.local.crawling = true
}

// finishedStream is a crawl stream with no batches left: its next read
// reports the crawl as done with stats.
func finishedStream(run *indexer.CrawlRun, stats indexer.Stats) *crawlStream {
	batches := make(chan []indexer.Entry)
	done := make(chan indexer.CrawlResult, 1)
	close(batches)
	done <- indexer.CrawlResult{Stats: stats}
	close(done)
	return &crawlStream{run: run, batches: batches, done: done}
}

// TestViewFillsScreenExactly is the layout guarantee for the whole screen:
// exactly height lines of exactly width cells, in every state, at every size.
func TestViewFillsScreenExactly(t *testing.T) {
	sizes := [][2]int{{80, 24}, {40, 10}, {20, 5}, {200, 50}, {10, 4}}
	states := map[string]func(*Model){
		"empty query":   func(*Model) {},
		"results":       func(m *Model) { typeText(m, "go") },
		"no matches":    func(m *Model) { typeText(m, "zzz") },
		"long query":    func(m *Model) { typeText(m, strings.Repeat("g", 300)) },
		"while crawled": func(m *Model) { m.local.crawling = true; m.local.skipped = 3 },
		"long notice":   func(m *Model) { m.setNotice(strings.Repeat("cannot open ", 30), true) },
		"many tags": func(m *Model) {
			for _, t := range []string{".go", "dirs", "size>1mb", "image|archive|code", "мои", "a-long-piece-of-path"} {
				typeText(m, t)
				key(m, 't', tea.ModCtrl)
			}
			typeText(m, "ma")
		},
	}
	for name, setup := range states {
		for _, sz := range sizes {
			m := testModel(t, "/r/main.go", "/r/cmd/fndr/main.go", "/r/мои/отчёт.go", "/r/dir")
			setup(m)
			m.Update(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})

			lines := strings.Split(m.View().Content, "\n")
			if len(lines) != sz[1] {
				t.Errorf("%s at %dx%d: %d lines, want %d", name, sz[0], sz[1], len(lines), sz[1])
			}
			for i, l := range lines {
				if w := ansi.StringWidth(l); w != sz[0] {
					t.Errorf("%s at %dx%d: line %d is %d cells: %q", name, sz[0], sz[1], i, w, ansi.Strip(l))
				}
			}
		}
	}
}

func TestStatusBarIsHonest(t *testing.T) {
	m := testModel(t, "/r/a.go", "/r/b.go")
	m.local.skipped = 2
	typeText(m, "a")

	status := ansi.Strip(m.viewStatus())
	for _, want := range []string{"LOCAL", "/r", "1/2", "2 unreadable"} {
		if !strings.Contains(status, want) {
			t.Errorf("status %q is missing %q", status, want)
		}
	}
}

func TestStatusShowsSelectedFileDetails(t *testing.T) {
	m := testModel(t, "/r/a.go", "/r/b.go")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 24})
	typeText(m, ".go")
	date := time.Date(2026, time.January, 8, 12, 0, 0, 0, time.Local).UnixNano()
	for i, size := range []int64{2000, 5000} {
		path := m.results[i].Entry.Path
		m.results[i].Entry = indexer.NewEntry(path, size, date, false)
	}
	for _, size := range []string{"2 KB", "5 KB"} {
		if got := ansi.Strip(m.viewStatus()); !strings.Contains(got, size+" · 8 Jan 2026") {
			t.Fatalf("status %q, want %s and date", got, size)
		}
		key(m, tea.KeyDown, 0)
	}
	m.setNotice("cannot open file", true)
	if got := ansi.Strip(m.viewStatus()); !strings.Contains(got, "cannot open file") || strings.Contains(got, "Jan") {
		t.Errorf("status %q, want the error instead of the details", got)
	}
}

func TestHumanCount(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1k", 12_400: "12.4k", 1_250_000: "1.2M"} {
		if got := humanCount(n); got != want {
			t.Errorf("humanCount(%d) = %q, want %q", n, got, want)
		}
	}
}
