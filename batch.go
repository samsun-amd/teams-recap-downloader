// Several recordings in one run: a list of entries is downloaded one after another through one Edge session.
// A failed recording never stops the rest; the run ends with results.json and a failed list that can be run again.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const doneIndexName = ".teams-recap-done.json"

// exitError carries a process exit code: 1 when some recordings failed, 2 when the list itself is invalid, 3 when a meeting site link expired.
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

type batchResult struct {
	Line   int    `json:"line"`
	URL    string `json:"url"`
	Title  string `json:"title,omitempty"`
	Date   string `json:"date,omitempty"`
	Series string `json:"series,omitempty"`
	Folder string `json:"folder,omitempty"`
	Status string `json:"status"` // done, skipped, failed, not-run
	Error  string `json:"error,omitempty"`
}

// recordingKeys identifies the recording behind a link whichever form it comes in; meeting-service uses the same keys.
func recordingKeys(raw string) []string {
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	var keys []string
	q := u.Query()
	if drive, item := q.Get("driveId"), q.Get("driveItemId"); drive != "" && item != "" {
		keys = append(keys, "drive:"+drive+"/"+item)
	}
	target := q.Get("fileUrl")
	if target == "" {
		target = raw
	}
	if t, err := url.Parse(target); err == nil && t.Host != "" {
		keys = append(keys, "file:"+strings.ToLower(t.Hostname())+t.Path)
	}
	return keys
}

// The done index maps a recording key to the folder it was saved in, relative to the output directory.
func loadDone(out string) map[string]string {
	done := map[string]string{}
	if raw, err := os.ReadFile(filepath.Join(out, doneIndexName)); err == nil {
		json.Unmarshal(raw, &done)
	}
	return done
}

func saveDone(out string, done map[string]string) error {
	raw, err := json.MarshalIndent(done, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(out, doneIndexName)
	if err := os.WriteFile(path+".tmp", raw, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// savedFolder reports where a recording was already saved, if that folder still holds files.
func savedFolder(out string, done map[string]string, keys []string) (string, bool) {
	for _, k := range keys {
		if rel, ok := done[k]; ok {
			dir := filepath.Join(out, rel)
			if files, err := os.ReadDir(dir); err == nil && len(files) > 0 {
				return dir, true
			}
		}
	}
	return "", false
}

// runList downloads entries in order. stopped reports that the browser is gone (closed or interrupted), which
// ends the run; the entries not reached are marked not-run so they land in the failed list.
func runList(entries []listEntry, base *options, download func(*options) error, stopped func() bool) []batchResult {
	var results []batchResult
	useIndex := base.skipExisting && !base.transcriptOnly && !base.noTranscript
	done := loadDone(base.outDir)
	firstLine := map[string]int{} // recording key -> line of the first entry for it
	for i, e := range entries {
		r := batchResult{Line: e.Line, URL: e.URL, Title: e.Title, Date: e.Date, Series: e.Series}
		fmt.Printf("\n[%d/%d] line %d: %s\n", i+1, len(entries), e.Line, redact(e.URL))
		keys := recordingKeys(e.URL)
		dupOf := 0
		for _, k := range keys {
			if l, ok := firstLine[k]; ok {
				dupOf = l
			}
		}
		switch {
		case stopped != nil && stopped():
			r.Status, r.Error = "not-run", "the browser was closed before this recording"
		case dupOf != 0:
			r.Status, r.Error = "skipped", fmt.Sprintf("same recording as line %d", dupOf)
		default:
			folder, saved := "", false
			if useIndex {
				folder, saved = savedFolder(base.outDir, done, keys)
			}
			if saved {
				r.Status, r.Folder = "skipped", folder
				fmt.Println("Already downloaded:", folder)
				break
			}
			o := *base
			o.url, o.title, o.date, o.series, o.saved = e.URL, e.Title, e.Date, e.Series, ""
			if err := download(&o); err != nil {
				r.Status, r.Error = "failed", err.Error()
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				break
			}
			r.Status, r.Folder = "done", o.saved
			if useIndex && o.saved != "" {
				if rel, err := filepath.Rel(base.outDir, o.saved); err == nil {
					for _, k := range keys {
						done[k] = rel
					}
					if err := saveDone(base.outDir, done); err != nil {
						fmt.Fprintf(os.Stderr, "WARN: could not update %s: %v\n", doneIndexName, err)
					}
				}
			}
		}
		for _, k := range keys {
			if _, ok := firstLine[k]; !ok {
				firstLine[k] = e.Line
			}
		}
		results = append(results, r)
	}
	return results
}

// formatEntry writes an entry in the list file format (values with a double quote cannot be quoted, so it becomes a single quote).
func formatEntry(e listEntry) string {
	line := e.URL
	add := func(key, value string) {
		if value != "" {
			line += " " + key + `="` + strings.ReplaceAll(value, `"`, "'") + `"`
		}
	}
	add("title", e.Title)
	add("date", e.Date)
	add("series", e.Series)
	return line
}

func writeResults(path string, results []batchResult) error {
	raw, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// writeFailedList writes the entries that did not finish as a list file with the settings that were in effect, so
// running it again continues where this run stopped. With nothing to retry it removes a stale file.
func writeFailedList(path string, o *options, results []batchResult) (int, error) {
	var b strings.Builder
	n := 0
	for _, r := range results {
		if r.Status == "failed" || r.Status == "not-run" {
			if n == 0 {
				fmt.Fprintf(&b, "# Recordings that did not finish. Run again: teams-recap-dl.exe -urls-file %s\n", filepath.Base(path))
				fmt.Fprintf(&b, "out: %s\nsegments: %d\nskip-existing: %s\n\n", o.outDir, o.segments, map[bool]string{true: "yes", false: "no"}[o.skipExisting])
			}
			fmt.Fprintln(&b, formatEntry(listEntry{URL: r.URL, Title: r.Title, Date: r.Date, Series: r.Series}))
			n++
		}
	}
	if n == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return 0, err
		}
		return 0, nil
	}
	return n, os.WriteFile(path, []byte(b.String()), 0o644)
}

func printSummary(results []batchResult, out io.Writer) {
	count := map[string]int{}
	for _, r := range results {
		count[r.Status]++
	}
	fmt.Fprintf(out, "\nFinished: %d done, %d skipped, %d failed, %d not run\n", count["done"], count["skipped"], count["failed"], count["not-run"])
	for _, r := range results {
		if r.Status == "failed" || r.Status == "not-run" {
			fmt.Fprintf(out, "  line %d: %s: %s\n", r.Line, r.Status, r.Error)
		}
	}
}

// finishBatch prints the summary, writes <prefix>.results.json and <prefix>.failed.txt and returns the exit status.
func finishBatch(o *options, results []batchResult, prefix string, out io.Writer) error {
	printSummary(results, out)
	if err := writeResults(prefix+".results.json", results); err != nil {
		fmt.Fprintf(out, "WARN: could not write the results file: %v\n", err)
	} else {
		fmt.Fprintln(out, "Results:", prefix+".results.json")
	}
	failed := prefix + ".failed.txt"
	n, err := writeFailedList(failed, o, results)
	if err != nil {
		fmt.Fprintf(out, "WARN: could not write the failed list: %v\n", err)
	}
	if n > 0 {
		fmt.Fprintf(out, "To retry the %d that did not finish: teams-recap-dl.exe -urls-file %s\n", n, failed)
		return &exitError{1, fmt.Sprintf("%d of %d recordings did not finish", n, len(results))}
	}
	return nil
}

// loadList reads the list from -urls-file (a path or - for standard input) or builds one from the URLs on the
// command line, validating everything before anything runs. It returns the file prefix for the result files.
func loadList(o *options, stdin io.Reader) (*listFile, string, error) {
	var text, prefix, baseDir string
	switch {
	case o.urlsFile == "-":
		raw, err := io.ReadAll(stdin)
		if err != nil {
			return nil, "", err
		}
		text = string(raw)
	case o.urlsFile != "":
		raw, err := os.ReadFile(o.urlsFile)
		if err != nil {
			return nil, "", err
		}
		text = string(raw)
		abs, _ := filepath.Abs(o.urlsFile)
		baseDir = filepath.Dir(abs)
		prefix = strings.TrimSuffix(abs, filepath.Ext(abs))
	default:
		text = strings.Join(o.urls, "\n")
	}
	lf, issues := parseList(text)
	if len(issues) > 0 {
		name := o.urlsFile
		if name == "" || name == "-" {
			name = "the URLs"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d problem(s) in %s; nothing was downloaded:", len(issues), name)
		for _, i := range issues {
			fmt.Fprintf(&b, "\n  %s", i)
		}
		return nil, "", &exitError{2, b.String()}
	}
	if len(lf.Entries) == 0 {
		return nil, "", &exitError{2, "the list has no recording URLs"}
	}
	applySettings(o, lf.Settings, baseDir)
	if prefix == "" {
		prefix = filepath.Join(o.outDir, "recaps-"+time.Now().Format("20060102-150405"))
	}
	return lf, prefix, nil
}

// applySettings gives list file settings to the options, except where the command line already decided.
// A relative out is relative to the list file's folder.
func applySettings(o *options, settings map[string]string, baseDir string) {
	for name, value := range settings {
		if o.explicit[name] {
			continue
		}
		switch name {
		case "out":
			if !filepath.IsAbs(value) && baseDir != "" {
				value = filepath.Join(baseDir, value)
			}
			o.outDir = value
		case "segments":
			fmt.Sscan(value, &o.segments)
		case "skip-existing":
			o.skipExisting = value == "yes"
		case "ffmpeg":
			o.ffmpeg = value
		case "browser":
			o.browser = value
		}
	}
}

// runBatch downloads a validated list in one browser session.
func runBatch(o *options, lf *listFile, prefix string) error {
	s, err := openSession(o)
	if err != nil {
		return err
	}
	defer s.close()
	results := runList(lf.Entries, o, s.download, func() bool { return s.ctx.Err() != nil })
	return finishBatch(o, results, prefix, os.Stdout)
}

// pasteWait is how long the prompt waits for more lines after the first: a paste arrives all at once, typing does not.
const pasteWait = 400 * time.Millisecond

// startLineReader reads lines in the background so a prompt can wait for them with a timeout; the channel closes at the end of input.
func startLineReader(r io.Reader) <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		in := bufio.NewReader(r)
		for {
			line, err := in.ReadString('\n')
			if strings.TrimSpace(line) != "" || err == nil {
				lines <- strings.TrimSpace(line)
			}
			if err != nil {
				return
			}
		}
	}()
	return lines
}

// collectPaste gathers the lines that follow `first` right away (a pasted list). An empty line or a pause longer than wait ends it,
// so a single pasted URL starts as soon as the pause passes, without a second Enter.
func collectPaste(lines <-chan string, first string, wait time.Duration) string {
	all := []string{first}
	for {
		select {
		case line, ok := <-lines:
			if !ok || line == "" {
				return strings.Join(all, "\n")
			}
			all = append(all, line)
		case <-time.After(wait):
			return strings.Join(all, "\n")
		}
	}
}

var nextURLRE = regexp.MustCompile(`[ \t]+(https?://)`)

// splitURLs puts every link on its own line, so several links pasted on one line (separated by spaces) are not read as one.
func splitURLs(text string) string { return nextURLRE.ReplaceAllString(text, "\n$1") }
