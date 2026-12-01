package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ValeryCherneykin/fndr/internal/frecency"
	"github.com/ValeryCherneykin/fndr/internal/mutation"
)

// ctrl+z takes back the last change fndr made to the disk: an OIL write
// or a ctrl+r, whole, however long ago, by the steps mutation.Run kept
// (mutation.Undo says what is safe). Every batch of steps goes into a
// journal on the disk, next to the history, so it outlives fndr: undo
// what was done yesterday. With history = off nothing is written there;
// batches are kept while fndr runs, and undo works until it quits.
//
// ctrl+z asks first, naming what it takes back and when: it may be a
// batch of another day, and the user must know which.
//
// A begin with no batch is a change cut off by a crash. Copies and creates
// need a prepared record synced before publication so recovery can tell
// their result from a file put there by another process.

// undoState is a batch ctrl+z offered to take back, for y to do it.
type undoState struct{ batch mutation.Batch }

type (
	// undoFoundMsg is the last batch, read from the journal; ok false if
	// there is none to undo.
	undoFoundMsg struct {
		batch mutation.Batch
		ok    bool
		err   error
	}
	// undoneMsg is a batch taken back: undone of its steps, err naming
	// the others.
	undoneMsg struct {
		batch  mutation.Batch
		undone int
		err    error
	}
	// recoveredMsg is what the changes cut off last time came to.
	recoveredMsg struct {
		mutation.Recovery
		err error
	}
)

// journalPath is where batches are kept: beside the history.
func journalPath() (string, error) {
	hist, err := frecency.DefaultPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(hist), "journal"), nil
}

// journaled is where a change is written down: the journal ("" for
// none) and the change's ID, for its begin and its batch.
type journaled struct {
	path, id string
	tutor    *tutorState
}

func (j journaled) trash() (*mutation.Trash, error) {
	if j.tutor != nil {
		return mutation.LocalTrash(j.tutor.trash), nil
	}
	return mutation.HomeTrash()
}

// journal names a change about to start, to be written down.
func (m *Model) journaled() journaled {
	return journaled{path: m.journal, id: m.newBatchID(), tutor: m.tutor}
}

// newBatchID names a change about to start, for its begin and its batch:
// unique across fndr running at once, in other panes.
func (m *Model) newBatchID() string {
	m.batchSeq++
	return strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(m.batchSeq)
}

func (j journaled) transactionLog() mutation.TransactionLog {
	if j.path == "" {
		return nil
	}
	return mutation.BatchLog{Path: j.path, ID: j.id}
}

func (m *Model) rememberBatch(id string, steps []mutation.Step) {
	if m.journal == "" && len(steps) > 0 {
		m.batches = append(m.batches, mutation.Batch{ID: id, Time: time.Now(), Steps: steps})
	}
}

func (m *Model) reportJournalError(err error) {
	if err != nil {
		m.setNotice(m.notice+" · journal: "+err.Error(), true)
	}
}

func recoverJournal(path string) tea.Cmd {
	return func() tea.Msg {
		summary, err := mutation.RecoverJournal(path)
		return recoveredMsg{Recovery: summary, err: err}
	}
}

// recovered says what the changes cut off last time came to, and catches
// the index and the listing up with the disk: read at start, they may hold
// what recovery took away (a copy cut off, under its hidden name). Nothing
// done, nothing said; nothing cut off, nothing read again.
func (m *Model) recovered(msg *recoveredMsg) tea.Cmd {
	if msg.Cut == 0 {
		if msg.err != nil {
			m.setNotice(safeText("journal: "+msg.err.Error()), true)
		}
		return nil
	}
	switch {
	case msg.err != nil:
		m.setNotice(safeText("cut off last time, and not all put right: "+msg.err.Error()), true)
	case msg.Done == 0 && msg.Fixed == 0 && msg.Undos == 0:
	default:
		text := fmt.Sprintf("cut off last time: %d of %d done", msg.Done, msg.Total)
		if msg.Total == 0 { // only an undo was
			text = "an undo was cut off last time"
		}
		if msg.Fixed > 0 {
			text += fmt.Sprintf(", %d put back from a hidden name", msg.Fixed)
		}
		switch {
		case msg.Undos > 0:
			text += " — ctrl+z finishes the undo"
		case msg.Done > 0:
			text += " — ctrl+z takes it back"
		}
		m.setNotice(text, false)
	}
	m.caughtUp = time.Time{}
	return m.catchUp(time.Now())
}

// startUndo looks for the batch to take back and offers it.
func (m *Model) startUndo() tea.Cmd {
	if m.journal == "" {
		if n := len(m.batches); n > 0 {
			b := m.batches[n-1]
			return func() tea.Msg { return undoFoundMsg{batch: b, ok: true} }
		}
		return func() tea.Msg { return undoFoundMsg{} }
	}
	path := m.journal
	return func() tea.Msg {
		b, ok, err := mutation.LastUndoable(path)
		return undoFoundMsg{batch: b, ok: ok, err: err}
	}
}

// undoFound offers the batch found, or says there is none.
func (m *Model) undoFound(msg *undoFoundMsg) {
	switch {
	case msg.err != nil:
		m.setNotice("undo: "+msg.err.Error(), true)
	case !msg.ok:
		m.setNotice("nothing to undo", false)
	default:
		m.undoing = &undoState{batch: msg.batch}
		m.setNotice(safeText(fmt.Sprintf("undo %s (%s)?", m.describe(msg.batch.Steps), when(msg.batch.Time, time.Now())))+"   y yes   esc no", false)
	}
}

// undoKey answers the offer: y takes the batch back, anything else drops
// it.
func (m *Model) undoKey(msg tea.KeyPressMsg) tea.Cmd {
	st := m.undoing
	m.undoing = nil
	if msg.String() != "y" {
		return nil
	}
	m.setNotice("undoing…", false)
	j, b := journaled{path: m.journal, tutor: m.tutor}, st.batch
	path := j.path
	return func() tea.Msg {
		endWrite, err := j.tutor.beginWrite()
		if err != nil {
			return undoneMsg{batch: b, err: err}
		}
		defer endWrite()
		trash, err := j.trash()
		if err != nil {
			return undoneMsg{batch: b, err: err}
		}
		n, err := mutation.UndoBatch(path, b, trash)
		return undoneMsg{batch: b, undone: n, err: err}
	}
}

// undone says what went back, and catches the index up with it: the same
// refresh as when fndr is focused again, which reads the folders changed.
func (m *Model) undone(msg *undoneMsg) tea.Cmd {
	if m.journal == "" {
		m.batches = slices.DeleteFunc(m.batches, func(b mutation.Batch) bool { return b.ID == msg.batch.ID })
	}
	total := len(msg.batch.Steps)
	if msg.err != nil {
		m.setNotice(safeText(fmt.Sprintf("undone %d of %d: %v", msg.undone, total, msg.err)), true)
	} else {
		m.setNotice(safeText("undone: "+m.describe(msg.batch.Steps)), false)
	}
	m.caughtUp = time.Time{} // now, whatever the last one was
	cmd := m.catchUp(time.Now())
	// What came back is shown, as after a rename: searched for by name,
	// selected, no tag hiding it. Not what went to the trash: gone.
	for _, s := range msg.batch.Steps {
		back := s.Kind == mutation.OpRename || s.Kind == mutation.OpDelete
		if !back || !within(s.From, m.under()) {
			continue
		}
		m.tags = nil
		search := m.setQuery(filepath.Base(s.From))
		m.qpos = len(m.query)
		m.picked = s.From // after setQuery, which clears it; holds it while results move
		return tea.Batch(cmd, search)
	}
	return cmd
}

// describe names the change steps made, for a question or the status bar:
// the one step itself, or how many of each kind.
func (m *Model) describe(steps []mutation.Step) string {
	if len(steps) == 1 {
		s := steps[0]
		switch s.Kind {
		case mutation.OpDelete:
			return "trash " + filepath.Base(s.From)
		case mutation.OpRename:
			if filepath.Dir(s.From) == filepath.Dir(s.To) {
				return "rename " + filepath.Base(s.From) + " → " + filepath.Base(s.To)
			}
			return "move " + filepath.Base(s.From) + " → " + m.tildify(filepath.Dir(s.To))
		case mutation.OpCopy:
			return "copy " + filepath.Base(s.From) + " → " + m.tildify(s.To)
		case mutation.OpCreate:
			return "create " + filepath.Base(s.To)
		}
	}
	var n [4]int
	for _, s := range steps {
		if int(s.Kind) < len(n) {
			n[s.Kind]++
		}
	}
	text := fmt.Sprintf("%d changes:", len(steps))
	for _, kw := range []struct {
		kind mutation.Kind
		word string
	}{{mutation.OpRename, "renamed"}, {mutation.OpDelete, "trashed"}, {mutation.OpCopy, "copied"}, {mutation.OpCreate, "created"}} {
		if c := n[kw.kind]; c > 0 {
			text += fmt.Sprintf(" %d %s,", c, kw.word)
		}
	}
	return text[:len(text)-1]
}

// when says when t was, as a person would: the time today, the day and
// time before.
func when(t, now time.Time) string {
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	switch {
	case y1 == y2 && m1 == m2 && d1 == d2:
		return "today " + t.Format("15:04")
	case t.Year() == now.Year():
		return t.Format("Jan 2 15:04")
	}
	return t.Format("Jan 2 2006")
}
