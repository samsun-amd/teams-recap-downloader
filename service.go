// meeting-service integration. A meeting-service web page opens
//
//	meeting-dl://ingest?server=<origin>&job=<id>&token=<one-time token>&url=<recording link>
//
// through the protocol this tool registers for the current user. The tool asks once whether to trust that
// server, downloads the recording with the user's own Edge sign-in (as in interactive use), uploads the video and
// transcript to that job, and deletes its local copy after a successful upload.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

const protocolScheme = "meeting-dl"

var jobIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type serviceLink struct {
	server, job, token, recording string
}

// parseServiceLink validates a meeting-dl:// link. The server must be a bare http(s) origin.
func parseServiceLink(raw string) (*serviceLink, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != protocolScheme || u.Host != "ingest" {
		return nil, errors.New("not a meeting-dl://ingest link")
	}
	q := u.Query()
	server, err := serverOrigin(q.Get("server"))
	if err != nil {
		return nil, err
	}
	link := &serviceLink{server: server, job: q.Get("job"), token: q.Get("token"), recording: q.Get("url")}
	if !jobIDRE.MatchString(link.job) || len(link.token) < 32 {
		return nil, errors.New("the link has no valid job")
	}
	if _, err := normalizeURL(link.recording); err != nil {
		return nil, fmt.Errorf("the link has no valid recording URL: %w", err)
	}
	return link, nil
}

// serverOrigin accepts only a bare http(s) origin (no path, query or credentials) and returns it as scheme://host.
func serverOrigin(raw string) (string, error) {
	s, err := url.Parse(raw)
	if err != nil || (s.Scheme != "https" && s.Scheme != "http") || s.Host == "" || strings.Trim(s.Path, "/") != "" || s.RawQuery != "" || s.User != nil {
		return "", errors.New("the link has no valid server")
	}
	return s.Scheme + "://" + s.Host, nil
}

func trustedServersFile(profile string) string {
	return filepath.Join(filepath.Dir(profile), "trusted-servers.txt")
}

func isTrusted(profile, server string) bool {
	b, err := os.ReadFile(trustedServersFile(profile))
	return err == nil && slices.Contains(strings.Fields(string(b)), server)
}

func trust(profile, server string) error {
	path := trustedServersFile(profile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintln(f, server)
	return err
}

// confirmServer asks once per server: a link from anywhere could otherwise send a recording to any site.
func confirmServer(o *options, server string, in io.Reader) bool {
	// The batch file came from that very site, and the user started it.
	if o.launcher || isTrusted(o.profile, server) {
		return true
	}
	fmt.Printf("\nThis link asks to upload the recording to:\n\n    %s\n\nContinue only if this is your team's meeting site. Upload there? [y/N] ", server)
	line, _ := bufio.NewReader(in).ReadString('\n')
	if !strings.EqualFold(strings.TrimSpace(line), "y") {
		return false
	}
	if err := trust(o.profile, server); err != nil {
		fmt.Println("WARN: could not remember this server:", err)
	}
	return true
}

type serviceClient struct {
	link   *serviceLink
	client *http.Client
}

// Exit code 3 lets the batch file tell "get a new file" from "run it again".
var errLinkExpired error = &exitError{3, "this link is no longer valid (the page issued a newer one, the recording was already received, or the job was cancelled); use the newest one from the page"}

// progress reports a short status line to the web page. Callers may ignore the error except for the first call,
// which proves the link still works before anything is downloaded.
func (c *serviceClient) progress(message string, done, total int64) error {
	body, _ := json.Marshal(map[string]any{"message": message, "done": done, "total": total})
	req, err := http.NewRequest(http.MethodPut, c.link.server+"/api/ingest/"+c.link.job+"/progress", strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.link.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach %s: %w", c.link.server, err)
	}
	res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return errLinkExpired
	}
	if res.StatusCode >= 300 {
		return fmt.Errorf("the meeting site answered HTTP %d", res.StatusCode)
	}
	return nil
}

type countingReader struct {
	r io.Reader
	n atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// upload streams the video (and transcript, if any) as multipart form fields "media" and "transcript".
func (c *serviceClient) upload(video, transcript, title, started string) error {
	stat, err := os.Stat(video)
	if err != nil {
		return err
	}
	file, err := os.Open(video)
	if err != nil {
		return err
	}
	defer file.Close()
	counter := &countingReader{r: file}
	reader, writer := io.Pipe()
	form := multipart.NewWriter(writer)
	go func() {
		err := func() error {
			part, err := form.CreateFormFile("media", filepath.Base(video))
			if err != nil {
				return err
			}
			if _, err := io.Copy(part, counter); err != nil {
				return err
			}
			if transcript != "" {
				b, err := os.ReadFile(transcript)
				if err != nil {
					return err
				}
				part, err := form.CreateFormFile("transcript", filepath.Base(transcript))
				if err != nil {
					return err
				}
				if _, err := part.Write(b); err != nil {
					return err
				}
			}
			return form.Close()
		}()
		writer.CloseWithError(err)
	}()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				done := counter.n.Load()
				fmt.Printf("\rUploading %d%%", done*100/max(stat.Size(), 1))
				c.progress("上傳到會議網站", done, stat.Size())
			}
		}
	}()
	req, err := http.NewRequest(http.MethodPost, c.link.server+"/api/ingest/"+c.link.job, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.link.token)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("X-Meeting-Title", url.PathEscape(title))
	if started != "" {
		req.Header.Set("X-Meeting-Started", started)
	}
	res, err := (&http.Client{}).Do(req) // no timeout: a long recording takes a while to upload
	if err != nil {
		return fmt.Errorf("upload failed: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var body struct{ Error string }
		json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&body)
		return fmt.Errorf("upload rejected (HTTP %d): %s", res.StatusCode, body.Error)
	}
	fmt.Println("\rUploaded 100%")
	return nil
}

// savedFiles finds the video and the preferred transcript (VTT, else TXT) that run() wrote into folder.
func savedFiles(folder string) (video, transcript, title string, err error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return "", "", "", err
	}
	for _, e := range entries {
		path := filepath.Join(folder, e.Name())
		switch strings.ToLower(filepath.Ext(e.Name())) {
		case ".mp4":
			video, title = path, strings.TrimSuffix(e.Name(), filepath.Ext(e.Name()))
		case ".vtt":
			transcript = path
		case ".txt":
			if transcript == "" {
				transcript = path
			}
		}
	}
	if video == "" {
		return "", "", "", errors.New("the download produced no video")
	}
	return video, transcript, title, nil
}

// runServiceLink handles one meeting-dl:// link end to end. The console stays open until Enter so the user can
// read the result (the protocol handler opens a fresh console window); the batch file has its own closing message.
func runServiceLink(raw string, base *options) error {
	if !base.launcher {
		defer func() {
			fmt.Print("\nPress Enter to close this window.")
			bufio.NewReader(os.Stdin).ReadString('\n')
		}()
	}
	if u, err := url.Parse(raw); err == nil && u.Host == "batch" {
		return runBatchLink(raw, base)
	}
	link, err := parseServiceLink(raw)
	if err != nil {
		return err
	}
	if !confirmServer(base, link.server, os.Stdin) {
		return errors.New("cancelled; nothing was downloaded")
	}
	c := &serviceClient{link: link, client: &http.Client{Timeout: 30 * time.Second}}
	o := *base
	o.url = link.recording
	o.interactive = false
	o.outDir = filepath.Join(filepath.Dir(base.profile), "service", link.job)
	if err := c.progress("下載器已啟動，等待 Edge 播放錄影", 0, 0); err != nil {
		return err
	}
	last := time.Time{}
	segmentProgress = func(kind string, done, total int) {
		if time.Since(last) > 5*time.Second || done == total {
			last = time.Now()
			c.progress("從 Teams 下載"+map[string]string{"video": "影像", "audio": "聲音"}[kind], int64(done), int64(total))
		}
	}
	defer func() { segmentProgress = nil }()
	if err := run(&o); err != nil {
		c.progress("下載失敗："+err.Error(), 0, 0)
		return err
	}
	video, transcript, title, err := savedFiles(o.saved)
	if err != nil {
		c.progress("下載失敗："+err.Error(), 0, 0)
		return err
	}
	if err := c.upload(video, transcript, title, o.started); err != nil {
		c.progress("上傳失敗："+err.Error(), 0, 0)
		return fmt.Errorf("%w (the files are kept in %s)", err, o.saved)
	}
	// The site now holds the recording; the local copy contains meeting content and is not needed.
	os.RemoveAll(o.outDir)
	fmt.Println("Done. The meeting site is processing the recording.")
	return nil
}

// registerProtocol makes meeting-dl:// links open this executable for the current user (no admin rights).
func registerProtocol() error {
	if runtime.GOOS != "windows" {
		return errors.New("protocol registration is only supported on Windows")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	key := `HKCU\Software\Classes\` + protocolScheme
	for _, args := range [][]string{
		{"add", key, "/ve", "/d", "URL:Meeting recording downloader", "/f"},
		{"add", key, "/v", "URL Protocol", "/d", "", "/f"},
		{"add", key + `\shell\open\command`, "/ve", "/d", fmt.Sprintf(`"%s" "%%1"`, exe), "/f"},
	} {
		if out, err := exec.Command("reg.exe", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("reg %s: %v: %s", strings.Join(args[:2], " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
