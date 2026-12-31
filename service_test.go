package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testJob = "0aa8ce94-21a5-4827-b86a-2a36bfa160c4"

func testLink(server string) string {
	q := url.Values{"server": {server}, "job": {testJob}, "token": {strings.Repeat("t", 43)}, "url": {"https://teams.microsoft.com/l/meetingrecap?fileUrl=https%3A%2F%2Fx.sharepoint.com%2Fv"}}
	return "meeting-dl://ingest?" + q.Encode()
}

func TestParseServiceLink(t *testing.T) {
	link, err := parseServiceLink(testLink("https://meet.example:8443/"))
	if err != nil || link.server != "https://meet.example:8443" || link.job != testJob {
		t.Fatalf("valid link: %+v, %v", link, err)
	}
	for name, raw := range map[string]string{
		"scheme":      strings.Replace(testLink("https://meet.example"), "meeting-dl:", "https:", 1),
		"server path": testLink("https://meet.example/evil"),
		"server js":   testLink("javascript:alert(1)"),
		"credentials": testLink("https://user@meet.example"),
		"job":         strings.Replace(testLink("https://meet.example"), testJob, "../../x", 1),
		"token":       strings.Replace(testLink("https://meet.example"), strings.Repeat("t", 43), "short", 1),
		"recording":   strings.Replace(testLink("https://meet.example"), "url=https", "url=http", 1),
	} {
		if _, err := parseServiceLink(raw); err == nil {
			t.Errorf("%s: accepted %s", name, raw)
		}
	}
}

func TestConfirmServerRemembersOnlyYes(t *testing.T) {
	profile := &options{profile: filepath.Join(t.TempDir(), "profile")}
	if confirmServer(profile, "https://a.example", strings.NewReader("n\n")) {
		t.Fatal("no must refuse")
	}
	if !confirmServer(profile, "https://a.example", strings.NewReader("y\n")) {
		t.Fatal("yes must accept")
	}
	if !confirmServer(profile, "https://a.example", strings.NewReader("")) {
		t.Fatal("a trusted server must not ask again")
	}
	if confirmServer(profile, "https://b.example", strings.NewReader("")) {
		t.Fatal("another server must ask")
	}
	launcher := &options{profile: profile.profile, launcher: true}
	if !confirmServer(launcher, "https://b.example", strings.NewReader("")) {
		t.Fatal("the site's own batch file must not ask")
	}
	if confirmServer(profile, "https://b.example", strings.NewReader("")) {
		t.Fatal("a batch file run must not make other links trusted")
	}
}

func TestExpiredLinkHasItsOwnExitCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer server.Close()
	o := &options{profile: filepath.Join(t.TempDir(), "profile"), launcher: true}
	batch := "meeting-dl://batch?" + url.Values{"server": {server.URL}, "batch": {testJob}, "token": {strings.Repeat("t", 43)}}.Encode()
	for _, link := range []string{testLink(server.URL), batch} {
		var ee *exitError
		if err := runServiceLink(link, o); !errors.As(err, &ee) || ee.code != 3 {
			t.Errorf("%s: %v", link[:20], err)
		}
	}
}

func TestUploadSendsVideoTranscriptAndTitle(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Weekly sync.mp4"), []byte("video-bytes"), 0o644)
	os.WriteFile(filepath.Join(dir, "Weekly sync.txt"), []byte("txt"), 0o644)
	os.WriteFile(filepath.Join(dir, "Weekly sync.vtt"), []byte("WEBVTT"), 0o644)
	video, transcript, title, err := savedFiles(dir)
	if err != nil || !strings.HasSuffix(transcript, ".vtt") || title != "Weekly sync" {
		t.Fatalf("savedFiles = %q %q %q %v", video, transcript, title, err)
	}
	got := map[string]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("t", 43) {
			http.Error(w, `{"error":"bad"}`, 401)
			return
		}
		if r.URL.Path == "/api/ingest/"+testJob+"/progress" {
			w.WriteHeader(204)
			return
		}
		title, _ := url.PathUnescape(r.Header.Get("X-Meeting-Title"))
		got["title"], got["started"] = title, r.Header.Get("X-Meeting-Started")
		reader, err := r.MultipartReader()
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		for part, err := reader.NextPart(); err == nil; part, err = reader.NextPart() {
			b, _ := io.ReadAll(part)
			got[part.FormName()] = part.FileName() + "=" + string(b)
		}
		w.WriteHeader(201)
	}))
	defer server.Close()
	link, _ := parseServiceLink(testLink(server.URL))
	c := &serviceClient{link: link, client: &http.Client{Timeout: 5 * time.Second}}
	if err := c.upload(video, transcript, title, "2026-12-21T10:00:00+08:00"); err != nil {
		t.Fatal(err)
	}
	if got["media"] != "Weekly sync.mp4=video-bytes" || got["transcript"] != "Weekly sync.vtt=WEBVTT" || got["title"] != "Weekly sync" || got["started"] != "2026-12-21T10:00:00+08:00" {
		t.Fatalf("server received %v", got)
	}
	if err := c.progress("x", 0, 0); err != nil {
		t.Fatalf("progress with a valid token: %v", err)
	}
	link.token = strings.Repeat("x", 43)
	if err := c.progress("x", 0, 0); err != errLinkExpired {
		t.Fatalf("a rejected token must read as an expired link, got %v", err)
	}
	if err := c.upload(video, transcript, title, "2026-12-21T10:00:00+08:00"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("rejected upload must fail with the status, got %v", err)
	}
}
