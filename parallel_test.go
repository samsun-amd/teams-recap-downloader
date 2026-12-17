package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// segmentServer serves n encrypted segments; hook may delay or fail a request and runs before the answer.
type segmentServer struct {
	*httptest.Server
	mu        sync.Mutex
	inflight  int
	maxFlight int
	lateMax   int // highest concurrency seen by requests for segments >= lateFrom
	lateFrom  int
	hits      map[int]int
	plain     [][]byte
	key, iv   []byte
}

func newSegmentServer(t *testing.T, n int, hook func(i, hit int) (status int)) *segmentServer {
	s := &segmentServer{hits: map[int]int{}, lateFrom: 1 << 30, key: bytes.Repeat([]byte{7}, 16), iv: bytes.Repeat([]byte{9}, 16)}
	s.plain = append(s.plain, []byte("\x00\x00\x00\x08ftyp"))
	for i := 1; i < n; i++ {
		s.plain = append(s.plain, []byte(fmt.Sprintf("segment-%03d-payload", i)))
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i, _ := strconv.Atoi(r.URL.Query().Get("i"))
		s.mu.Lock()
		s.hits[i]++
		hit := s.hits[i]
		s.inflight++
		s.maxFlight = max(s.maxFlight, s.inflight)
		if i >= s.lateFrom {
			s.lateMax = max(s.lateMax, s.inflight)
		}
		s.mu.Unlock()
		defer func() { s.mu.Lock(); s.inflight--; s.mu.Unlock() }()
		// Later segments answer sooner, so completions arrive out of order.
		time.Sleep(time.Duration((n-i)%6) * time.Millisecond)
		if status := hook(i, hit); status != 0 {
			http.Error(w, `{"code":"throttled"}`, status)
			return
		}
		pad := aes.BlockSize - len(s.plain[i])%aes.BlockSize
		buf := append(append([]byte{}, s.plain[i]...), bytes.Repeat([]byte{byte(pad)}, pad)...)
		block, _ := aes.NewCipher(s.key)
		cipher.NewCBCEncrypter(block, s.iv).CryptBlocks(buf, buf)
		w.Write(buf)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *segmentServer) track() track {
	tr := track{kind: "video"}
	for i := range s.plain {
		tr.urls = append(tr.urls, fmt.Sprintf("%s/seg?i=%d", s.URL, i))
	}
	return tr
}

func (s *segmentServer) fetcher(workers int) *fetcher {
	host, _ := url.Parse(s.URL)
	return &fetcher{ctx: context.Background(), st: &liveState{manifest: &captured{headers: map[string]string{}}},
		client: s.Client(), cookies: map[string]string{host.Host: ""}, workers: workers}
}

func TestParallelDownloadWritesInOrderWithinTheWindow(t *testing.T) {
	retryUnit = time.Microsecond
	defer func() { retryUnit = time.Second }()
	for _, workers := range []int{1, 4} {
		s := newSegmentServer(t, 40, func(int, int) int { return 0 })
		path := filepath.Join(t.TempDir(), "video.mp4")
		if err := downloadTrack(s.fetcher(workers), s.track(), s.key, s.iv, path); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(path)
		if !bytes.Equal(got, bytes.Join(s.plain, nil)) {
			t.Fatalf("workers=%d: the file does not match the segments in order", workers)
		}
		if workers == 1 && s.maxFlight != 1 {
			t.Fatalf("workers=1 ran %d requests at once", s.maxFlight)
		}
		if workers == 4 && (s.maxFlight < 2 || s.maxFlight > 4) {
			t.Fatalf("workers=4 ran up to %d requests at once, want 2..4", s.maxFlight)
		}
	}
}

func TestParallelDownloadResumesFromTheContiguousCheckpoint(t *testing.T) {
	retryUnit = time.Microsecond
	defer func() { retryUnit = time.Second }()
	var mu sync.Mutex
	broken := true
	s := newSegmentServer(t, 30, func(i, _ int) int {
		mu.Lock()
		defer mu.Unlock()
		if broken && i >= 20 {
			return http.StatusUnauthorized
		}
		return 0
	})
	path := filepath.Join(t.TempDir(), "video.mp4")
	f := s.fetcher(4)
	if err := downloadTrack(f, s.track(), s.key, s.iv, path); err == nil || !strings.Contains(err.Error(), "resume") {
		t.Fatalf("want a resumable failure, got %v", err)
	}
	if n, _ := readState(path+".state", 30); n != 20 {
		t.Fatalf("checkpoint = %d, want 20 (segments after the failing one must not count)", n)
	}
	mu.Lock()
	broken = false
	mu.Unlock()
	if err := downloadTrack(s.fetcher(4), s.track(), s.key, s.iv, path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, bytes.Join(s.plain, nil)) {
		t.Fatal("resumed file does not match")
	}
	for i := 0; i < 20; i++ {
		if s.hits[i] != 1 {
			t.Fatalf("segment %d fetched %d times; a written segment must not be fetched again", i, s.hits[i])
		}
	}
	if !f.slow.Load() {
		t.Fatal("a round without progress should slow the fetcher down")
	}
}

func TestTooManyRequestsFallsBackToOneAtATime(t *testing.T) {
	retryUnit = time.Microsecond
	defer func() { retryUnit = time.Second }()
	s := newSegmentServer(t, 40, func(i, hit int) int {
		if i == 10 && hit == 1 {
			return http.StatusTooManyRequests
		}
		return 0
	})
	s.lateFrom = 20
	path := filepath.Join(t.TempDir(), "video.mp4")
	f := s.fetcher(4)
	if err := downloadTrack(f, s.track(), s.key, s.iv, path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, bytes.Join(s.plain, nil)) {
		t.Fatal("file does not match after the throttled segment was retried")
	}
	if !f.slow.Load() || s.lateMax != 1 {
		t.Fatalf("after HTTP 429: slow=%v, concurrency late in the run=%d, want one at a time", f.slow.Load(), s.lateMax)
	}
}
