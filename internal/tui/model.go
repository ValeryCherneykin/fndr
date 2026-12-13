package tui

import (
	"context"
	"os"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/ValeryCherneykin/fndr/internal/config"
	"github.com/ValeryCherneykin/fndr/internal/filter"
	"github.com/ValeryCherneykin/fndr/internal/frecency"
	"github.com/ValeryCherneykin/fndr/internal/indexer"
	"github.com/ValeryCherneykin/fndr/internal/mutation"
	"github.com/ValeryCherneykin/fndr/internal/search"
	"github.com/ValeryCherneykin/fndr/internal/tmux"
)

// Rows taken by everything except the result list: query line, hairline,
// status bar.
const chromeHeight = 3

// promptWidth is the width of " ❯ " before the query, where the cursor starts.
const promptWidth = 3

// Model is the state of the whole interface. Bubble Tea calls Update with
// every event and View after every Update. Only Update changes the model; View
// only reads it, which is what makes the interface testable without a
// terminal: feed messages to Update, inspect the result.
type Model struct {
	tutor  *tutorState
	start  string         // directory fndr started in, where _ goes back to in OIL
	cwd    string         // directory shown and searched (LOCAL); always at or below local.root
	home   string         // $HOME, shown as "~"
	prune  *indexer.Prune // what the crawl lists without going in
	editor string         // editor command line; empty means $VISUAL, $EDITOR, then a fallback
	icons  bool           // Nerd Font icons; off, a "/" after a folder says what it is

	editorGUI bool // the editor opens its own window: started, not waited for (open.go)

	// tmux sessions (session.go): on in the config, what a new one types
	// first, how tmux is run (nil: it is not; tests give a fake), and the
	// command fndr becomes once it has quit, outside tmux.
	tmuxOn    bool
	tmuxRun   string
	tmuxCmd   tmux.Runner
	execAfter []string
	making    string // ctrl+s offered to make this folder: y makes it, enter opens the selection

	// ctrl+z (undo.go): the journal of changes ("": kept in batches
	// while fndr runs), a batch offered to take back.
	journal  string
	batches  []mutation.Batch
	batchSeq int
	undoing  *undoState

	// Copies in the background (tasks.go): queued, the first under way;
	// whether the progress ticks come; quitting asked (leaving), waiting
	// for the tasks to end (quitWhenDone), or past asking (leaveAnyway).
	tasks        []*task
	taskSeq      int
	ticking      bool
	tickEvery    time.Duration // progressEvery; tests make it 0, as they wait for every tick
	leaving      bool
	quitWhenDone bool
	leaveAnyway  bool

	// local is what LOCAL search runs on: the index of the folder fndr
	// started in, or of wherever the user went that it does not cover.
	local *scope

	// wide, while not nil, is what search runs on instead: the scope
	// searched, crawled again with what it ignores (wide.go).
	wide *scope

	// global is the whole home, for GLOBAL search (global.go): nil until
	// Tab first asks for it. globalOn: search runs on it now.
	global   *scope
	globalOn bool

	// homeHabits is what GLOBAL shows on an empty query: the places below
	// the home the user goes to most. nil until read.
	homeHabits []search.Result

	// hist is what fndr has learned about where the user goes: entered
	// folders, opened files, jumps. nil when it could not be opened; fndr
	// then works as before and just does not learn. boosts is its snapshot
	// for search: replaced after every visit, never modified, so parallel
	// searches read it without locks.
	hist   *frecency.Store
	boosts map[string]int

	// ctx lives as long as the program; quitting cancels it, which stops the
	// crawl and any running search.
	ctx  context.Context
	stop context.CancelFunc

	// savedPath is where the home's index is kept between runs (saved.go);
	// empty, it is neither read nor written.
	savedPath   string
	indexWriter indexer.SnapshotWriter

	// savedPending: the saved index is being read; the crawls wait for it
	// (Init, savedLoaded), and so does a Tab pressed meanwhile.
	savedPending bool

	// With an empty query the list shows cwd's contents (browse); otherwise
	// search results. listing is nil until the directory has been read.
	listing []search.Result
	listSeq uint64 // latest listing request, including reloads of the same directory
	habits  int    // the first habits rows of listing are places the user goes, not contents
	listErr error
	reveal  string // path to select when the listing arrives: the folder just left

	query string
	qpos  int               // text cursor: byte offset into query, on a rune boundary
	tags  filter.Stack      // what the search is narrowed to (tags.go)
	keys  map[string]string // what each key does while searching: key → action (keys.go)

	// actionKeys are the keys of each action, as the config wrote them,
	// for the help page (help.go); help is that page, nil while closed.
	actionKeys map[string][]string
	help       *helpState
	configPath string            // where the settings are, for the help page to say
	binds      []binding         // the user's chords, from the config (binds.go)
	copier     copier            // how to copy here (copy.go); none in tests unless set
	yanking    bool              // ctrl+y was pressed: the next key says what to copy (copy.go)
	narrow     *search.Narrowing // candidates from the last accepted search
	release    func()            // gives freed memory back to the system: debug.FreeOSMemory, a counter in tests (crawl.go)

	// caughtUp is when the indexes last caught up with the disk, lastKey
	// when the last key came (catchup.go).
	caughtUp, lastKey time.Time
	pending           []string        // the keys of a chord pressed so far, waiting for the rest
	results           []search.Result // what the list shows: the listing or search results
	total             int             // matches in the index, of which results holds the best

	// oil is the folder being edited in OIL mode (oil.go), nil outside it.
	oil *oilState
	// oilRead identifies the only OIL load still allowed to replace a buffer.
	oilRead *oilReadRequest

	// yank is what was last yanked in OIL, by path, for p in the next
	// buffer: yy in one folder and p in another copies across (oilyank.go).
	yank carried

	// rename is the path ctrl+r is editing (rename.go); nil otherwise.
	rename *renameState

	// Searches run off the UI goroutine. Every new search gets a fresh seq and
	// cancels the previous one; a reply whose seq is not the latest is stale
	// (the user has typed since) and is dropped.
	seq          int
	searching    bool
	cancelSearch context.CancelFunc

	cursor int // selected row in results
	offset int // first visible row

	// picked is the path the user moved the selection to, "" until they
	// do. While the crawl runs, the same query is searched again and again
	// and better matches push rows down; the selection follows picked, not
	// the row number, or enter would open whatever slid under the cursor.
	// A new query or folder starts over at the top.
	picked string
	width  int
	height int

	// preview is the ctrl+v switch. Off by default: most of the time the list
	// is all that is needed, and with the pane off nothing is read at all.
	preview bool

	// paneWant is the path the pane should show: the selection, once the
	// pane is shown. paneCache holds previews already read, by path; see
	// pane.go for how they are loaded.
	paneWant string
	// paneScroll is the first line of the preview shown: ctrl+j, ctrl+k
	// (pane.go). A new selection starts at its top.
	paneScroll int
	paneCache  map[string]paneEntry
	paneEpoch  uint64 // invalidates reads and image builds started before the cache was cleared

	// Pictures in the pane (image.go). graphics: the terminal can show
	// them; tmux: escape sequences must be wrapped to pass through it.
	// imageOwner maps each image id handed out to the path it shows.
	graphics                            graphicsProtocol
	tmux, probeGraphics, graphicsProbed bool
	cellWidth, cellHeight               int
	cellExact                           bool
	imageSeq                            int
	imageOwner                          [256]string
	inlineSeq                           int
	inlineClearing                      bool
	inline                              atomic.Pointer[inlineFrame]

	// exitDir is the folder the shell should change to once fndr exits: set
	// by ctrl+e, left empty by esc and ctrl+c, which leave the shell where
	// it was.
	exitDir string

	// notice reports the last action in the status bar until the next key:
	// what was opened, or why it could not be.
	notice    string
	noticeErr bool
}

// New returns a model that will index and search root once the program
// starts.
func New(root string, cfg *config.Config, cfgErrs []error) *Model {
	home, _ := os.UserHomeDir() // best effort: without it paths just are not shortened
	m := newModel(root, home, &indexer.Index{})
	m.local.crawling = true // Init starts it
	m.preview, m.editor, m.icons, m.editorGUI = cfg.Preview, cfg.Editor, cfg.Icons, cfg.EditorGUI
	m.tmuxOn, m.tmuxRun, m.tmuxCmd = cfg.Tmux, cfg.TmuxRun, tmux.Exec

	// Pictures off is the terminal's lack of them: a card for every file,
	// and nothing sent to tmux to let them through.
	m.graphics, m.tmux = detectGraphics(os.Getenv)
	if !cfg.Images {
		m.graphics = graphicsNone
	}
	m.probeGraphics = cfg.Images && m.graphics == graphicsNone && !m.tmux

	// Off, the index and the history are neither read nor written: what is
	// on the disk from before is left as it is, for the user to delete.
	if path, err := indexer.DefaultSavedPath(); err == nil && home != "" && cfg.SaveIndex {
		m.savedPath = path
	}
	if cfg.History {
		hist, err := openHistory()
		if err != nil {
			m.setNotice("not learning this time: "+err.Error(), true)
		}
		m.useHistory(hist)
		// The journal names files as the history does: off with it.
		m.journal, _ = journalPath() //nolint:errcheck // without a home: undo while fndr runs
	}

	m.copier = systemCopier()
	m.useConfig(cfg, cfgErrs)
	return m
}

// newModel builds a model around an existing index without starting a crawl,
// so tests can control exactly what is indexed.
func newModel(root, home string, ix *indexer.Index) *Model {
	ctx, stop := context.WithCancel(context.Background())
	m := &Model{
		release:   debug.FreeOSMemory,
		icons:     true,
		tickEvery: progressEvery,
		cwd:       root, start: root, home: home, prune: indexer.DefaultPrune(home),
		local: &scope{root: root, ix: ix},
		ctx:   ctx, stop: stop,
	}
	m.useKeys(config.Default().Keys)
	return m
}

// Init reads the starting directory and starts the crawl.
func (m *Model) Init() tea.Cmd {
	var passthrough tea.Cmd
	if m.graphics == graphicsKitty && m.tmux {
		passthrough = allowPassthrough
	}
	if m.journal != "" {
		// Changes cut off last time are put right first thing, in the
		// background, alongside whatever starts.
		passthrough = tea.Batch(passthrough, recoverJournal(m.journal))
	}
	switch {
	case !m.local.crawling:
		return tea.Batch(m.load(m.cwd), passthrough)
	case m.savedPath != "":
		// The crawls start once the saved index is read (savedLoaded):
		// started now, they would fill the indexes it is meant to fill.
		m.savedPending = true
		return tea.Batch(m.load(m.cwd), loadSaved(m.savedPath, m.home, m.prune.Rules()), passthrough)
	}
	return tea.Batch(m.load(m.cwd), m.startCrawl(m.local), passthrough)
}

// Update applies one event to the model. After every event the preview pane
// catches up with the selection, wherever the event moved it: a key, a search
// reply, a folder listing.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.tutor != nil {
		if key, ok := msg.(tea.KeyPressMsg); ok {
			switch {
			case m.tutor.skip(key):
				return m, nil
			case key.String() == "ctrl+c" && !m.leaving:
				cmd := m.quit()
				return m, cmd
			}
		}
		if size, ok := msg.(tea.WindowSizeMsg); ok {
			m.tutor.footerHeight = min(6, max(0, size.Height-4))
			size.Height -= m.tutor.footerHeight
			msg = size
		}
	}
	cmd := m.update(msg)
	if m.tutor != nil {
		m.tutor.advance(m, msg)
	}
	pane := m.wantPreview()
	if !m.probeGraphics && !m.graphics.inline() {
		return m, tea.Batch(cmd, pane)
	}
	return m, tea.Batch(cmd, pane, m.probeInline(), m.syncInline())
}

// update does the work of Update for one event; Update wraps it so the pane
// check cannot be forgotten on any of its many return paths.
func (m *Model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.scrollToCursor()
		if m.oil != nil {
			m.oilScroll()
		}
		if m.help != nil {
			m.help.clamp(m.listHeight())
		}
		if m.graphics == graphicsSixel {
			return requestCellSize()
		}
		return nil
	case uv.PrimaryDeviceAttributesEvent:
		return m.enableSixel(msg)
	case inlineClearedMsg:
		m.inlineClearing = false
	case uv.CellSizeEvent:
		if m.graphics == graphicsSixel && m.setCellSize(msg.Width, msg.Height) {
			m.cellExact = true
		}
	case uv.PixelSizeEvent:
		if m.graphics == graphicsSixel && !m.cellExact && m.width > 0 && m.height > 0 {
			m.setCellSize(msg.Width/m.width, msg.Height/m.height)
		}

	case oilMsg:
		cmd := m.oilLoaded(&msg)
		return cmd

	case oilWrittenMsg:
		learn := m.relearn(msg.dir, msg.done)
		m.rememberBatch(msg.batch, msg.steps)
		written := m.oilWritten(&msg)
		m.reportJournalError(msg.journalErr)
		return tea.Batch(learn, written)
	case trashCountedMsg:
		m.trashCounted(&msg)
	case taskDoneMsg:
		return m.taskDone(&msg)
	case progressTickMsg:
		cmd := m.progressTicked()
		return cmd
	case renamedMsg:
		learn := m.relearn(msg.dir, msg.done)
		m.rememberBatch(msg.batch, msg.steps)
		renamed := m.renamed(&msg)
		m.reportJournalError(msg.journalErr)
		return tea.Batch(learn, renamed)

	case undoFoundMsg:
		m.undoFound(&msg)
		return nil
	case undoneMsg:
		return m.undone(&msg)
	case recoveredMsg:
		return m.recovered(&msg)

	case tea.KeyPressMsg:
		catchUp := m.keyCatchUp(time.Now())
		return tea.Batch(catchUp, m.handleKey(msg))

	case tea.FocusMsg:
		// Back from another window or pane: what changed meanwhile.
		cmd := m.catchUp(time.Now())
		return cmd

	case sessionMsg:
		return m.sessionOpened(&msg)

	case copiedMsg:
		m.copied(&msg)
		return nil

	case tea.PasteMsg:
		m.pending, m.yanking, m.making, m.undoing, m.leaving = nil, false, "", nil, false // a chord is pressed, not pasted: what follows is typing again
		if m.oil != nil {
			m.oilPaste(msg.Content)
			return nil
		}
		m.oilRead = nil
		// A pasted path or name becomes the query. Whitespace runs, newlines
		// included, become one space; other control characters, such as
		// the ESC of an escape sequence, are dropped: the line is printed.
		text := strings.Join(strings.Fields(dropControls(msg.Content)), " ")
		if m.rename != nil {
			m.rename.line.insert(text)
			return nil
		}
		l := m.queryLine()
		l.insert(text)
		cmd := m.setQueryLine(l)
		return cmd

	case crawlStartedMsg:
		cmd := m.crawlStarted(&msg)
		return cmd

	case batchMsg:
		cmd := m.batch(&msg)
		return cmd

	case crawlDoneMsg:
		cmd := m.crawlDone(&msg)
		return cmd

	case searchMsg:
		cmd := m.searched(&msg)
		return cmd

	case listMsg:
		m.listed(&msg)
		return nil

	case savedMsg:
		cmd := m.savedLoaded(&msg)
		return cmd

	case indexSavedMsg:
		m.indexSaved(msg)
		return nil

	case homeHabitsMsg:
		m.homeHabitsLoaded(&msg)
		return nil

	case openMsg:
		return msg.run()

	case historySavedMsg:
		cmd := m.historySaved(msg)
		return cmd

	case openedMsg:
		m.opened(msg)
		return m.invalidatePreview()

	case paneTickMsg:
		cmd := m.paneTick(msg)
		return cmd

	case paneMsg:
		m.paneLoaded(&msg)
		return nil

	case paneImageMsg:
		cmd := m.imageLoaded(&msg)
		return cmd
	}
	return nil
}

// SetConfigPath tells the model where its settings came from, for the
// help page to say where they are changed. written: fndr has just made
// the file, which the status line says, so it is found.
func (m *Model) SetConfigPath(path string, written bool) {
	m.configPath = path
	if written {
		m.Tell("settings: " + m.tildify(path) + " — every key and setting, explained")
	}
}

// Tell says s in the status line, unless something is said there already:
// a mistake is worth more than news.
func (m *Model) Tell(s string) {
	if m.notice == "" {
		m.setNotice(s, false)
	}
}

// ExitDir returns the folder the shell should change to after the program
// exits, or "" to stay where it was.
func (m *Model) ExitDir() string { return m.exitDir }

// quit stops every crawl and search and ends the program.
func (m *Model) quit() tea.Cmd {
	if len(m.tasks) > 0 && !m.leaveAnyway {
		m.askLeave() // a copy under way: not cut off by a stray esc
		return nil
	}
	m.stop()
	if m.graphics == graphicsKitty && m.imageSeq > 0 {
		return tea.Sequence(tea.Raw(deleteImages(m.tmux)), tea.Quit)
	}
	return tea.Quit
}
