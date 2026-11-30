package tui

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/ValeryCherneykin/fndr/internal/filter"
	"github.com/ValeryCherneykin/fndr/internal/indexer"
)

func BenchmarkTypingBurst(b *testing.B) {
	has, err := filter.Parse("has:.go")
	if err != nil {
		b.Fatal(err)
	}
	for _, size := range []int{100_000, 1_000_000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			var ix indexer.Index
			ix.Add(burstEntries(size))
			batch := burstEntries(1024)
			for _, query := range []struct {
				name string
				tags filter.Stack
			}{
				{"fuzzy", nil},
				{"has", filter.Stack{has}},
			} {
				for _, crawl := range []bool{false, true} {
					b.Run(fmt.Sprintf("%s/crawl=%t", query.name, crawl), func(b *testing.B) {
						b.ReportAllocs()
						var views, cancels []time.Duration
						var peak int32
						for b.Loop() {
							m := newModel("/r", "", &ix)
							m.tags = query.tags
							m.Update(tea.WindowSizeMsg{Width: 160, Height: 45})
							if crawl {
								m.local.crawling = true
								m.local.run = m.local.ix.BeginCrawl(m.ctx)
								m.local.stream = &crawlStream{}
							}
							view, canceled, concurrent := typingBurst(b, m, batch)
							if crawl {
								m.local.ix.CancelCrawl()
							}
							views = append(views, view)
							cancels = append(cancels, canceled...)
							peak = max(peak, concurrent)
						}
						reportBurstLatency(b, "view", views)
						reportBurstLatency(b, "cancel", cancels)
						b.ReportMetric(float64(len(cancels)), "cancellations")
						b.ReportMetric(float64(peak), "peak-searches")
					})
				}
			}
		})
	}
}

func burstEntries(size int) []indexer.Entry {
	entries := make([]indexer.Entry, size)
	for i := range entries {
		path := fmt.Sprintf("/r/dev/proj_%d", i/8)
		dir := i%8 == 0
		if !dir {
			path += fmt.Sprintf("/name_%d.go", i%8)
		}
		entries[i] = indexer.NewEntry(path, 0, int64(i), dir)
	}
	return entries
}

func typingBurst(b *testing.B, m *Model, batch []indexer.Entry) (view time.Duration, cancels []time.Duration, peakSearches int32) {
	b.Helper()
	defer m.stop()

	const keys = "proj_123"
	const interval = 4 * time.Millisecond
	type completion struct {
		msg searchMsg
		at  time.Time
	}
	replies := make(chan completion, len(keys))
	cancelAt := make([]time.Time, len(keys)-1)
	var running atomic.Int32
	var peak atomic.Int32
	var failures []error
	var received int
	start := time.Now()

	receive := func(reply completion) {
		received++
		if errors.Is(reply.msg.err, context.Canceled) {
			if i := reply.msg.seq - 1; i >= 0 && i < len(cancelAt) && !cancelAt[i].IsZero() {
				cancels = append(cancels, reply.at.Sub(cancelAt[i]))
			}
		} else if reply.msg.err != nil {
			failures = append(failures, reply.msg.err)
		}
		m.Update(reply.msg)
		_ = m.View()
		if reply.msg.seq == len(keys) && reply.msg.err == nil && m.total > 0 {
			view = time.Since(start.Add(time.Duration(len(keys)-1) * interval))
		}
	}
	for i := range len(keys) {
		at := start.Add(time.Duration(i) * interval)
		if delay := time.Until(at); delay > 0 {
			timer := time.NewTimer(delay)
			for time.Now().Before(at) {
				select {
				case <-timer.C:
				case reply := <-replies:
					receive(reply)
				}
			}
			timer.Stop()
		}
		if i > 0 {
			cancelAt[i-1] = time.Now()
		}
		_, cmd := m.Update(tea.KeyPressMsg{Code: rune(keys[i]), Text: keys[i : i+1]})
		go func() {
			n := running.Add(1)
			for previous := peak.Load(); n > previous && !peak.CompareAndSwap(previous, n); previous = peak.Load() {
			}
			out := cmd()
			msg, ok := out.(searchMsg)
			if !ok {
				msg.err = fmt.Errorf("search command returned %T", out)
			}
			at := time.Now()
			running.Add(-1)
			replies <- completion{msg, at}
		}()
		_ = m.View()
		if m.local.crawling && i%2 == 1 {
			// Replay delivery of a refresh batch. The next read is driven
			// by this schedule, independently of the search replies.
			m.Update(batchMsg{run: m.local.run, entries: batch})
			_ = m.View()
		}
	}
	for received < len(keys) {
		receive(<-replies)
	}
	if view <= 0 || len(failures) > 0 {
		b.Fatalf("burst did not produce the final frame: view=%v, errors=%v", view, failures)
	}
	return view, cancels, peak.Load()
}

func reportBurstLatency(b *testing.B, name string, samples []time.Duration) {
	if len(samples) == 0 {
		return
	}
	slices.Sort(samples)
	for _, percentile := range []int{50, 95} {
		index := (len(samples)*percentile+99)/100 - 1
		unit := fmt.Sprintf("%s-p%d-us", name, percentile)
		b.ReportMetric(float64(samples[index])/float64(time.Microsecond), unit)
	}
}
