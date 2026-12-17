// The recording list file: plain text, one thing per line. Settings (`name: value`) come first, then one
// recording URL per line, optionally followed by key=value options. meeting-service parses the same format
// in JavaScript; both parsers are tested against tests/fixtures/list-format.json.
package main

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type listEntry struct {
	Line                     int
	URL, Title, Date, Series string
}

type listFile struct {
	Settings map[string]string
	Entries  []listEntry
}

type listIssue struct {
	Line          int
	Code, Message string
}

func (i listIssue) String() string { return fmt.Sprintf("line %d: %s", i.Line, i.Message) }

var (
	urlLineRE    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
	settingRE    = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9-]*)\s*:\s*(.*)$`)
	inlineHashRE = regexp.MustCompile(`\s#.*$`)
	dateRE       = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	allowedHost  = regexp.MustCompile(`^(teams\.microsoft\.com|.+\.sharepoint\.com)$`)
	listSettings = map[string]bool{"out": true, "segments": true, "skip-existing": true, "ffmpeg": true, "browser": true}
)

// parseList reads the whole file and reports every problem; a caller must not start any work when issues come back.
func parseList(text string) (*listFile, []listIssue) {
	text = strings.TrimPrefix(text, "\ufeff")
	lf := &listFile{Settings: map[string]string{}}
	var issues []listIssue
	seenURL := false
	for i, raw := range strings.Split(text, "\n") {
		n := i + 1
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if urlLineRE.MatchString(line) {
			seenURL = true
			e, code, msg := parseEntry(n, line)
			if code != "" {
				issues = append(issues, listIssue{n, code, msg})
			} else {
				lf.Entries = append(lf.Entries, e)
			}
			continue
		}
		m := settingRE.FindStringSubmatch(line)
		if m == nil {
			issues = append(issues, listIssue{n, "bad-line", "expected a setting (name: value) or an https URL"})
			continue
		}
		name, value := m[1], strings.TrimSpace(inlineHashRE.ReplaceAllString(m[2], ""))
		code, msg := "", ""
		if _, dup := lf.Settings[name]; !listSettings[name] {
			code, msg = "unknown-setting", fmt.Sprintf("unknown setting %q", name)
		} else if seenURL {
			code, msg = "setting-after-url", fmt.Sprintf("setting %q must come before the first URL", name)
		} else if dup {
			code, msg = "duplicate-setting", fmt.Sprintf("setting %q is given twice", name)
		} else if msg = checkSetting(name, value); msg != "" {
			code = "bad-setting-value"
		}
		if code != "" {
			issues = append(issues, listIssue{n, code, msg})
		} else {
			lf.Settings[name] = value
		}
	}
	return lf, issues
}

func checkSetting(name, value string) string {
	switch name {
	case "segments":
		if n, err := strconv.Atoi(value); err != nil || n < 1 || n > 8 || strconv.Itoa(n) != value {
			return "segments must be a whole number from 1 to 8"
		}
	case "skip-existing":
		if value != "yes" && value != "no" {
			return "skip-existing must be yes or no"
		}
	default:
		if value == "" {
			return fmt.Sprintf("setting %q needs a value", name)
		}
	}
	return ""
}

// parseEntry parses `<url> [key=value ...]`; a non-empty code means the line is invalid.
func parseEntry(n int, line string) (e listEntry, code, msg string) {
	rawURL, rest := line, ""
	if i := strings.IndexAny(line, " \t"); i >= 0 {
		rawURL, rest = line[:i], line[i:]
	}
	u, err := url.Parse(rawURL)
	switch {
	case err != nil:
		return e, "bad-url", "the URL cannot be parsed"
	case u.Scheme != "https":
		return e, "not-https", "the URL must be an https link"
	case !allowedHost.MatchString(strings.ToLower(u.Hostname())):
		return e, "host-not-allowed", "only Teams (teams.microsoft.com) and SharePoint (*.sharepoint.com) links are accepted"
	}
	e = listEntry{Line: n, URL: rawURL}
	seen := map[string]bool{}
	for {
		rest = strings.TrimLeft(rest, " \t")
		if rest == "" {
			return e, "", ""
		}
		key, tail, ok := strings.Cut(rest, "=")
		if !ok || strings.ContainsAny(key, " \t") {
			return e, "bad-option", fmt.Sprintf("expected key=value, found %q", strings.Fields(rest)[0])
		}
		var value string
		if strings.HasPrefix(tail, `"`) {
			end := strings.Index(tail[1:], `"`)
			if end < 0 {
				return e, "unterminated-quote", fmt.Sprintf("the quote opened for %s is never closed", key)
			}
			value, rest = tail[1:1+end], tail[end+2:]
			if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
				return e, "bad-option", fmt.Sprintf("unexpected text after the closing quote of %s", key)
			}
		} else if i := strings.IndexAny(tail, " \t"); i >= 0 {
			value, rest = tail[:i], tail[i:]
		} else {
			value, rest = tail, ""
		}
		switch {
		case key != "title" && key != "date" && key != "series":
			return e, "unknown-option", fmt.Sprintf("unknown option %q (use title, date or series)", key)
		case seen[key]:
			return e, "duplicate-option", fmt.Sprintf("option %q is given twice", key)
		case value == "":
			return e, "empty-value", fmt.Sprintf("option %q has an empty value", key)
		}
		seen[key] = true
		switch key {
		case "title":
			e.Title = value
		case "series":
			e.Series = value
		case "date":
			if _, err := time.Parse("2006-01-02", value); err != nil || !dateRE.MatchString(value) {
				return e, "bad-date", "date must be a real calendar date written YYYY-MM-DD"
			}
			e.Date = value
		}
	}
}
