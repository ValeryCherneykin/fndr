package mutation

import (
	"context"
	"errors"
	"fmt"
)

// TransactionLog records one batch under the same ID through all three writes.
type TransactionLog interface {
	Begin(Intent) error
	Prepared([]PreparedFile) error
	Finish(steps []Step, pending []int) error
}

// Result retains completed steps even if execution or the final journal write fails.
type Result struct {
	Steps []Step
	// JournalErr reports a failed final record even when all disk changes succeeded.
	JournalErr error
}

// Execute returns every completed step, including when a later operation fails.
// A nil log runs the plan with in-memory undo only.
func Execute(ctx context.Context, dir string, plan Plan, trash *Trash, prog *Progress, log TransactionLog) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	in := Prepare(dir, plan)
	var save func([]PreparedFile) error
	if log != nil {
		if err := log.Begin(in); err != nil {
			return Result{}, fmt.Errorf("journal: %w", err)
		}
		save = log.Prepared
	}
	steps, err := RunIntent(ctx, in, trash, prog, save)
	result := Result{Steps: steps}
	if log != nil {
		result.JournalErr = log.Finish(steps, pendingOps(in, err))
	}
	return result, err
}

// pendingOps selects only staging paths explicitly reported as stranded.
// A failed batch may also contain completed steps and operations never started.
func pendingOps(in Intent, err error) []int {
	if err == nil {
		return nil
	}
	paths := map[string]bool{}
	collectStranded(err, paths)
	var pending []int
	for i, op := range in.Ops {
		if paths[op.Temp] {
			pending = append(pending, i)
		}
	}
	return pending
}

func collectStranded(err error, paths map[string]bool) {
	switch e := err.(type) { //nolint:errorlint // walk every joined error to retain all stranded paths
	case *CleanupError:
		paths[e.Path] = true
	case *RenameRollbackError:
		for _, entry := range e.Entries {
			paths[entry.Temp] = true
		}
	case interface{ Unwrap() []error }:
		for _, child := range e.Unwrap() {
			collectStranded(child, paths)
		}
	default:
		if child := errors.Unwrap(err); child != nil {
			collectStranded(child, paths)
		}
	}
}
