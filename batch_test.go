package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRecordingKeys(t *testing.T) {
	cases := map[string][]string{
		"https://teams.microsoft.com/l/meetingrecap?driveId=b!a&driveItemId=01X&fileUrl=https%3A%2F%2FContoso-my.sharepoint.com%2Fpersonal%2Fu%2FDocuments%2FRecordings%2Fa%20b.mp4%3Fweb%3D1": {
			"drive:b!a/01X", "file:contoso-my.sharepoint.com/personal/u/Documents/Recordings/a b.mp4"},
		"https://contoso-my.sharepoint.com/personal/u/Documents/Recordings/a%20b.mp4?e=zzz#x": {"file:contoso-my.sharepoint.com/personal/u/Documents/Recordings/a b.mp4"},
		"https://teams.microsoft.com/l/x": {"file:teams.microsoft.com/l/x"},
	}
	for raw, want := range cases {
		if got := recordingKeys(raw); !reflect.DeepEqual(got, want) {
			t.Errorf("recordingKeys(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestRecordingName(t *testing.T) {
	cases := []struct {
		o        options
		page, wt string
	}{
		{options{}, "Weekly sync-20261206_100000-Meeting Recording.mp4", "Weekly sync-20261206_100000-Meeting Recording"},
		{options{title: "EAM Bring Up 12-06"}, "ignored", "EAM Bring Up 12-06"},
		{options{title: "EAM", date: "2026-12-06"}, "", "EAM 2026-12-06"},
		{options{title: "EAM 2026-12-06", date: "2026-12-06"}, "", "EAM 2026-12-06"},
	}
	for _, c := range cases {
		if got := recordingName(&c.o, c.page); got != c.wt {
			t.Errorf("recordingName(%+v, %q) = %q, want %q", c.o, c.page, got, c.wt)
		}
	}
}

// fakeDownload stands in for the browser: it saves a file under the folder the real code would create.
type fakeDownload struct {
	calls []options
	fail  map[string]error // by URL
}

func (f *fakeDownload) run(o *options) error {
	f.calls = append(f.calls, *o)
	if err := f.fail[o.url]; err != nil {
		return err
	}
	parent := o.outDir
	if o.series != "" {
		parent = filepath.Join(parent, o.series)
		os.MkdirAll(parent, 0o755)
	}
	folder, err := newFolder(parent, recordingName(o, "page"))
	if err != nil {
		return err
	}
	o.saved = folder
	return os.WriteFile(filepath.Join(folder, "video.mp4"), []byte("x"), 0o644)
}

func entry(line int, id string, extra ...string) listEntry {
	e := listEntry{Line: line, URL: "https://teams.microsoft.com/l/rec/" + id}
	if len(extra) > 0 {
		e.Title = extra[0]
	}
	if len(extra) > 1 {
		e.Series = extra[1]
	}
	return e
}

func batchOptions(t *testing.T) *options {
	return &options{outDir: t.TempDir(), segments: 4, skipExisting: true}
}

func statuses(rs []batchResult) string {
	var s []string
	for _, r := range rs {
		s = append(s, r.Status)
	}
	return strings.Join(s, ",")
}

func TestRunListContinuesAfterFailureAndSkipsDoneOnRerun(t *testing.T) {
	o := batchOptions(t)
	entries := []listEntry{entry(1, "a", "Week 1"), entry(2, "b", "Week 2"), entry(3, "c", "Week 3")}
	f := &fakeDownload{fail: map[string]error{entries[1].URL: errors.New("boom")}}
	rs := runList(entries, o, f.run, nil)
	if got := statuses(rs); got != "done,failed,done" || rs[1].Error != "boom" || len(f.calls) != 3 {
		t.Fatalf("statuses = %s, %+v, calls=%d", got, rs, len(f.calls))
	}
	if _, err := os.Stat(filepath.Join(o.outDir, "Week 3", "video.mp4")); err != nil {
		t.Fatal("the entry after the failure was not downloaded")
	}

	f2 := &fakeDownload{}
	rs = runList(entries, o, f2.run, nil)
	if got := statuses(rs); got != "skipped,done,skipped" || len(f2.calls) != 1 || f2.calls[0].url != entries[1].URL {
		t.Fatalf("rerun statuses = %s, calls=%d", got, len(f2.calls))
	}
	if rs[0].Folder != filepath.Join(o.outDir, "Week 1") {
		t.Fatalf("skipped folder = %q", rs[0].Folder)
	}

	o.skipExisting = false
	f3 := &fakeDownload{}
	if got := statuses(runList(entries, o, f3.run, nil)); got != "done,done,done" {
		t.Fatalf("with skip-existing off: %s", got)
	}
}

func TestRunListForgetsAFolderThatIsGone(t *testing.T) {
	o := batchOptions(t)
	e := []listEntry{entry(1, "a", "Week 1")}
	runList(e, o, (&fakeDownload{}).run, nil)
	os.RemoveAll(filepath.Join(o.outDir, "Week 1"))
	f := &fakeDownload{}
	if got := statuses(runList(e, o, f.run, nil)); got != "done" || len(f.calls) != 1 {
		t.Fatalf("a deleted folder must be downloaded again: %s", got)
	}
}

func TestRunListDuplicateAndEntryOptions(t *testing.T) {
	o := batchOptions(t)
	entries := []listEntry{entry(1, "a", "T1", "Series A"), entry(2, "a", "T1 again")}
	entries[0].Date = "2026-12-06"
	f := &fakeDownload{}
	rs := runList(entries, o, f.run, nil)
	if got := statuses(rs); got != "done,skipped" || !strings.Contains(rs[1].Error, "line 1") || len(f.calls) != 1 {
		t.Fatalf("%s %+v", got, rs)
	}
	c := f.calls[0]
	if c.title != "T1" || c.series != "Series A" || c.date != "2026-12-06" {
		t.Fatalf("entry options not passed: %+v", c)
	}
	if rs[0].Folder != filepath.Join(o.outDir, "Series A", "T1 2026-12-06") {
		t.Fatalf("folder = %q", rs[0].Folder)
	}
}

func TestRunListStopsWhenTheBrowserIsGone(t *testing.T) {
	o := batchOptions(t)
	entries := []listEntry{entry(1, "a"), entry(2, "b"), entry(3, "c")}
	f := &fakeDownload{}
	gone := false
	dl := func(o *options) error { err := f.run(o); gone = len(f.calls) == 1; return err }
	rs := runList(entries, o, dl, func() bool { return gone })
	if got := statuses(rs); got != "done,not-run,not-run" || len(f.calls) != 1 {
		t.Fatalf("%s calls=%d", got, len(f.calls))
	}
}

func TestFinishBatchWritesResultsAndARerunnableFailedList(t *testing.T) {
	o := batchOptions(t)
	o.segments, o.skipExisting = 2, false
	prefix := filepath.Join(o.outDir, "recaps")
	rs := []batchResult{
		{Line: 5, URL: entry(0, "a").URL, Title: "Week 1", Status: "done", Folder: "x"},
		{Line: 6, URL: entry(0, "b").URL, Title: "Week 2", Date: "2026-12-13", Series: "EAM Bring Up", Status: "failed", Error: "boom"},
		{Line: 7, URL: entry(0, "c").URL, Status: "not-run", Error: "closed"},
	}
	var out bytes.Buffer
	err := finishBatch(o, rs, prefix, &out)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 1 {
		t.Fatalf("a run with failures must exit 1, got %v", err)
	}
	if !strings.Contains(out.String(), "1 done, 0 skipped, 1 failed, 1 not run") || !strings.Contains(out.String(), "-urls-file") {
		t.Fatalf("summary:\n%s", out.String())
	}
	var back []batchResult
	raw, _ := os.ReadFile(prefix + ".results.json")
	if json.Unmarshal(raw, &back) != nil || len(back) != 3 || back[1].Error != "boom" {
		t.Fatalf("results.json: %s", raw)
	}
	text, _ := os.ReadFile(prefix + ".failed.txt")
	lf, issues := parseList(string(text))
	if len(issues) > 0 {
		t.Fatalf("the failed list must be a valid list file: %v\n%s", issues, text)
	}
	want := []listEntry{{Line: 6, URL: rs[1].URL, Title: "Week 2", Date: "2026-12-13", Series: "EAM Bring Up"}, {Line: 7, URL: rs[2].URL}}
	if !reflect.DeepEqual(lf.Entries, want) || lf.Settings["out"] != o.outDir || lf.Settings["segments"] != "2" || lf.Settings["skip-existing"] != "no" {
		t.Fatalf("failed list read back as %+v\n%s", lf, text)
	}

	// A clean rerun exits 0 and removes the stale failed list.
	rs[1].Status, rs[2].Status = "done", "done"
	if err := finishBatch(o, rs, prefix, &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(prefix + ".failed.txt"); !os.IsNotExist(err) {
		t.Fatal("stale failed list kept")
	}
}

func TestLoadListRejectsTheWholeFileAndAppliesSettings(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(text), 0o644)
		return p
	}
	bad := write("bad.txt", "out: a\nout: b\nhttps://teams.microsoft.com/l/ok\nhttp://teams.microsoft.com/l/x\n")
	_, _, err := loadList(&options{urlsFile: bad, explicit: map[string]bool{}}, nil)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != 2 || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), "line 4") || !strings.Contains(err.Error(), "nothing was downloaded") {
		t.Fatalf("bad list: %v", err)
	}

	good := write("recaps.txt", "out: week-files\nsegments: 6\nffmpeg: F\nhttps://teams.microsoft.com/l/rec/a\n")
	o := &options{urlsFile: good, outDir: "/default", segments: 4, skipExisting: true, ffmpeg: "ffmpeg", explicit: map[string]bool{}}
	lf, prefix, err := loadList(o, nil)
	if err != nil || len(lf.Entries) != 1 {
		t.Fatal(err)
	}
	if o.outDir != filepath.Join(dir, "week-files") || o.segments != 6 || o.ffmpeg != "F" || prefix != filepath.Join(dir, "recaps") {
		t.Fatalf("options = %+v prefix=%s", o, prefix)
	}

	o = &options{urlsFile: good, outDir: "/cli", segments: 2, ffmpeg: "ffmpeg", explicit: map[string]bool{"out": true, "segments": true}}
	if _, _, err := loadList(o, nil); err != nil || o.outDir != "/cli" || o.segments != 2 || o.ffmpeg != "F" {
		t.Fatalf("command line must win over the file: %+v %v", o, err)
	}

	empty := write("empty.txt", "# nothing\n")
	if _, _, err := loadList(&options{urlsFile: empty, explicit: map[string]bool{}}, nil); !errors.As(err, &ee) || ee.code != 2 {
		t.Fatalf("an empty list must be an error: %v", err)
	}

	o = &options{urlsFile: "-", outDir: dir, segments: 4, explicit: map[string]bool{}}
	lf, prefix, err = loadList(o, strings.NewReader("https://teams.microsoft.com/l/rec/a title=\"A B\"\n"))
	if err != nil || lf.Entries[0].Title != "A B" || !strings.HasPrefix(prefix, filepath.Join(dir, "recaps-")) {
		t.Fatalf("stdin list: %+v %s %v", lf, prefix, err)
	}
}

func TestCollectPasteTakesAPasteAndDoesNotWaitForASingleURL(t *testing.T) {
	// A paste arrives at once: all lines are taken; one that comes after a pause stays for the next prompt.
	lines := make(chan string)
	go func() { lines <- "u2"; lines <- "u3"; time.Sleep(300 * time.Millisecond); lines <- "late" }()
	if got := collectPaste(lines, "u1", 80*time.Millisecond); got != "u1\nu2\nu3" {
		t.Fatalf("got %q", got)
	}
	if next := <-lines; next != "late" {
		t.Fatalf("the next prompt would read %q", next)
	}
	// A single URL: nothing follows, so it starts after the pause, with no second Enter.
	start := time.Now()
	if got := collectPaste(make(chan string), "only", 50*time.Millisecond); got != "only" || time.Since(start) > time.Second {
		t.Fatalf("got %q after %v", got, time.Since(start))
	}
	// An empty line ends the list at once.
	blank := make(chan string, 3)
	blank <- "u2"
	blank <- ""
	blank <- "after"
	if got := collectPaste(blank, "u1", time.Hour); got != "u1\nu2" {
		t.Fatalf("got %q", got)
	}
}

func TestStartLineReaderTrimsAndEnds(t *testing.T) {
	var got []string
	for line := range startLineReader(strings.NewReader("a\r\n\n  b  \nlast-without-newline")) {
		got = append(got, line)
	}
	if strings.Join(got, "|") != "a||b|last-without-newline" {
		t.Fatalf("got %q", got)
	}
}

func TestSplitURLsSeparatesLinksPastedOnOneLine(t *testing.T) {
	a, b := "https://teams.microsoft.com/l/meetingrecap?x=1&y=2", "https://teams.microsoft.com/l/meetingrecap?x=3"
	if got := splitURLs(a + " " + b + "\t" + b); got != a+"\n"+b+"\n"+b {
		t.Fatalf("got %q", got)
	}
	// Options after a link stay with it; a single link and lines already apart are unchanged.
	if got := splitURLs(a + ` title="A B" date=2026-12-01` + "\n" + b); got != a+` title="A B" date=2026-12-01`+"\n"+b {
		t.Fatalf("got %q", got)
	}
	if got := splitURLs(a); got != a {
		t.Fatalf("got %q", got)
	}
}

func TestWithResumeReopensOnlyAResumableFailure(t *testing.T) {
	stale := resumeError{errors.New("HTTP 401 (progress saved)")}
	calls := 0
	err := withResume(3, func() bool { return false }, func(attempt int) error {
		calls++
		if attempt < 2 {
			return stale
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("a download that recovers on the third try: err=%v calls=%d", err, calls)
	}
	calls = 0
	if err := withResume(3, func() bool { return false }, func(int) error { calls++; return stale }); err == nil || calls != 4 {
		t.Fatalf("it must give up after 3 reopenings: err=%v calls=%d", err, calls)
	}
	calls = 0
	if err := withResume(3, func() bool { return false }, func(int) error { calls++; return errors.New("no transcript found") }); err == nil || calls != 1 {
		t.Fatalf("another error is not retried: calls=%d", calls)
	}
	calls = 0
	if err := withResume(3, func() bool { return true }, func(int) error { calls++; return stale }); err == nil || calls != 1 {
		t.Fatalf("a closed browser is not retried: calls=%d", calls)
	}
}

func TestIsVersionCommand(t *testing.T) {
	for _, in := range []string{"v", "V", "-v", "--version", " version ", "-version"} {
		if !isVersionCommand(in) {
			t.Errorf("%q should ask for the version", in)
		}
	}
	for _, in := range []string{"", "q", "https://teams.microsoft.com/l/x", "vv", "verbose"} {
		if isVersionCommand(in) {
			t.Errorf("%q must not ask for the version", in)
		}
	}
}
