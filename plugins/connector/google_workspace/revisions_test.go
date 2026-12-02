package main

import (
	"strings"
	"testing"
)

func TestBuildRevisionListNewestFirst(t *testing.T) {
	var all []driveRevision
	for _, id := range []string{"1", "2", "3"} {
		r := driveRevision{ID: id, ModifiedTime: "2026-01-0" + id + "T00:00:00Z"}
		r.LastModifyingUser.DisplayName = "user " + id
		r.LastModifyingUser.EmailAddress = "u" + id + "@example.com"
		r.ExportLinks = map[string]string{"text/plain": "x", "application/pdf": "y"}
		all = append(all, r)
	}
	got := buildRevisionList("f1", all, 2)
	if got.Total != 3 || got.Returned != 2 {
		t.Fatalf("total/returned = %d/%d", got.Total, got.Returned)
	}
	if got.Revisions[0].ID != "3" || got.Revisions[1].ID != "2" {
		t.Fatalf("order = %+v", got.Revisions)
	}
	if got.Revisions[0].ModifiedEmail != "u3@example.com" {
		t.Fatalf("email = %q", got.Revisions[0].ModifiedEmail)
	}
	if strings.Join(got.Revisions[0].ExportFormats, ",") != "application/pdf,text/plain" {
		t.Fatalf("formats = %v", got.Revisions[0].ExportFormats)
	}
	if def := buildRevisionList("f1", all, 0); def.Returned != 3 {
		t.Fatalf("default limit returned %d", def.Returned)
	}
}

func TestDefaultExportFormat(t *testing.T) {
	if f := defaultExportFormat(map[string]string{"text/csv": "a", "application/pdf": "b"}); f != "text/csv" {
		t.Fatalf("got %q", f)
	}
	if f := defaultExportFormat(map[string]string{"text/plain": "a"}); f != "text/plain" {
		t.Fatalf("got %q", f)
	}
	if f := defaultExportFormat(map[string]string{"application/pdf": "a"}); f != "" {
		t.Fatalf("got %q", f)
	}
}

func TestRevisionExportURL(t *testing.T) {
	u, err := revisionExportURL("https://docs.google.com/spreadsheets/export?id=abc&revision=5&exportFormat=csv", "text/csv", "123")
	if err != nil || !strings.Contains(u, "gid=123") {
		t.Fatalf("u=%q err=%v", u, err)
	}
	u, err = revisionExportURL("https://docs.google.com/feeds/download/documents/export/Export?id=abc&revision=5&exportFormat=txt", "text/plain", "123")
	if err != nil || strings.Contains(u, "gid=") {
		t.Fatalf("gid must only apply to csv: u=%q err=%v", u, err)
	}
	for _, bad := range []string{"https://evil.example.com/x", "http://docs.google.com/x", "https://docs.google.com.evil.io/x"} {
		if _, err := revisionExportURL(bad, "text/csv", ""); err == nil {
			t.Fatalf("expected refusal for %s", bad)
		}
	}
}

func TestColumnLetters(t *testing.T) {
	cases := map[int]string{0: "A", 25: "Z", 26: "AA", 27: "AB", 701: "ZZ", 702: "AAA"}
	for in, want := range cases {
		if got := columnLetters(in); got != want {
			t.Fatalf("columnLetters(%d) = %q want %q", in, got, want)
		}
	}
}

func TestParseSheetFormatting(t *testing.T) {
	body := `{"sheets":[{"properties":{"title":"Products"},"data":[{"startRow":1,"startColumn":1,"rowData":[
	 {"values":[
	   {"formattedValue":"Header","effectiveFormat":{"backgroundColor":{"red":1,"green":1,"blue":1},"textFormat":{"bold":true,"foregroundColor":{}}}},
	   {"formattedValue":"keep me","effectiveFormat":{"backgroundColor":{"red":1,"green":1},"textFormat":{"foregroundColor":{}}}}
	 ]},
	 {"values":[
	   {"formattedValue":"old item","effectiveFormat":{"backgroundColor":{"red":1,"green":1,"blue":1},"textFormat":{"strikethrough":true,"foregroundColor":{}}}},
	   {"formattedValue":"","note":"check this","effectiveFormat":{"backgroundColor":{"red":1,"green":1,"blue":1},"textFormat":{"foregroundColor":{"red":1}}}}
	 ]}
	]}]}]}`
	got, err := parseSheetFormatting([]byte(body), "Products!B2:C3", false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sheet != "Products" || got.Count != 3 {
		t.Fatalf("sheet=%q count=%d cells=%+v", got.Sheet, got.Count, got.Cells)
	}
	if c := got.Cells[0]; c.Cell != "C2" || c.Background != "#ffff00" {
		t.Fatalf("yellow cell = %+v", c)
	}
	if c := got.Cells[1]; c.Cell != "B3" || !c.Strikethrough {
		t.Fatalf("struck cell = %+v", c)
	}
	if c := got.Cells[2]; c.Cell != "C3" || c.Note != "check this" || c.FontColor != "#ff0000" {
		t.Fatalf("note cell = %+v", c)
	}
	all, _ := parseSheetFormatting([]byte(body), "x", true)
	if all.Count != 4 || !all.Cells[0].Bold || all.Cells[0].Background != "" {
		t.Fatalf("all cells = %+v", all.Cells)
	}
}

func TestBaselineColorsIgnoreBandingAndTheme(t *testing.T) {
	var cells []FormattedCell
	for i := 0; i < 20; i++ {
		c := FormattedCell{Cell: "A" + string(rune('a'+i)), Value: "v", FontColor: "#434343"}
		if i%2 == 1 {
			c.Background = "#f6f8f9"
		}
		cells = append(cells, c)
	}
	cells[4].Background = "#ffff00"
	bg := baselineColors(cells, func(c FormattedCell) string { return c.Background })
	fg := baselineColors(cells, func(c FormattedCell) string { return c.FontColor })
	if len(bg) != 1 || bg[0] != "#f6f8f9" {
		t.Fatalf("bg baseline = %v", bg)
	}
	if len(fg) != 1 || fg[0] != "#434343" {
		t.Fatalf("fg baseline = %v", fg)
	}
	if contains(bg, "#ffff00") {
		t.Fatal("highlight must not be baseline")
	}
}
