// Package app coordinates filesystem operations and index updates.
package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/ValeryCherneykin/fndr/internal/indexer"
	"github.com/ValeryCherneykin/fndr/internal/mutation"
)

// MutationResult carries the completed filesystem operations and the entries
// to publish in every affected search scope.
type MutationResult struct {
	mutation.Result
	Remove []string
	Add    []indexer.Entry
}

// ExecuteMutation applies a plan and reads the resulting paths off the UI goroutine.
func ExecuteMutation(ctx context.Context, dir string, plan mutation.Plan, trash *mutation.Trash, prog *mutation.Progress, log mutation.TransactionLog, prune *indexer.Prune) (MutationResult, error) {
	if err := ctx.Err(); err != nil {
		return MutationResult{}, err
	}
	made := madeOnTheWay(dir, plan)
	result, err := mutation.Execute(ctx, dir, plan, trash, prog, log)
	return reconcileMutation(result, err, made, prune), err
}

func reconcileMutation(result mutation.Result, err error, made []string, prune *indexer.Prune) MutationResult {
	out := MutationResult{Result: result}
	seen := make(map[string]bool, len(result.Steps)+len(made))
	addEntries := func(path string, descendants bool) {
		if seen[path] {
			return
		}
		for _, e := range entriesAt(path, prune, descendants) {
			if !seen[e.Path] {
				out.Add = append(out.Add, e)
				seen[e.Path] = true
			}
		}
	}
	for _, step := range result.Steps {
		switch step.Kind {
		case mutation.OpDelete:
			out.Remove = append(out.Remove, step.From)
			continue
		case mutation.OpRename:
			out.Remove = append(out.Remove, step.From)
		}
		addEntries(step.To, step.Kind != mutation.OpCreate)
	}
	// Another process may have occupied the original path during rollback.
	// Re-read it so any replacement is indexed with its own metadata.
	if rollback, ok := errors.AsType[*mutation.RenameRollbackError](err); ok {
		for _, entry := range rollback.Entries {
			out.Remove = append(out.Remove, entry.From)
			addEntries(entry.From, true)
		}
	}
	for _, d := range made {
		if seen[d] {
			continue
		}
		if info, readErr := os.Lstat(d); readErr == nil && info.IsDir() {
			out.Add = append(out.Add, indexer.NewEntry(d, info.Size(), info.ModTime().UnixNano(), true))
		}
	}
	return out
}

// madeOnTheWay returns the folders the plan's writes and renames go into that are not
// there yet. A mutation can make them (docs/ for ideas.md → docs/ideas.md), and
// the index must learn them too, or dirs would miss docs until the next
// crawl, the very thing made out of sight. Asked before Apply: after it,
// a folder made and a folder found look the same.
func madeOnTheWay(dir string, plan mutation.Plan) []string {
	var made []string
	seen := map[string]bool{}
	for _, op := range plan {
		if op.Kind == mutation.OpDelete {
			continue
		}
		// Up to the first folder that is there: in dir, or, for a move away,
		// anywhere above the target.
		for d := filepath.Dir(mutation.Target(dir, op.To)); d != dir && !seen[d]; d = filepath.Dir(d) {
			seen[d] = true
			if _, err := os.Lstat(d); err == nil {
				break // there, and so is every folder above it
			}
			made = append(made, d)
		}
	}
	return made
}

// entriesAt returns the entry at path and, for a folder prune lets a crawl
// into, everything below it: renamed to ".old", a folder is hidden and
// stays closed, as the next crawl would leave it.
func entriesAt(path string, prune *indexer.Prune, descendants bool) []indexer.Entry {
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	es := []indexer.Entry{indexer.NewEntry(path, info.Size(), info.ModTime().UnixNano(), info.IsDir())}
	if !descendants || !info.IsDir() || prune.Prunes(path, filepath.Base(path)) {
		return es
	}
	out := make(chan []indexer.Entry)
	go func() {
		defer close(out)
		_, _ = indexer.Crawl(context.Background(), path, prune, out) //nolint:errcheck // unreadable parts are just not indexed
	}()
	for batch := range out {
		es = append(es, batch...)
	}
	return es
}
