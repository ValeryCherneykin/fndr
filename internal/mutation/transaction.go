package mutation

import (
	"context"
	"fmt"
)

// TransactionLog records one batch under the same ID through all three writes.
type TransactionLog interface {
	Begin(Intent) error
	Prepared([]PreparedFile) error
	Finish([]Step) error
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
		result.JournalErr = log.Finish(steps)
	}
	return result, err
}
