package tui

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ValeryCherneykin/fndr/internal/indexer"
	"github.com/ValeryCherneykin/fndr/internal/opener"
	"github.com/ValeryCherneykin/fndr/internal/search"
)

// Browsing works like Finder: an empty query shows the contents of cwd,
// enter goes into a folder and "-" goes back out.
// Search follows: typing searches below cwd, so the folder the user is in
// is always the scope.
//
// The listing is read from disk, not from the index (see indexer.List), in
// a command like everything else that touches the disk.

// listMsg carries a folder read from disk.
type listMsg struct {
	dir     string
	entries []indexer.Entry
	habits  []indexer.Entry // places below dir the user goes to, that still exist
	err     error
}

// habitsShown is how many habits are offered above a folder's contents:
// enough for the few places that matter, few enough not to push the folder
// itself off the screen.
const habitsShown = 5

// loadListing reads dir in the background, along with the habits below it
// that still exist. habits come from the history, in memory; checking that
// they exist takes the disk, so it happens here and not in Update. A place
// that was deleted or moved simply is not offered.
func loadListing(dir string, habits []string) tea.Cmd {
	return func() tea.Msg {
		es, err := indexer.List(dir)
		return listMsg{dir: dir, entries: es, err: err, habits: existing(habits)}
	}
}

// existing returns the entries of paths that are still on the disk, in
// order: a place deleted or moved since is simply not offered. It takes
// the disk, so it runs in commands, not in Update.
func existing(paths []string) []indexer.Entry {
	var es []indexer.Entry
	for _, p := range paths {
		if info, err := os.Stat(p); err == nil {
			es = append(es, indexer.NewEntry(p, info.Size(), info.ModTime().UnixNano(), info.IsDir()))
		}
	}
	return es
}

// load reads dir with the habits below it.
func (m *Model) load(dir string) tea.Cmd {
	var habits []string
	if m.hist != nil {
		habits = m.hist.Top(dir, habitsShown, time.Now())
	}
	return loadListing(dir, habits)
}

// listed stores a directory listing, unless the user has moved on since it
// was requested.
func (m *Model) listed(msg *listMsg) {
	if msg.dir != m.cwd {
		return
	}
	m.listErr = msg.err
	m.habits = len(msg.habits)
	// Habits first, then the folder's contents: one list, so moving,
	// Enter and Ctrl+E work on habit rows exactly as on any other.
	m.listing = make([]search.Result, 0, len(msg.habits)+len(msg.entries))
	for _, e := range msg.habits {
		m.listing = append(m.listing, search.Result{Entry: e})
	}
	for _, e := range msg.entries {
		m.listing = append(m.listing, search.Result{Entry: e})
	}
	if m.browsing() {
		m.showListing()
	}
}

// showListing puts the listing on screen, selecting the folder just come
// up from, if any: going back out lands where you went in, as in Finder.
func (m *Model) showListing() {
	m.cursor, m.offset, m.picked = 0, 0, ""
	if m.globalOn {
		m.results, m.total = m.homeHabits, len(m.homeHabits)
		return
	}
	if m.listing == nil {
		m.results, m.total = nil, 0
		return // not read yet; keep reveal for when it is
	}
	m.results = m.withGhosts(m.listing)
	m.total = len(m.results)
	// The folder just left is looked for among the contents, not the
	// habits above them: that is where it sits in the folder.
	for i := m.habits; i < len(m.results); i++ {
		if m.results[i].Entry.Path == m.reveal {
			m.cursor = i
			break
		}
	}
	m.reveal = ""
	m.scrollToCursor()
}

// activate is enter on the selected row: go into a folder, open a file.
func (m *Model) activate() tea.Cmd {
	if m.tutor != nil && m.searching {
		m.setNotice("wait for the search results, then press enter", false)
		return nil
	}
	if len(m.results) == 0 || m.ghostRefuses() {
		return nil
	}
	e := &m.results[m.cursor].Entry
	save := m.learn(e.Path)
	if !e.IsDir {
		return tea.Batch(save, m.openSelected())
	}
	if opener.IsApp(e.Path, e.IsDir) {
		if !m.tutorAllows(e.Path) {
			return nil
		}
		// Started, as Finder and Spotlight do; OIL still goes inside.
		return tea.Batch(save, m.launch(e.Path))
	}
	dir, err := realDir(e.Path)
	if err != nil {
		m.setNotice(err.Error(), true)
		return save
	}
	return tea.Batch(save, m.chdir(dir, ""))
}

// realDir returns where entering the folder at path should lead: path
// itself, or, if path is a link, the folder it points to, as "cd -P" does.
// The crawl never follows links, so files behind one are indexed under the
// real path, if at all; under the link's path, search would find nothing.
//
// Only a link is resolved. Resolving every folder would also rewrite links
// above it ("/tmp" is "/private/tmp" on macOS) and move the user out of
// the indexed tree for nothing. An lstat or two: microseconds on a local
// disk, cheap enough not to need a command.
func realDir(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return path, nil // not a link; a vanished folder is reported by its listing
	}
	return filepath.EvalSymlinks(path)
}

// up goes to the parent of cwd and selects the folder it came from.
func (m *Model) up() tea.Cmd {
	parent := filepath.Dir(m.cwd)
	if parent == m.cwd {
		m.setNotice("already at the top", false)
		return nil
	}
	return m.chdir(parent, m.cwd)
}

// chdir makes dir the current folder: the query is cleared, the listing
// reloaded, and search narrowed to dir. Going where the index does not
// reach starts a new crawl from dir: above root, or into a folder the
// crawl listed without entering (node_modules, .github, a bin/ that
// .gitignore names).
func (m *Model) chdir(dir, reveal string) tea.Cmd {
	if !m.tutorAllows(dir) {
		return nil
	}
	m.cwd, m.reveal = dir, reveal
	m.globalOn = false // a folder entered is searched in: LOCAL there
	m.dropWide()       // it searched the folder left
	m.listing, m.listErr = nil, nil
	m.query, m.qpos = "", 0 // the cursor must never point past the query
	// Tags too: they were how the folder was found, and inside it the user
	// wants its contents. Kept, has: would show nothing by its own rule (the
	// folder found is the deepest), dirs would hide every file.
	m.tags = nil
	m.search() // cancels any search in flight and shows the (empty) listing

	cmds := []tea.Cmd{m.load(dir)}
	if !within(dir, m.local.root) || !m.prune.Reaches(m.local.root, dir) {
		// A new scope, never this one changed in place: it may be GLOBAL's
		// too (fndr started in the home), and GLOBAL stays the home.
		if m.local != m.global && m.local.stop != nil {
			m.local.stop() // its crawl is no one's any more
		}
		if dir == m.home && m.global != nil {
			m.local = m.global // back home: one index again
		} else {
			m.local = &scope{root: dir, ix: &indexer.Index{}}
			m.local.ix.Add(m.fromGlobal(dir))
			cmds = append(cmds, m.startCrawl(m.local)) // with entries, a quiet refresh
		}
	}
	return tea.Batch(cmds...)
}

// fromGlobal returns what the home's index holds below dir, for LOCAL to
// search at once instead of after a crawl of its own: GLOBAL search, then
// Enter on a folder, lands there with the folder already searchable.
//
// Nothing if GLOBAL has no whole picture of dir: no index yet, its first
// crawl still running (what it holds is a part), or dir is a folder its
// crawl lists without entering (node_modules, .github).
//
// A pass over every entry, not a binary search: the index is in crawl
// order, and after any edit would be even if a crawl sorted it. Measured
// on a home of 88k, 54k of them below the folder: 2.3 ms, once per Enter,
// against a crawl of the folder in the hundred milliseconds.
func (m *Model) fromGlobal(dir string) []indexer.Entry {
	g := m.global
	if g == nil || g.err != nil || (g.crawling && !g.ix.Refreshing()) ||
		!within(dir, g.root) || !m.prune.Reaches(g.root, dir) {
		return nil
	}
	var below []indexer.Entry
	for _, e := range g.ix.Snapshot() {
		if len(e.Path) > len(dir) && within(e.Path, dir) {
			below = append(below, e)
		}
	}
	return below
}

// within reports whether path is dir or lies below it. Both are absolute
// and cleaned.
func within(path, dir string) bool {
	if path == dir || dir == string(filepath.Separator) {
		return true
	}
	return strings.HasPrefix(path, dir+string(filepath.Separator))
}
