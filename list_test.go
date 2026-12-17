package main

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

type vectorCase struct {
	Name     string
	Input    string
	Settings map[string]string
	Entries  []struct {
		Line                     int
		URL, Title, Date, Series string
	}
	Errors []struct {
		Line int
		Code string
	}
}

func TestListFormatVectors(t *testing.T) {
	raw, err := os.ReadFile("tests/fixtures/list-format.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Cases []vectorCase }
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 20 {
		t.Fatalf("only %d vectors loaded", len(doc.Cases))
	}
	for _, c := range doc.Cases {
		t.Run(c.Name, func(t *testing.T) {
			lf, issues := parseList(c.Input)
			if len(c.Errors) > 0 {
				var got, want [][2]any
				for _, i := range issues {
					got = append(got, [2]any{i.Line, i.Code})
				}
				for _, e := range c.Errors {
					want = append(want, [2]any{e.Line, e.Code})
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("issues = %v, want %v", issues, want)
				}
				return
			}
			if len(issues) > 0 {
				t.Fatalf("unexpected issues: %v", issues)
			}
			if !reflect.DeepEqual(lf.Settings, c.Settings) {
				t.Fatalf("settings = %v, want %v", lf.Settings, c.Settings)
			}
			if len(lf.Entries) != len(c.Entries) {
				t.Fatalf("entries = %v, want %d", lf.Entries, len(c.Entries))
			}
			for i, w := range c.Entries {
				g := lf.Entries[i]
				if g.Line != w.Line || g.URL != w.URL || g.Title != w.Title || g.Date != w.Date || g.Series != w.Series {
					t.Fatalf("entry %d = %+v, want %+v", i, g, w)
				}
			}
		})
	}
}
