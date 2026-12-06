package tui

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/ValeryCherneykin/fndr/internal/app"
	"github.com/ValeryCherneykin/fndr/internal/indexer"
	"github.com/ValeryCherneykin/fndr/internal/mutation"
)

// Writing an OIL buffer takes three steps, and the disk is touched only
// in the last:
//
//  1. :w turns the buffer into a plan (mutation.Diff). A line that cannot
//     become a step stops it there, with the cursor put on that line.
//  2. The plan is shown, trashes in red, and nothing happens until y.
//  3. y carries it out off the UI goroutine (mutation.Apply), then the
//     folder is read again, so the buffer shows what is really on the
//     disk, whatever happened, and what was made is selected.

// oilWrittenMsg reports a plan carried out, fully or up to a failure.
type oilWrittenMsg struct {
	dir        string
	done       mutation.Plan   // the steps that were carried out
	steps      []mutation.Step // the same, as ctrl+z takes them back
	batch      string          // their batch's ID, begun in the journal
	err        error           // why the next one was not
	journalErr error
	quit       bool     // :wq: quit fndr once written
	remove     []string // for the index: paths gone or moved away
	add        []indexer.Entry
}

// oilWrite starts writing the buffer: it checks the edit and shows the
// plan, or says why there is none.
func (m *Model) oilWrite(quit bool) tea.Cmd {
	st := m.oil
	plan, err := st.diff()
	var lineErr *mutation.LineError
	switch {
	case errors.As(err, &lineErr):
		st.buf.GoTo(lineErr.Line - 1)
		m.setNotice(err.Error(), true)
	case err != nil:
		m.setNotice(err.Error(), true)
	case len(plan) == 0 && quit:
		return m.quit()
	case len(plan) == 0:
		m.setNotice("nothing to write", false)
	default:
		if !m.tutorPlan(st.dir, plan) {
			return nil
		}
		st.plan, st.quitAfter = plan, quit
		return countTrash(st.dir, plan)
	}
	return nil
}

// trashLimit is where counting a folder to trash stops: past it the plan
// says "10000+ items". Whether it is ten thousand or a million, the user
// sees it is a lot; counting on through node_modules would only delay it.
const trashLimit = 10000

// trashCountedMsg carries how many entries the folders of a plan hold.
type trashCountedMsg struct {
	dir    string
	counts map[string]int // by the name in the plan
}

// countTrash counts what each folder the plan trashes or copies holds, off
// the UI goroutine. The plan is shown at once; the counts join it when
// ready, within milliseconds for a usual folder.
func countTrash(dir string, plan mutation.Plan) tea.Cmd {
	var names []string
	for _, op := range plan {
		if op.Kind == mutation.OpDelete || op.Kind == mutation.OpCopy {
			names = append(names, op.From)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return func() tea.Msg {
		msg := trashCountedMsg{dir: dir, counts: map[string]int{}}
		for _, name := range names {
			path := mutation.Target(dir, name) // an Away item's is whole
			if info, err := os.Lstat(path); err == nil && info.IsDir() {
				msg.counts[name] = countEntries(path, trashLimit)
			}
		}
		return msg
	}
}

// countEntries counts what is below the folder at path, files and folders,
// stopping at limit. What cannot be read is not counted.
func countEntries(path string, limit int) int {
	n := -1                                                             // WalkDir visits path itself first
	_ = filepath.WalkDir(path, func(string, fs.DirEntry, error) error { //nolint:errcheck // a partial count is still a count
		n++
		if n >= limit {
			return fs.SkipAll
		}
		return nil
	})
	return max(n, 0)
}

// trashCounted adds the counts to the plan they were made for. They are
// keyed by name, so counts that arrive for an earlier plan of the same
// folder are still true.
func (m *Model) trashCounted(msg *trashCountedMsg) {
	if st := m.oil; st != nil && st.dir == msg.dir {
		st.trashCounts = msg.counts
	}
}

// itemCount says how much a folder to trash holds: "(empty)", "(1 item)",
// "(12 items)", "(10000+ items)".
func itemCount(n int) string {
	switch {
	case n == 0:
		return "(empty)"
	case n == 1:
		return "(1 item)"
	case n >= trashLimit:
		return fmt.Sprintf("(%d+ items)", trashLimit)
	}
	return fmt.Sprintf("(%d items)", n)
}

// confirmKey is a key while the plan is shown: y carries it out, or, with
// copies, makes it a task (tasks.go); n, esc or q go back to the buffer,
// edits intact.
func (m *Model) confirmKey(msg tea.KeyPressMsg) tea.Cmd {
	st := m.oil
	if st.applying {
		return nil // already on its way: a second y must not apply it twice
	}
	switch msg.String() {
	case "y":
		if hasCopies(st.plan) {
			return m.queueTask()
		}
		st.applying = true // renames, trash, creates: done in a moment
		return applyPlan(m.ctx, st.dir, st.plan, st.quitAfter, m.prune, nil, m.journaled())
	case "n", "esc", "q":
		st.plan = nil
	}
	return nil
}

// applyPlan carries out plan in dir, off the UI goroutine, and works out
// what the index must forget and learn, so search finds the new names at
// once.
// ctx stops it, and prog counts what its copies did.
func applyPlan(ctx context.Context, dir string, plan mutation.Plan, quit bool, prune *indexer.Prune, prog *mutation.Progress, j journaled) tea.Cmd {
	return func() tea.Msg {
		msg := oilWrittenMsg{dir: dir, quit: quit, batch: j.id}
		endWrite, err := j.tutor.beginWrite()
		if err != nil {
			msg.err = err
			return msg
		}
		defer endWrite()
		trash, err := j.trash()
		if err != nil {
			msg.err = err // before anything is done: nothing half applied
			return msg
		}
		result, err := app.ExecuteMutation(ctx, dir, plan, trash, prog, j.transactionLog(), prune)
		msg.steps, msg.err, msg.journalErr = result.Steps, err, result.JournalErr
		msg.done = plan[:len(result.Steps)]
		msg.remove, msg.add = result.Remove, result.Add
		return msg
	}
}

// oilWritten takes in a plan carried out: the index learns the changes,
// the status bar says what happened, and the folder is read again.
func (m *Model) oilWritten(msg *oilWrittenMsg) tea.Cmd {
	m.updateIndexes(msg.remove, msg.add)
	st, reveal := m.oil, revealName(msg.done)
	switch {
	case msg.err != nil:
		m.setNotice(fmt.Sprintf("%d of %d done: %v", len(msg.done), len(st.plan), msg.err), true)
	default:
		m.setNotice(summary(msg.done), false)
	}

	_, rollbackFailed := errors.AsType[*mutation.RenameRollbackError](msg.err)
	st.plan, st.applying, st.wrote = nil, false, st.wrote || len(msg.done) > 0 || len(msg.add) > 0 || rollbackFailed
	if len(msg.done) == 0 && !rollbackFailed {
		// Keep the pending edits available for correction when no step completed.
		return nil
	}
	if msg.quit && msg.err == nil && msg.journalErr == nil {
		return m.quit() // :wq, written: quit fndr, as :wq quits Vim
	}
	if st.search != nil {
		return st.oilReread() // what was written, not the search again
	}
	// What was just made is always shown: a new ".env" turns hidden names
	// on, or it would vanish the moment it exists.
	hidden := st.hidden || strings.HasPrefix(reveal, ".")
	return loadOil(msg.dir, hidden, reveal)
}

// leaveOil ends OIL. If anything was written the folder is read again
// for the list, with reveal, a name in it, selected.
func (m *Model) leaveOil(reveal string) tea.Cmd {
	wrote, search := m.oil.wrote, m.oil.search != nil
	m.yank = m.oil.carry()
	m.oil = nil
	if !wrote {
		return nil
	}
	if search {
		return m.search() // back to the search, with its query and tags, as it now finds
	}
	if reveal != "" {
		reveal = filepath.Join(m.cwd, reveal)
	}
	return m.chdir(m.cwd, reveal)
}

// revealName is what to select once a plan is done: the first thing
// created or renamed, by its name in the folder ("bin/" for "bin/run.sh").
func revealName(done mutation.Plan) string {
	for _, op := range done {
		if op.Kind == mutation.OpCreate || op.Kind == mutation.OpRename || op.Kind == mutation.OpCopy {
			first, _, _ := strings.Cut(filepath.ToSlash(filepath.Clean(op.To)), "/")
			return first
		}
	}
	return ""
}

// summary says what a plan did: "renamed 1, created 2, trashed 1".
func summary(done mutation.Plan) string {
	var renamed, moved, copied, created, trashed int
	for _, op := range done {
		switch {
		case op.Kind == mutation.OpRename && filepath.Dir(op.From) != filepath.Dir(op.To):
			moved++ // to another folder, in this one or away: as ctrl+r says
		case op.Kind == mutation.OpRename:
			renamed++
		case op.Kind == mutation.OpCopy:
			copied++
		case op.Kind == mutation.OpCreate:
			created++
		case op.Kind == mutation.OpDelete:
			trashed++
		}
	}
	var parts []string
	for _, p := range []struct {
		verb string
		n    int
	}{{"renamed", renamed}, {"moved", moved}, {"copied", copied}, {"created", created}, {"trashed", trashed}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", p.verb, p.n))
		}
	}
	return strings.Join(parts, ", ")
}
