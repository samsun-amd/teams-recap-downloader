// meeting-dl://batch?server=<origin>&batch=<id>&token=<batch token>: the recordings of one meeting-service batch.
// The tool asks the site what is still waiting, downloads each recording with the user's own Edge sign-in, uploads it to its job and
// deletes the local copy. A recording that fails is reported on the site and the run goes on; running the same link again does
// the ones that are still waiting.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

type batchLink struct{ server, batch, token, keep string }

func parseBatchLink(raw string) (*batchLink, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != protocolScheme || u.Host != "batch" {
		return nil, errors.New("not a meeting-dl://batch link")
	}
	q := u.Query()
	server, err := serverOrigin(q.Get("server"))
	if err != nil {
		return nil, err
	}
	keep, err := parseKeep(q.Get("keep"))
	if err != nil {
		return nil, err
	}
	l := &batchLink{server: server, batch: q.Get("batch"), token: q.Get("token"), keep: keep}
	if !jobIDRE.MatchString(l.batch) || len(l.token) < 32 {
		return nil, errors.New("the link has no valid batch")
	}
	return l, nil
}

type manifestJob struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Title  string `json:"title"`
	Date   string `json:"date"`
	Series string `json:"series"`
}

type manifest struct {
	MaxUploadMB int64         `json:"max_upload_mb"`
	Jobs        []manifestJob `json:"jobs"`
}

// fetchManifest asks the site which recordings of the batch still wait for their files.
func fetchManifest(client *http.Client, l *batchLink) (*manifest, error) {
	req, err := http.NewRequest(http.MethodGet, l.server+"/api/ingest/batch/"+l.batch, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+l.token)
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach %s: %w", l.server, err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusUnauthorized {
		return nil, errLinkExpired
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the meeting site answered HTTP %d", res.StatusCode)
	}
	var m manifest
	if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
		return nil, fmt.Errorf("unreadable answer from the meeting site: %w", err)
	}
	return &m, nil
}

// deliverBatch downloads and uploads the manifest's recordings one after another. download is the browser step (it saves into
// o.outDir and sets o.saved); stopped reports that the browser is gone, which ends the run.
func deliverBatch(m *manifest, l *batchLink, base *options, work string, client *http.Client, download func(*options) error, stopped func() bool) []batchResult {
	var results []batchResult
	for i, j := range m.Jobs {
		r := batchResult{Line: i + 1, URL: j.URL, Title: j.Title, Date: j.Date, Series: j.Series}
		fmt.Printf("\n[%d/%d] %s\n", i+1, len(m.Jobs), redact(j.URL))
		c := &serviceClient{link: &serviceLink{server: l.server, job: j.ID, token: l.token}, client: client}
		switch {
		case stopped != nil && stopped():
			r.Status, r.Error = "not-run", "the browser was closed before this recording"
		default:
			// A kept copy goes straight under the chosen folder (as <series>\<name>); a temporary one is per job and removed after the upload.
			dir := filepath.Join(work, j.ID)
			if base.keepCopy {
				dir = work
			}
			switch err := deliverOne(c, j, m.MaxUploadMB, base, dir, download); {
			case err == nil:
				r.Status = "done"
			case errors.Is(err, errLinkExpired):
				r.Status, r.Error = "skipped", "the site no longer waits for this recording (stopped, or already received)"
			default:
				r.Status, r.Error = "failed", err.Error()
				c.progress("下載失敗："+err.Error(), 0, 0)
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
			}
		}
		results = append(results, r)
	}
	return results
}

func deliverOne(c *serviceClient, j manifestJob, maxUploadMB int64, base *options, dir string, download func(*options) error) error {
	// The first call proves the recording is still waiting before any download starts.
	if err := c.progress("下載器已啟動，等待 Edge 播放錄影", 0, 0); err != nil {
		return err
	}
	o := *base
	o.url, o.title, o.date, o.series, o.outDir, o.saved = j.URL, j.Title, j.Date, j.Series, dir, ""
	last := time.Time{}
	segmentProgress = func(kind string, done, total int) {
		if time.Since(last) > 5*time.Second || done == total {
			last = time.Now()
			c.progress("從 Teams 下載"+map[string]string{"video": "影像", "audio": "聲音"}[kind], int64(done), int64(total))
		}
	}
	defer func() { segmentProgress = nil }()
	if err := download(&o); err != nil {
		return err
	}
	video, transcript, title, err := savedFiles(o.saved)
	if err != nil {
		return err
	}
	if st, err := os.Stat(video); err == nil && maxUploadMB > 0 && st.Size() > maxUploadMB<<20 {
		return fmt.Errorf("the recording is %d MB but the site accepts at most %d MB (the file is kept in %s)", st.Size()>>20, maxUploadMB, o.saved)
	}
	if err := c.upload(video, transcript, title); err != nil {
		return fmt.Errorf("%w (the files are kept in %s)", err, o.saved)
	}
	if base.keepCopy {
		fmt.Println("Copy kept in", o.saved)
		return nil
	}
	// The site holds the recording now; the local copy contains meeting content and is not needed.
	os.RemoveAll(dir)
	return nil
}

// runBatchLink handles one meeting-dl://batch link end to end (runServiceLink keeps the console open afterwards).
func runBatchLink(raw string, base *options) error {
	l, err := parseBatchLink(raw)
	if err != nil {
		return err
	}
	if !confirmServer(base.profile, l.server, os.Stdin) {
		return errors.New("cancelled; nothing was downloaded")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	m, err := fetchManifest(client, l)
	if err != nil {
		return err
	}
	if len(m.Jobs) == 0 {
		fmt.Println("Nothing is waiting in this batch: every recording has been received, or the batch was stopped.")
		return nil
	}
	fmt.Printf("%d recording(s) are waiting. Keep this window and the PC awake until it says Finished; running the same command again continues where it stopped.\n", len(m.Jobs))
	work := filepath.Join(filepath.Dir(base.profile), "service", "batch-"+l.batch)
	o := *base
	if kept, err := resolveKeep(l.keep); err != nil {
		return err
	} else if kept != "" {
		work, o.keepCopy = kept, true
		fmt.Println("Copies of the recordings will be kept in:", kept)
	}
	o.interactive, o.outDir = false, work
	s, err := openSession(&o)
	if err != nil {
		return err
	}
	defer s.close()
	results := deliverBatch(m, l, &o, work, client, s.download, func() bool { return s.ctx.Err() != nil })
	printSummary(results, os.Stdout)
	for _, r := range results {
		if r.Status == "failed" || r.Status == "not-run" {
			return &exitError{1, "some recordings did not finish; run the same command again to retry them"}
		}
	}
	return nil
}
