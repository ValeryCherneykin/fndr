package mutation

import (
	"encoding/json"
	"errors"
	"syscall"

	"github.com/ValeryCherneykin/fndr/internal/journal"
)

// Recovery summarizes filesystem work found during journal recovery.
type Recovery struct{ Cut, Done, Total, Fixed, Undos int }

// RecoverJournal reconciles interrupted transactions belonging to processes that have exited.
func RecoverJournal(path string) (Recovery, error) {
	recs, err := journal.Read(path)
	if err != nil {
		return Recovery{}, err
	}
	var msg Recovery
	var failure error
	for _, b := range cutOff(recs) {
		if alive(b.Intent.PID) {
			continue
		}
		trash, err := HomeTrash()
		if err != nil {
			return msg, errors.Join(failure, err)
		}
		steps, fixed, rerr := Recover(b.Intent, trash)
		msg.Cut++
		msg.Done, msg.Total, msg.Fixed = msg.Done+len(steps), msg.Total+len(b.Intent.Plan), msg.Fixed+fixed
		if rerr == nil {
			rerr = appendRecord(path, record{Batch: &Batch{ID: b.ID, Time: b.Time, Steps: steps}})
		}
		if rerr != nil {
			failure = errors.Join(failure, rerr)
		}
	}
	for _, u := range undosCutOff(recs) {
		if alive(u.PID) {
			continue
		}
		fixed, rerr := RecoverUndo(u.steps, u.PID)
		msg.Cut, msg.Undos, msg.Fixed = msg.Cut+1, msg.Undos+1, msg.Fixed+fixed
		if rerr == nil {
			rerr = appendRecord(path, record{Recovered: u.ID})
		}
		if rerr != nil {
			failure = errors.Join(failure, rerr)
		}
	}
	return msg, failure
}

// undoCut is an undo begun and never ended, with its batch's steps.
type undoCut struct {
	undoing
	steps []Step
}

// undosCutOff returns the undos recs begin and never end, in order: an
// undo of a batch is over once undone or put right, and a later undo of
// the same batch (ctrl+z again) is a new one, cut off or not.
func undosCutOff(recs [][]byte) []undoCut {
	steps := map[string][]Step{}
	open := map[string]int{} // batch ID → pid of the undo under way
	var order []string
	for _, data := range recs {
		var r record
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		switch {
		case r.Batch != nil:
			steps[r.Batch.ID] = r.Batch.Steps
		case r.Undoing != nil:
			open[r.Undoing.ID] = r.Undoing.PID
			order = append(order, r.Undoing.ID)
		case r.Undone != "":
			delete(open, r.Undone)
		case r.Recovered != "":
			delete(open, r.Recovered)
		}
	}
	var out []undoCut
	for _, id := range order {
		if pid, ok := open[id]; ok {
			out = append(out, undoCut{undoing{ID: id, PID: pid}, steps[id]})
			delete(open, id) // once, however many times it was begun
		}
	}
	return out
}

// cutOff returns the changes recs begin and never end.
func cutOff(recs [][]byte) []begun {
	var begins []begun
	ended := map[string]bool{}
	open := map[string]int{}
	for _, data := range recs {
		var r record
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		switch {
		case r.Begin != nil:
			open[r.Begin.ID] = len(begins)
			begins = append(begins, *r.Begin)
		case r.Prepared != nil:
			p := r.Prepared
			if i, ok := open[p.Batch]; ok {
				ops := begins[i].Intent.Ops
				for _, file := range p.Files {
					if file.Op >= 0 && file.Op < len(ops) {
						ops[file.Op].Proof = file.Proof
					}
				}
			}
		case r.Batch != nil:
			// The completed steps are already undoable. Recover only the
			// stranded operations, retaining their original identity proofs.
			if i, ok := open[r.Batch.ID]; ok && len(r.Pending) > 0 {
				b := begins[i]
				in := Intent{Dir: b.Intent.Dir, PID: b.Intent.PID}
				for _, op := range r.Pending {
					if op >= 0 && op < len(b.Intent.Plan) && op < len(b.Intent.Ops) {
						in.Plan = append(in.Plan, b.Intent.Plan[op])
						in.Ops = append(in.Ops, b.Intent.Ops[op])
					}
				}
				b.ID += "/recovery"
				b.Intent = in
				begins = append(begins, b)
			}
			ended[r.Batch.ID] = true
			delete(open, r.Batch.ID)
		}
	}
	var out []begun
	for _, b := range begins {
		if !ended[b.ID] {
			out = append(out, b)
		}
	}
	return out
}

// alive reports whether process pid is running: signal 0 is not sent, only
// checked. EPERM is a process of another user's: running.
func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
