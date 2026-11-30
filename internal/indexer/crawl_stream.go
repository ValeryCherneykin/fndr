package indexer

import "context"

// CrawlRequest describes a background crawl. A non-nil Seed refreshes an
// earlier crawl. Set SortSeed when Seed is a snapshot in crawl order.
// Seed must remain read-only while the request runs.
type CrawlRequest struct {
	Root     string
	Prune    *Prune
	Seed     []Entry
	SortSeed bool
}

// CrawlResult reports the final stats and error of a background crawl.
type CrawlResult struct {
	Stats Stats
	Err   error
}

// CrawlRun identifies one crawl owned by an Index, even before its worker
// starts. A replaced or canceled run cannot publish batches to that index.
type CrawlRun struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// Start runs req using this crawl's cancellation context.
func (r *CrawlRun) Start(req CrawlRequest) (batches <-chan []Entry, done <-chan CrawlResult) {
	return req.Start(r.ctx)
}

// Start runs the crawl and returns its batches and one final result. The
// receiver must drain batches or cancel ctx to release a blocked worker.
// After all batches are sent, the worker closes batches and sends the
// result even if the caller stopped reading.
func (r CrawlRequest) Start(ctx context.Context) (batches <-chan []Entry, done <-chan CrawlResult) {
	out := make(chan []Entry, 4)
	finished := make(chan CrawlResult, 1)
	go func() {
		var result CrawlResult
		if result.Err = ctx.Err(); result.Err == nil {
			seed := r.Seed
			if r.SortSeed {
				seed = SortedByPath(seed)
			}
			if seed == nil {
				result.Stats, result.Err = Crawl(ctx, r.Root, r.Prune, out)
			} else {
				result.Stats, result.Err = Refresh(ctx, r.Root, r.Prune, seed, out)
			}
		}
		close(out)
		finished <- result
		close(finished)
	}()
	return out, finished
}
