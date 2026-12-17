package main

import (
	"strings"
	"testing"
	"time"
)

func TestStatusLineShowsParallelismSpeedAndWaiting(t *testing.T) {
	line := statusLine("video", 1200, 2400, 4, 4, false, 12.5, 8<<20, 0)
	for _, want := range []string{"video 1200/2400 (50%)", "in flight 4/4", "12.5 seg/s", "8.0 MB/s", "ETA 1m36s"} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in %q", want, line)
		}
	}
	if strings.Contains(line, "slowed") || strings.Contains(line, "waiting") {
		t.Errorf("a healthy line must not warn: %q", line)
	}
	slow := statusLine("audio", 10, 2400, 1, 1, true, 1.0, 1<<20, 12*time.Second)
	for _, want := range []string{"in flight 1/1 (slowed)", "waiting 12s for the next segment"} {
		if !strings.Contains(slow, want) {
			t.Errorf("missing %q in %q", want, slow)
		}
	}
	if strings.Contains(statusLine("video", 2400, 2400, 0, 4, false, 5, 1, 0), "ETA") {
		t.Error("nothing is left, so there is no ETA")
	}
	if got := duration(3725 * time.Second); got != "1h02m" {
		t.Errorf("duration = %q", got)
	}
}
