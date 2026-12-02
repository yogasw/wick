package main

// Revision + cell-format input structs.

// ListRevisionsInput is the argument schema for list_revisions.
type ListRevisionsInput struct {
	FileID string `wick:"required;desc=Google Drive file ID (Docs, Sheets, Slides or any uploaded file)."`
	Limit  int    `wick:"desc=How many of the NEWEST revisions to return (1-200). Default: 20."`
}

// GetRevisionContentInput is the argument schema for get_revision_content.
type GetRevisionContentInput struct {
	FileID     string `wick:"required;desc=Google Drive file ID."`
	RevisionID string `wick:"required;desc=Revision ID from list_revisions."`
	Format     string `wick:"desc=Export MIME type for Google Docs/Sheets/Slides. Default: text/csv for Sheets, text/plain for Docs and Slides."`
	SheetGID   string `wick:"desc=Sheets only: gid of the tab to export as CSV (the number after #gid= in the sheet URL). Default: the first tab."`
}

// SheetsReadFormattingInput is the argument schema for sheets_read_formatting.
type SheetsReadFormattingInput struct {
	FileID   string `wick:"required;desc=Google Spreadsheet file ID."`
	Range    string `wick:"required;desc=A1 notation range. Example: Sheet1!A1:H200"`
	AllCells bool   `wick:"desc=Return every non-empty cell with its format. Default false = only cells that look marked (fill/font color different from the sheet baseline, strikethrough, or a note)."`
}
