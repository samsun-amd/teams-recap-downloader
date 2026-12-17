package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	batchID    = "11111111-2222-4333-8444-555555555555"
	batchToken = "tttttttttttttttttttttttttttttttttttttttt"
)

func jobID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

func TestParseBatchLink(t *testing.T) {
	ok := "meeting-dl://batch?server=https%3A%2F%2Fmeet.example&batch=" + batchID + "&token=" + batchToken
	l, err := parseBatchLink(ok)
	if err != nil || l.server != "https://meet.example" || l.batch != batchID || l.token != batchToken {
		t.Fatalf("%+v %v", l, err)
	}
	for name, raw := range map[string]string{
		"an ingest link":     "meeting-dl://ingest?server=https%3A%2F%2Fm.example&batch=" + batchID + "&token=" + batchToken,
		"a server with path": "meeting-dl://batch?server=https%3A%2F%2Fm.example%2Fx&batch=" + batchID + "&token=" + batchToken,
		"credentials":        "meeting-dl://batch?server=https%3A%2F%2Fu%3Ap%40m.example&batch=" + batchID + "&token=" + batchToken,
		"a bad batch id":     "meeting-dl://batch?server=https%3A%2F%2Fm.example&batch=nope&token=" + batchToken,
		"a short token":      "meeting-dl://batch?server=https%3A%2F%2Fm.example&batch=" + batchID + "&token=short",
		"another scheme":     "https://batch?server=https%3A%2F%2Fm.example&batch=" + batchID + "&token=" + batchToken,
		"no server":          "meeting-dl://batch?batch=" + batchID + "&token=" + batchToken,
	} {
		if _, err := parseBatchLink(raw); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// fakeSite is a meeting-service stand-in for the batch endpoints.
type fakeSite struct {
	*httptest.Server
	mu        sync.Mutex
	manifest  manifest
	gone      map[string]bool // job ids that answer 401 (cancelled or already received)
	rejectUp  map[string]int  // job id -> status for the upload
	progress  map[string][]string
	uploads   []string          // job ids in upload order
	files     map[string]string // job id -> uploaded file names
	badBearer []string
}

func newFakeSite(t *testing.T, jobs []manifestJob) *fakeSite {
	s := &fakeSite{manifest: manifest{MaxUploadMB: 4096, Jobs: jobs}, gone: map[string]bool{}, rejectUp: map[string]int{}, progress: map[string][]string{}, files: map[string]string{}}
	mux := http.NewServeMux()
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Header.Get("Authorization") != "Bearer "+batchToken {
			s.mu.Lock()
			s.badBearer = append(s.badBearer, r.URL.Path)
			s.mu.Unlock()
			http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /api/ingest/batch/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != batchID || !auth(w, r) {
			if r.PathValue("id") != batchID {
				http.Error(w, "no", http.StatusUnauthorized)
			}
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		json.NewEncoder(w).Encode(s.manifest)
	})
	mux.HandleFunc("PUT /api/ingest/{id}/progress", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		id := r.PathValue("id")
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.gone[id] {
			http.Error(w, "gone", http.StatusUnauthorized)
			return
		}
		var body struct{ Message string }
		json.NewDecoder(r.Body).Decode(&body)
		s.progress[id] = append(s.progress[id], body.Message)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /api/ingest/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		id := r.PathValue("id")
		s.mu.Lock()
		status := s.rejectUp[id]
		s.mu.Unlock()
		if status != 0 {
			http.Error(w, `{"error":"too big"}`, status)
			return
		}
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(r.Body, params["boundary"])
		var names []string
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			io.Copy(io.Discard, part)
			names = append(names, part.FormName()+":"+part.FileName())
		}
		s.mu.Lock()
		s.uploads = append(s.uploads, id)
		s.files[id] = strings.Join(names, ",")
		s.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	})
	s.Server = httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

func (s *fakeSite) link() *batchLink {
	return &batchLink{server: s.URL, batch: batchID, token: batchToken}
}

func fakeBrowser(fail map[string]error) func(*options) error {
	return func(o *options) error {
		if err := fail[o.url]; err != nil {
			return err
		}
		name := recordingName(o, "page")
		parent := o.outDir
		if o.series != "" {
			parent = filepath.Join(parent, o.series)
		}
		if err := os.MkdirAll(parent, 0o755); err != nil {
			return err
		}
		folder, err := newFolder(parent, name)
		if err != nil {
			return err
		}
		o.saved = folder
		os.WriteFile(filepath.Join(folder, name+".mp4"), []byte("video-bytes"), 0o644)
		return os.WriteFile(filepath.Join(folder, name+".vtt"), []byte("WEBVTT"), 0o644)
	}
}

func jobsOf(n int) []manifestJob {
	var jobs []manifestJob
	for i := 1; i <= n; i++ {
		jobs = append(jobs, manifestJob{ID: jobID(i), URL: fmt.Sprintf("https://teams.microsoft.com/l/rec/%d", i), Title: fmt.Sprintf("Week %d", i), Date: fmt.Sprintf("2026-12-0%d", i), Series: "Team X"})
	}
	return jobs
}

func TestFetchManifest(t *testing.T) {
	s := newFakeSite(t, jobsOf(2))
	m, err := fetchManifest(s.Client(), s.link())
	if err != nil || len(m.Jobs) != 2 || m.MaxUploadMB != 4096 || m.Jobs[1].Title != "Week 2" || m.Jobs[0].Series != "Team X" {
		t.Fatalf("%+v %v", m, err)
	}
	bad := s.link()
	bad.token = strings.Repeat("x", 40)
	if _, err := fetchManifest(s.Client(), bad); !errors.Is(err, errLinkExpired) {
		t.Fatalf("a wrong token must read as an expired link, got %v", err)
	}
}

func TestDeliverBatchUploadsInOrderAndCleansUp(t *testing.T) {
	s := newFakeSite(t, jobsOf(3))
	work := t.TempDir()
	results := deliverBatch(&s.manifest, s.link(), &options{}, work, s.Client(), fakeBrowser(nil), nil)
	if got := statuses(results); got != "done,done,done" {
		t.Fatalf("%s %+v", got, results)
	}
	if strings.Join(s.uploads, ",") != strings.Join([]string{jobID(1), jobID(2), jobID(3)}, ",") {
		t.Fatalf("upload order %v", s.uploads)
	}
	if got := s.files[jobID(2)]; got != "media:Week 2 2026-12-02.mp4,transcript:Week 2 2026-12-02.vtt" {
		t.Fatalf("uploaded files = %q", got)
	}
	if len(s.badBearer) != 0 {
		t.Fatalf("calls without the batch token: %v", s.badBearer)
	}
	if left, _ := os.ReadDir(work); len(left) != 0 {
		t.Fatalf("local copies left behind: %v", left)
	}
	if p := s.progress[jobID(1)]; len(p) == 0 || !strings.Contains(p[0], "下載器已啟動") {
		t.Fatalf("the site must hear that the downloader started: %v", p)
	}
}

func TestDeliverBatchOneFailureDoesNotStopTheRest(t *testing.T) {
	s := newFakeSite(t, jobsOf(3))
	s.rejectUp[jobID(3)] = http.StatusRequestEntityTooLarge
	work := t.TempDir()
	results := deliverBatch(&s.manifest, s.link(), &options{}, work, s.Client(), fakeBrowser(map[string]error{jobsOf(3)[1].URL: errors.New("no transcript found")}), nil)
	if got := statuses(results); got != "done,failed,failed" {
		t.Fatalf("%s %+v", got, results)
	}
	if !strings.Contains(results[1].Error, "no transcript") || !strings.Contains(results[2].Error, "HTTP 413") || !strings.Contains(results[2].Error, "kept in") {
		t.Fatalf("errors: %+v", results)
	}
	if got := s.progress[jobID(2)]; !strings.Contains(strings.Join(got, "|"), "下載失敗：no transcript") {
		t.Fatalf("the site must be told which recording failed and why: %v", got)
	}
	if strings.Join(s.uploads, ",") != jobID(1) {
		t.Fatalf("uploads %v", s.uploads)
	}
	// A rejected upload keeps its files for the user; the delivered one is gone.
	if _, err := os.Stat(filepath.Join(work, jobID(1))); !os.IsNotExist(err) {
		t.Fatal("the delivered recording's copy must be removed")
	}
	if _, err := os.Stat(filepath.Join(work, jobID(3))); err != nil {
		t.Fatal("a rejected upload's files must be kept")
	}
}

func TestDeliverBatchSkipsWhatTheSiteNoLongerWaitsFor(t *testing.T) {
	s := newFakeSite(t, jobsOf(3))
	s.gone[jobID(2)] = true
	var downloaded []string
	dl := func(o *options) error { downloaded = append(downloaded, o.url); return fakeBrowser(nil)(o) }
	results := deliverBatch(&s.manifest, s.link(), &options{}, t.TempDir(), s.Client(), dl, nil)
	if got := statuses(results); got != "done,skipped,done" {
		t.Fatalf("%s", got)
	}
	if len(downloaded) != 2 {
		t.Fatalf("a recording the site no longer waits for must not be downloaded: %v", downloaded)
	}
}

func TestDeliverBatchRefusesAFileOverTheSiteLimit(t *testing.T) {
	s := newFakeSite(t, jobsOf(1))
	s.manifest.MaxUploadMB = 1
	big := func(o *options) error {
		if err := fakeBrowser(nil)(o); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(o.saved, "Week 1 2026-12-01.mp4"), make([]byte, 2<<20), 0o644)
	}
	results := deliverBatch(&s.manifest, s.link(), &options{}, t.TempDir(), s.Client(), big, nil)
	if results[0].Status != "failed" || !strings.Contains(results[0].Error, "accepts at most 1 MB") || len(s.uploads) != 0 {
		t.Fatalf("%+v uploads=%v", results[0], s.uploads)
	}
}

func TestDeliverBatchStopsWhenTheBrowserIsGone(t *testing.T) {
	s := newFakeSite(t, jobsOf(3))
	gone := false
	dl := func(o *options) error { err := fakeBrowser(nil)(o); gone = true; return err }
	results := deliverBatch(&s.manifest, s.link(), &options{}, t.TempDir(), s.Client(), dl, func() bool { return gone })
	if got := statuses(results); got != "done,not-run,not-run" {
		t.Fatal(got)
	}
}

func TestParseKeep(t *testing.T) {
	for _, ok := range []string{"", "ask", `C:\wistron_a5\EAM`, `d:/recaps`, `C:\`, `\\server\share\recaps`, `C:\會議\EAM 週會`} {
		if got, err := parseKeep(ok); err != nil || got != ok {
			t.Errorf("parseKeep(%q) = %q, %v", ok, got, err)
		}
	}
	long := `C:\` + strings.Repeat("a", 300)
	for name, bad := range map[string]string{"relative": `recaps\EAM`, "dot": `.\x`, "no drive": `\Windows`, "bare UNC": `\\server`,
		"control": "C:\\a\x00b", "newline": "C:\\a\nb", "too long": long, "url": "https://x.example/a", "tilde": `~/recaps`} {
		if _, err := parseKeep(bad); err == nil {
			t.Errorf("%s (%q) was accepted", name, bad)
		}
	}
	// Both link kinds carry it; a bad one refuses the whole link.
	single := "meeting-dl://ingest?server=https%3A%2F%2Fm.example&job=" + jobID(1) + "&token=" + batchToken + "&url=https%3A%2F%2Fteams.microsoft.com%2Fl%2Fx&keep="
	if l, err := parseServiceLink(single + url.QueryEscape(`C:\keep`)); err != nil || l.keep != `C:\keep` {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := parseServiceLink(single + "relative"); err == nil {
		t.Fatal("a relative keep folder must refuse the link")
	}
	batch := "meeting-dl://batch?server=https%3A%2F%2Fm.example&batch=" + batchID + "&token=" + batchToken + "&keep="
	if l, err := parseBatchLink(batch + "ask"); err != nil || l.keep != "ask" {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := parseBatchLink(batch + "rel%2Fpath"); err == nil {
		t.Fatal("a relative keep folder must refuse the link")
	}
}

func TestResolveKeepAsksOnlyForAsk(t *testing.T) {
	asked := 0
	pickKeepFolder = func() (string, error) { asked++; return `C:\picked`, nil }
	defer func() { pickKeepFolder = pickFolder }()
	for keep, want := range map[string]string{"": "", `C:\fixed`: `C:\fixed`, "ask": `C:\picked`} {
		if got, err := resolveKeep(keep); err != nil || got != want {
			t.Errorf("resolveKeep(%q) = %q, %v", keep, got, err)
		}
	}
	if asked != 1 {
		t.Fatalf("the dialog opened %d times", asked)
	}
	pickKeepFolder = func() (string, error) { return "", errors.New("no folder selected") }
	if _, err := resolveKeep("ask"); err == nil {
		t.Fatal("a cancelled dialog must stop the run, not fall back to deleting")
	}
}

func TestDeliverBatchKeepsACopyUnderTheChosenFolder(t *testing.T) {
	s := newFakeSite(t, jobsOf(2))
	keep := t.TempDir()
	results := deliverBatch(&s.manifest, s.link(), &options{keepCopy: true}, keep, s.Client(), fakeBrowser(nil), nil)
	if got := statuses(results); got != "done,done" {
		t.Fatalf("%s %+v", got, results)
	}
	// Uploaded, and the files stay as <folder>\<series>\<name>\ (no per-job folder, nothing deleted).
	for _, name := range []string{"Week 1 2026-12-01", "Week 2 2026-12-02"} {
		for _, ext := range []string{".mp4", ".vtt"} {
			if _, err := os.Stat(filepath.Join(keep, "Team X", name, name+ext)); err != nil {
				t.Errorf("kept copy missing: %v", err)
			}
		}
	}
	if len(s.uploads) != 2 {
		t.Fatalf("uploads %v", s.uploads)
	}
	if _, err := os.Stat(filepath.Join(keep, jobID(1))); !os.IsNotExist(err) {
		t.Fatal("a kept copy must not sit in a per-job folder")
	}
}
