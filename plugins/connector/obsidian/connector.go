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
	CLIVault    string `wick:"desc=Vault name for native Obsidian CLI on this Wick host. An explicit vault argument overrides it."`
	TestSync    string `wick:"html=test_sync;desc=Read-only check of the saved vault configuration."`
}

type appendInput struct {
	Content string `wick:"required;textarea;desc=Markdown to append. Example: - [ ] Buy groceries"`
}

type searchInput struct {
	Query  string `wick:"required;desc=Case-insensitive plain text to find in Markdown notes."`
	Offset int    `wick:"desc=Start at this note index. Continue with next_offset when present."`
}

// Module exposes native CLI and GitHub vault operations as an external connector.
func Module() connector.Module {
	return connector.Module{
		Meta: connector.Meta{
			Key: "obsidian", Name: "Obsidian", Icon: "💎",
			Description: "Manage a vault through the native Obsidian CLI or connect a GitHub-backed vault.",
			DefaultTags: []entity.DefaultTag{tags.Connector, tags.Platform},
		},
		Configs: entity.StructToConfigs(Config{}),
		Operations: []connector.Category{
			connector.Cat("Vault", "Obsidian notes",
				connector.Op("daily", "Open today's daily note", "Read today's Markdown note from the configured vault.", struct{}{}, daily, wickdocs.Docs{}),
				connector.Op("search", "Search the vault", "Find plain text in Markdown notes. Follow next_offset to continue a large vault search.", searchInput{}, search, wickdocs.Docs{}),
				connector.OpDestructive("daily_append", "Append to today's daily note", "Append Markdown and commit it to GitHub. Creates today's note if absent.", appendInput{}, dailyAppend, wickdocs.Docs{})),
			connector.Cat("Obsidian CLI", "Run native commands in the Obsidian desktop session on this Wick host",
				connector.Op("cli_help", "List native Obsidian commands", "Get the command help from the installed Obsidian CLI.", struct{}{}, cliHelp, wickdocs.Docs{}),
				connector.OpDestructive("cli", "Run a native Obsidian command", "Run official CLI arguments verbatim. Can modify files, settings, plugins and application state.", cliInput{}, cliRun, wickdocs.Docs{}),
				connector.OpDestructive("folder_create", "Create a vault folder", "Create a folder using the desktop Obsidian Vault API.",
					folderInput{}, folderCreate, wickdocs.Docs{})),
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
	if c.Cfg("repository") == "" && c.Cfg("token") == "" {
		result, err := callCLI(c.Context(), []string{"help"})
		if err != nil {
			return nil, err
		}
		ok := result.ExitCode == 0
		return []connector.OpHealth{{Key: "cli_help", OK: ok}}, nil
	}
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
