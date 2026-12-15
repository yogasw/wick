package main

import (
	"errors"
	"time"
	_ "time/tzdata"

	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
	"github.com/yogasw/wick/pkg/wickdocs"
	"github.com/yogasw/wick/plugins/tags"
)

// Config describes one GitHub-backed Obsidian vault.
type Config struct {
	Repository  string `wick:"desc=For GitHub mode, use a GitHub repository in owner/repo format."`
	Token       string `wick:"secret;desc=For GitHub mode, use a GitHub token limited to this vault repository with Contents read and write access."`
	Branch      string `wick:"desc=Writable vault branch. Defaults to the repository default branch."`
	VaultFolder string `wick:"desc=Vault folder relative to the repository root. Leave blank for the repository root."`
	DailyFolder string `wick:"desc=Daily Notes folder relative to the vault. Leave blank for the vault root."`
	DailyFormat string `wick:"default=2006-01-02;desc=Daily filename in Go date layout without .md. 2006-01-02 corresponds to YYYY-MM-DD in Obsidian."`
	Timezone    string `wick:"default=UTC;desc=IANA time zone for today's note. Use Asia/Jakarta for WIB (UTC+7)."`
	TestSync    string `wick:"html=test_sync;desc=Read-only check of the saved vault configuration."`
}

type appendInput struct {
	Content string `wick:"required;textarea;desc=Markdown to append. Example: - [ ] Buy groceries"`
}

type folderInput struct {
	Path string `wick:"required;desc=Vault-relative folder path."`
}

type listInput struct {
	Prefix string `wick:"desc=Optional folder prefix relative to the configured vault."`
	Offset int    `wick:"desc=Start at this result index."`
}

type notePathInput struct {
	Path string `wick:"required;desc=Vault-relative Markdown note path, including .md."`
}

type uploadAssetInput struct {
	Path          string `wick:"required;desc=Vault-relative path for PNG, JPEG, GIF, or WebP."`
	ContentBase64 string `wick:"required;textarea;desc=Base64-encoded image bytes. Maximum decoded size 8 MiB."`
}

type uploadFileInput struct {
	Path          string `wick:"required;desc=Destination path relative to the vault. Keep the original file extension."`
	ContentBase64 string `wick:"required;textarea;desc=Base64-encoded file bytes. Maximum decoded size 8 MiB."`
}

type writeNoteInput struct {
	Path    string `wick:"required;desc=Vault-relative Markdown note path, including .md."`
	Content string `wick:"required;textarea;desc=Full Markdown content to create or replace."`
}

type moveNoteInput struct {
	Path        string `wick:"required;desc=Existing vault-relative Markdown path."`
	Destination string `wick:"required;desc=New vault-relative Markdown path."`
}

type searchInput struct {
	Query  string `wick:"required;desc=Case-insensitive plain text to find in Markdown notes."`
	Offset int    `wick:"desc=Start at this note index. Continue with next_offset when present."`
}

// Module exposes GitHub-backed Obsidian vault operations as an external connector.
func Module() connector.Module {
	return connector.Module{
		Meta: connector.Meta{
			Key: "obsidian", Name: "Obsidian", Icon: "💎",
			Description: "Read, search, organize, and edit a GitHub-backed Obsidian vault directly from Wick.",
			DefaultTags: []entity.DefaultTag{tags.Connector, tags.Platform},
		},
		Configs: entity.StructToConfigs(Config{}),
		Operations: []connector.Category{
			connector.Cat("Vault", "Obsidian notes",
				connector.Op("daily", "Open today's daily note", "Read today's Markdown note from the configured vault.", struct{}{}, daily, wickdocs.Docs{}),
				connector.Op("search", "Search the vault", "Find plain text in Markdown notes. Follow next_offset to continue a large vault search.", searchInput{}, search, wickdocs.Docs{}),
				connector.Op("list_notes", "List vault notes and folders", "List note paths and inferred folders from the repository tree.", listInput{}, listNotes, wickdocs.Docs{}),
				connector.Op("list_tags", "List vault tags", "Aggregate YAML frontmatter and inline tags from vault Markdown notes.", listInput{}, listTags, wickdocs.Docs{}),
				connector.OpDestructive("create_folder", "Create a vault folder", "Create a folder with a .keep file so it is tracked by GitHub.", folderInput{}, createFolder, wickdocs.Docs{}),
				connector.Op("read_note", "Read a note", "Read a Markdown note by its vault-relative path.", notePathInput{}, readNote, wickdocs.Docs{}),
				connector.OpDestructive("upload_image", "Add an image to the vault", "Upload a PNG, JPEG, GIF, or WebP attachment and commit it to GitHub.", uploadAssetInput{}, uploadImage, wickdocs.Docs{}),
				connector.OpDestructive("upload_file", "Add a file to the vault", "Create a file from base64 bytes without converting it to Markdown. Fails if the destination already exists.", uploadFileInput{}, uploadFile, wickdocs.Docs{}),
				connector.OpDestructive("create_note", "Create a note", "Create a new Markdown note. Fails if the path already exists.", writeNoteInput{}, createNote, wickdocs.Docs{}),
				connector.OpDestructive("update_note", "Replace a note", "Replace the full contents of an existing Markdown note.", writeNoteInput{}, updateNote, wickdocs.Docs{}),
				connector.OpDestructive("move_note", "Move or rename a note", "Move a note to another path in the same vault.", moveNoteInput{}, moveNote, wickdocs.Docs{}),
				connector.OpDestructive("delete_note", "Delete a note", "Delete an existing Markdown note.", notePathInput{}, deleteNote, wickdocs.Docs{}),
				connector.OpDestructive("daily_append", "Append to today's daily note", "Append Markdown and commit it to GitHub. Creates today's note if absent.", appendInput{}, dailyAppend, wickdocs.Docs{})),
			connector.Cat("Setup", "Validate the saved vault configuration",
				connector.OpConfigOnly("test_sync", "Test Vault Sync", "Check GitHub access and daily note visibility without changing the vault.",
					struct{}{}, testSync, wickdocs.Docs{})),
		},
		HealthCheck: health,
	}
}

func openVault(c *connector.Ctx) (vault, error) {
	return newVault(c.HTTP, Config{
		Repository: c.Cfg("repository"), Token: c.Cfg("token"), Branch: c.Cfg("branch"),
		VaultFolder: c.Cfg("vault_folder"), DailyFolder: c.Cfg("daily_folder"),
		DailyFormat: c.Cfg("daily_format"), Timezone: c.Cfg("timezone"),
	})
}

func health(c *connector.Ctx) ([]connector.OpHealth, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	branch, err := v.resolveBranch(c.Context())
	if err != nil {
		return nil, err
	}
	if _, err := v.tree(c.Context(), branch); err != nil {
		return nil, err
	}
	return []connector.OpHealth{{Key: "daily", OK: true}, {Key: "search", OK: true}}, nil
}

func listNotes(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.list(c.Context(), c.Input("prefix"), c.InputInt("offset"))
}

func listTags(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.tags(c.Context(), c.Input("prefix"), c.InputInt("offset"))
}

func createFolder(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.createFolder(c.Context(), c.Input("path"))
}

func readNote(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.read(c.Context(), c.Input("path"))
}

func uploadImage(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.uploadImage(c.Context(), c.Input("path"), c.Input("content_base64"))
}

func uploadFile(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.uploadFile(c.Context(), c.Input("path"), c.Input("content_base64"))
}

func createNote(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.create(c.Context(), c.Input("path"), c.Input("content"))
}

func updateNote(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.update(c.Context(), c.Input("path"), c.Input("content"))
}

func moveNote(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.move(c.Context(), c.Input("path"), c.Input("destination"))
}

func deleteNote(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.remove(c.Context(), c.Input("path"))
}

func daily(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.daily(c.Context(), time.Now())
}

func dailyAppend(c *connector.Ctx) (any, error) {
	content := c.Input("content")
	if len(content) > maxAppendBytes {
		return nil, errors.New("append content exceeds 32 KiB")
	}
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.append(c.Context(), time.Now(), content)
}

func search(c *connector.Ctx) (any, error) {
	v, err := openVault(c)
	if err != nil {
		return nil, err
	}
	return v.search(c.Context(), c.Input("query"), c.InputInt("offset"))
}
