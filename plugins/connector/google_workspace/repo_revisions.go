// google_workspace plugin, repo_revisions.go: Drive revision history and
// Sheets cell formatting.
//
// Purpose: let an agent see WHO changed a file and WHEN (list_revisions), read
// an older version to diff against the current one (get_revision_content), and
// see how a sheet was marked up with colors / strikethrough / notes
// (sheets_read_formatting) — things plain value reads cannot show.
//
// Caller:   connector.go handlers
// Dependencies: repo_drive.go (driveGet, doWithRefresh), repo_sheets.go (sheetsGet)
// Side Effects: outbound HTTPS GETs to googleapis.com / docs.google.com
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/yogasw/wick/pkg/connector"
)

const revisionFields = "id,modifiedTime,mimeType,size,keepForever,lastModifyingUser(displayName,emailAddress),exportLinks"

// maxRevisionContent caps how much of one revision is returned.
const maxRevisionContent = 200 * 1024

type driveRevision struct {
	ID                string            `json:"id"`
	ModifiedTime      string            `json:"modifiedTime"`
	MimeType          string            `json:"mimeType"`
	Size              string            `json:"size"`
	KeepForever       bool              `json:"keepForever"`
	ExportLinks       map[string]string `json:"exportLinks"`
	LastModifyingUser struct {
		DisplayName  string `json:"displayName"`
		EmailAddress string `json:"emailAddress"`
	} `json:"lastModifyingUser"`
}

// RevisionItem is one entry of list_revisions.
type RevisionItem struct {
	ID            string   `json:"id"`
	ModifiedTime  string   `json:"modified_time"`
	ModifiedBy    string   `json:"modified_by,omitempty"`
	ModifiedEmail string   `json:"modified_by_email,omitempty"`
	Size          string   `json:"size,omitempty"`
	KeepForever   bool     `json:"keep_forever,omitempty"`
	ExportFormats []string `json:"export_formats,omitempty"`
}

// RevisionList is the response of list_revisions.
type RevisionList struct {
	FileID    string         `json:"file_id"`
	Total     int            `json:"total"`
	Returned  int            `json:"returned"`
	Revisions []RevisionItem `json:"revisions"`
	Note      string         `json:"note"`
}

// RevisionContent is the response of get_revision_content.
type RevisionContent struct {
	FileID        string `json:"file_id"`
	RevisionID    string `json:"revision_id"`
	ModifiedTime  string `json:"modified_time"`
	ModifiedBy    string `json:"modified_by,omitempty"`
	ModifiedEmail string `json:"modified_by_email,omitempty"`
	Format        string `json:"format"`
	Content       string `json:"content"`
	Truncated     bool   `json:"truncated,omitempty"`
}

func shapeRevision(r driveRevision) RevisionItem {
	formats := make([]string, 0, len(r.ExportLinks))
	for k := range r.ExportLinks {
		formats = append(formats, k)
	}
	sort.Strings(formats)
	return RevisionItem{
		ID:            r.ID,
		ModifiedTime:  r.ModifiedTime,
		ModifiedBy:    r.LastModifyingUser.DisplayName,
		ModifiedEmail: r.LastModifyingUser.EmailAddress,
		Size:          r.Size,
		KeepForever:   r.KeepForever,
		ExportFormats: formats,
	}
}

// fetchRevisions pages through every revision of a file (Drive returns them
// oldest first) and returns the newest `limit`, newest first.
func fetchRevisions(c *connector.Ctx, fileID string, limit int) (RevisionList, error) {
	var all []driveRevision
	token := ""
	for page := 0; page < 20; page++ {
		params := url.Values{}
		params.Set("pageSize", "1000")
		params.Set("fields", "nextPageToken,revisions("+revisionFields+")")
		if token != "" {
			params.Set("pageToken", token)
		}
		body, err := driveGet(c, "/files/"+url.PathEscape(fileID)+"/revisions", params)
		if err != nil {
			return RevisionList{}, fmt.Errorf("list revisions: %w", err)
		}
		var resp struct {
			NextPageToken string          `json:"nextPageToken"`
			Revisions     []driveRevision `json:"revisions"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return RevisionList{}, fmt.Errorf("parse revisions: %w", err)
		}
		all = append(all, resp.Revisions...)
		if resp.NextPageToken == "" {
			break
		}
		token = resp.NextPageToken
	}
	return buildRevisionList(fileID, all, limit), nil
}

func buildRevisionList(fileID string, all []driveRevision, limit int) RevisionList {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	out := RevisionList{
		FileID: fileID,
		Total:  len(all),
		Note: "Newest first. Google merges small edits of Docs/Sheets/Slides into one revision, so this is coarser than the Version history panel. " +
			"To see what changed, read two revisions with get_revision_content and diff them.",
	}
	for i := len(all) - 1; i >= 0 && len(out.Revisions) < limit; i-- {
		out.Revisions = append(out.Revisions, shapeRevision(all[i]))
	}
	out.Returned = len(out.Revisions)
	return out
}

// defaultExportFormat picks a text export for a Google-native file type.
func defaultExportFormat(links map[string]string) string {
	for _, f := range []string{"text/csv", "text/plain", "text/markdown", "text/html"} {
		if _, ok := links[f]; ok {
			return f
		}
	}
	return ""
}

// revisionExportURL validates an exportLink before a bearer token is sent to
// it, and adds the tab gid for a Sheets CSV export.
func revisionExportURL(link, format, gid string) (string, error) {
	u, err := url.Parse(link)
	if err != nil {
		return "", fmt.Errorf("bad export link: %w", err)
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" || !(host == "docs.google.com" || strings.HasSuffix(host, ".googleapis.com") || host == "googleapis.com") {
		return "", fmt.Errorf("refusing export link on unexpected host %q", host)
	}
	if gid != "" && format == "text/csv" {
		q := u.Query()
		q.Set("gid", gid)
		u.RawQuery = q.Encode()
	}
	return u.String(), nil
}

func fetchRevisionContent(c *connector.Ctx, fileID, revID, format, gid string) (RevisionContent, error) {
	params := url.Values{}
	params.Set("fields", revisionFields)
	base := "/files/" + url.PathEscape(fileID) + "/revisions/" + url.PathEscape(revID)
	body, err := driveGet(c, base, params)
	if err != nil {
		return RevisionContent{}, fmt.Errorf("get revision: %w", err)
	}
	var r driveRevision
	if err := json.Unmarshal(body, &r); err != nil {
		return RevisionContent{}, fmt.Errorf("parse revision: %w", err)
	}
	out := RevisionContent{
		FileID:        fileID,
		RevisionID:    r.ID,
		ModifiedTime:  r.ModifiedTime,
		ModifiedBy:    r.LastModifyingUser.DisplayName,
		ModifiedEmail: r.LastModifyingUser.EmailAddress,
	}

	var data []byte
	if len(r.ExportLinks) > 0 {
		// Google Docs / Sheets / Slides: content only through exportLinks.
		if format == "" {
			format = defaultExportFormat(r.ExportLinks)
		}
		link, ok := r.ExportLinks[format]
		if !ok {
			return RevisionContent{}, fmt.Errorf("format %q not available for this revision; available: %s",
				format, strings.Join(shapeRevision(r).ExportFormats, ", "))
		}
		target, err := revisionExportURL(link, format, gid)
		if err != nil {
			return RevisionContent{}, err
		}
		data, err = doWithRefresh(c, func(token string) (*http.Request, error) {
			req, err := http.NewRequestWithContext(c.Context(), http.MethodGet, target, nil)
			if err != nil {
				return nil, err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			return req, nil
		})
		if err != nil {
			return RevisionContent{}, fmt.Errorf("export revision: %w", err)
		}
	} else {
		// Uploaded (binary/text) files: the revision bytes themselves.
		p := url.Values{}
		p.Set("alt", "media")
		data, err = driveGet(c, base, p)
		if err != nil {
			return RevisionContent{}, fmt.Errorf("download revision: %w", err)
		}
		format = r.MimeType
	}
	out.Format = format
	if len(data) > maxRevisionContent {
		data = data[:maxRevisionContent]
		out.Truncated = true
	}
	out.Content = string(data)
	return out, nil
}

// ---- Sheets formatting ----

type sheetColor struct {
	Red   *float64 `json:"red"`
	Green *float64 `json:"green"`
	Blue  *float64 `json:"blue"`
}

// hex renders a Sheets color; missing components are 0 per the API.
func (c *sheetColor) hex() string {
	if c == nil {
		return ""
	}
	ch := func(v *float64) int {
		if v == nil {
			return 0
		}
		x := int(*v*255 + 0.5)
		if x < 0 {
			x = 0
		}
		if x > 255 {
			x = 255
		}
		return x
	}
	return fmt.Sprintf("#%02x%02x%02x", ch(c.Red), ch(c.Green), ch(c.Blue))
}

type sheetCellData struct {
	FormattedValue  string `json:"formattedValue"`
	Note            string `json:"note"`
	EffectiveFormat struct {
		BackgroundColor *sheetColor `json:"backgroundColor"`
		TextFormat      struct {
			Bold            bool        `json:"bold"`
			Italic          bool        `json:"italic"`
			Strikethrough   bool        `json:"strikethrough"`
			ForegroundColor *sheetColor `json:"foregroundColor"`
		} `json:"textFormat"`
	} `json:"effectiveFormat"`
}

// FormattedCell is one cell of sheets_read_formatting.
type FormattedCell struct {
	Cell          string `json:"cell"`
	Value         string `json:"value,omitempty"`
	Background    string `json:"background,omitempty"`
	FontColor     string `json:"font_color,omitempty"`
	Bold          bool   `json:"bold,omitempty"`
	Italic        bool   `json:"italic,omitempty"`
	Strikethrough bool   `json:"strikethrough,omitempty"`
	Note          string `json:"note,omitempty"`
}

// SheetsFormattingResult is the response of sheets_read_formatting.
type SheetsFormattingResult struct {
	Sheet string `json:"sheet"`
	Range string `json:"range"`
	// BaselineBackground / BaselineFontColor are the sheet's normal colors
	// (theme, row banding). Marked-only mode ignores them.
	BaselineBackground []string        `json:"baseline_background,omitempty"`
	BaselineFontColor  []string        `json:"baseline_font_color,omitempty"`
	Count              int             `json:"count"`
	Cells              []FormattedCell `json:"cells"`
}

// columnLetters converts a 0-based column index to A1 letters (0 → A, 26 → AA).
func columnLetters(i int) string {
	s := ""
	for i >= 0 {
		s = string(rune('A'+i%26)) + s
		i = i/26 - 1
	}
	return s
}

func shapeFormattedCell(row, col int, d sheetCellData) FormattedCell {
	bg := d.EffectiveFormat.BackgroundColor.hex()
	if bg == "#ffffff" {
		bg = ""
	}
	fg := d.EffectiveFormat.TextFormat.ForegroundColor.hex()
	if fg == "#000000" {
		fg = ""
	}
	tf := d.EffectiveFormat.TextFormat
	return FormattedCell{
		Cell:          fmt.Sprintf("%s%d", columnLetters(col), row+1),
		Value:         d.FormattedValue,
		Background:    bg,
		FontColor:     fg,
		Bold:          tf.Bold,
		Italic:        tf.Italic,
		Strikethrough: tf.Strikethrough,
		Note:          d.Note,
	}
}

// baselineShare is how much of the range a color must cover to count as the
// sheet's normal look (theme font color, alternating row bands) rather than a
// mark someone added. Two band colors each cover ~50%; a highlight rarely
// covers a quarter of a range.
const baselineShare = 0.25

// baselineMinCells keeps a lone highlight in a tiny range from being taken
// for the baseline.
const baselineMinCells = 5

// baselineColors returns the colors that cover at least baselineShare of the
// cells (at most the two most common), so they are not reported as marks.
func baselineColors(cells []FormattedCell, pick func(FormattedCell) string) []string {
	if len(cells) == 0 {
		return nil
	}
	counts := map[string]int{}
	for _, c := range cells {
		if v := pick(c); v != "" {
			counts[v]++
		}
	}
	type kv struct {
		k string
		n int
	}
	var list []kv
	for k, n := range counts {
		list = append(list, kv{k, n})
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].n > list[j].n || (list[i].n == list[j].n && list[i].k < list[j].k)
	})
	var out []string
	for _, e := range list {
		if len(out) == 2 || e.n < baselineMinCells || float64(e.n) < baselineShare*float64(len(cells)) {
			break
		}
		out = append(out, e.k)
	}
	return out
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func readSheetFormatting(c *connector.Ctx, fileID, rangeStr string, all bool) (SheetsFormattingResult, error) {
	params := url.Values{}
	params.Set("ranges", rangeStr)
	params.Set("includeGridData", "true")
	params.Set("fields", "sheets(properties(title),data(startRow,startColumn,rowData(values(formattedValue,note,"+
		"effectiveFormat(backgroundColor,textFormat(bold,italic,strikethrough,foregroundColor))))))")
	body, err := sheetsGet(c, "/"+url.PathEscape(fileID), params)
	if err != nil {
		return SheetsFormattingResult{}, fmt.Errorf("sheets read formatting: %w", err)
	}
	return parseSheetFormatting(body, rangeStr, all)
}

func parseSheetFormatting(body []byte, rangeStr string, all bool) (SheetsFormattingResult, error) {
	var resp struct {
		Sheets []struct {
			Properties struct {
				Title string `json:"title"`
			} `json:"properties"`
			Data []struct {
				StartRow    int `json:"startRow"`
				StartColumn int `json:"startColumn"`
				RowData     []struct {
					Values []sheetCellData `json:"values"`
				} `json:"rowData"`
			} `json:"data"`
		} `json:"sheets"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return SheetsFormattingResult{}, fmt.Errorf("parse sheet formatting: %w", err)
	}
	out := SheetsFormattingResult{Range: rangeStr, Cells: []FormattedCell{}}
	var cells []FormattedCell
	for _, sh := range resp.Sheets {
		if out.Sheet == "" {
			out.Sheet = sh.Properties.Title
		}
		for _, g := range sh.Data {
			for ri, row := range g.RowData {
				for ci, v := range row.Values {
					cells = append(cells, shapeFormattedCell(g.StartRow+ri, g.StartColumn+ci, v))
				}
			}
		}
	}
	out.BaselineBackground = baselineColors(cells, func(c FormattedCell) string { return c.Background })
	out.BaselineFontColor = baselineColors(cells, func(c FormattedCell) string { return c.FontColor })
	for _, c := range cells {
		marked := (c.Background != "" && !contains(out.BaselineBackground, c.Background)) ||
			(c.FontColor != "" && !contains(out.BaselineFontColor, c.FontColor)) ||
			c.Strikethrough || c.Note != ""
		if marked || (all && c.Value != "") {
			out.Cells = append(out.Cells, c)
		}
	}
	out.Count = len(out.Cells)
	return out, nil
}
