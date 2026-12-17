// The download status line: how far a track is, how many segments are in flight, how fast, and whether it is waiting.
package main

import (
	"fmt"
	"sync/atomic"
	"time"
)

// transferStats is updated by the download loop and read once a second by the status printer.
type transferStats struct {
	kind        string
	total       int // segments after the init segment
	startN      int // segments already on disk when this round began
	started     time.Time
	written     atomic.Int64 // segments written, counting the init segment
	bytes       atomic.Int64 // decrypted bytes written this round
	lastAdvance atomic.Int64 // unix nanoseconds of the last written segment
}

func newTransferStats(kind string, total, startN int) *transferStats {
	s := &transferStats{kind: kind, total: total, startN: startN, started: time.Now()}
	s.written.Store(int64(startN))
	s.lastAdvance.Store(time.Now().UnixNano())
	return s
}

func (s *transferStats) add(plainBytes int, written int) {
	s.bytes.Add(int64(plainBytes))
	s.written.Store(int64(written))
	s.lastAdvance.Store(time.Now().UnixNano())
}

func duration(d time.Duration) string {
	d = d.Round(time.Second)
	if d >= time.Hour {
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
}

// statusLine formats one status: progress, parallelism (in flight / allowed), speed, time left and, when nothing has
// been written for a while, how long it has been waiting.
func statusLine(kind string, done, total, inflight, window int, slowed bool, segRate, byteRate float64, idle time.Duration) string {
	line := fmt.Sprintf("%s %d/%d (%d%%)  in flight %d/%d", kind, done, total, done*100/max(total, 1), inflight, window)
	if slowed {
		line += " (slowed)"
	}
	line += fmt.Sprintf("  %.1f seg/s  %.1f MB/s", segRate, byteRate/(1<<20))
	if remaining := total - done; remaining > 0 && segRate > 0.05 {
		line += "  ETA " + duration(time.Duration(float64(remaining)/segRate*float64(time.Second)))
	}
	if idle >= 5*time.Second {
		line += fmt.Sprintf("  waiting %ds for the next segment", int(idle.Seconds()))
	}
	return line
}

// run prints the status every interval until stop is called; stop prints the final summary of the round.
func (s *transferStats) run(f *fetcher, interval time.Duration) (stop func()) {
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		prevN, prevBytes, prevAt := s.written.Load(), s.bytes.Load(), time.Now()
		segRate, byteRate := 0.0, 0.0
		for {
			select {
			case <-done:
				return
			case now := <-ticker.C:
				n, b := s.written.Load(), s.bytes.Load()
				dt := now.Sub(prevAt).Seconds()
				// Smoothed over a few seconds so one slow tick does not make the numbers jump.
				segRate = 0.6*segRate + 0.4*float64(n-prevN)/dt
				byteRate = 0.6*byteRate + 0.4*float64(b-prevBytes)/dt
				prevN, prevBytes, prevAt = n, b, now
				shown := min(int(n), s.total)
				idle := time.Since(time.Unix(0, s.lastAdvance.Load()))
				fmt.Printf("\r%-110s", statusLine(s.kind, shown, s.total, int(f.inflight.Load()), f.window(), f.slow.Load(), segRate, byteRate, idle))
				if segmentProgress != nil {
					segmentProgress(s.kind, shown, s.total)
				}
			}
		}
	}()
	return func() {
		close(done)
		<-finished
		wrote := int(s.written.Load()) - s.startN
		elapsed := time.Since(s.started)
		fmt.Printf("\r%-110s\n", fmt.Sprintf("%s: %d segments in %s (%.1f seg/s, %.1f MB/s)", s.kind, wrote, duration(elapsed),
			float64(wrote)/max(elapsed.Seconds(), 0.001), float64(s.bytes.Load())/(1<<20)/max(elapsed.Seconds(), 0.001)))
	}
}
