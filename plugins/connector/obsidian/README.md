# Obsidian connector

Connect a GitHub-backed Obsidian vault to Wick. Each connector instance selects
its own repository and branch. Obsidian can open a local clone of that repo as
its vault. Pull commits into the local clone to see Wick's changes in Obsidian,
and push local edits to make them available to Wick.

## Configure in Wick

- **Repository** is the GitHub `owner/repo` slug.
- **Token** is a fine-grained GitHub token for that repository. Grant
  `Contents: Read and write` to enable appends. Read-only tokens can open and
  search notes.
- **Branch** is optional. Wick uses the GitHub default branch if omitted.
- **Vault Folder** is the path relative to the repository, if the vault is in a
  subfolder.
- **Daily Folder** is the Obsidian Daily Notes folder relative to the vault.
- **Daily Format** defaults to `2006-01-02` (Obsidian's `YYYY-MM-DD`).
  Wick uses Go date layouts here. Leave off the `.md` extension.
- **Timezone** controls what counts as today. Use `Asia/Jakarta` for WIB.
- Enable **Append to today's daily note** in the connector's operation
  permissions to allow Wick to commit to the selected branch.

| Wick operation | Example | Result |
| --- | --- | --- |
| `daily` | `{}` | Today's note path, existence and Markdown |
| `search` | `{"query":"meeting notes"}` | Matching paths and the first matching line where applicable |
| `daily_append` | `{"content":"- [ ] Buy groceries"}` | Commit SHA, branch and note path |

Search visits up to 12 Markdown files per call. Pass the returned `next_offset`
as `offset` until it is absent. Search uses plain text and ignores hidden paths,
symlinks and non-Markdown files. Individual notes are capped at 256 KiB.
Appends create a missing daily note and preserve existing Markdown and line
endings. If the branch moved and GitHub rejects the write, reload the note
before trying again.

## Test Sync

Open the connector settings and select **Test Sync** after saving. The panel
checks GitHub read access and shows the repository visibility, branch, head
commit, and today's note path and presence without fetching its contents.
Compare the commit with the local vault to check whether the device has pulled.
The panel leaves the repository unchanged.

## Native Obsidian CLI (removed)

The earlier CLI passthrough required a desktop session and has been removed. Enable **Command line interface** in Obsidian's General settings and register
it for the account that runs Wick. Run Wick on the same desktop and under
the same user as the running Obsidian app. A Wick instance running on a
different machine can connect to that desktop's Wick MCP server. GitHub
settings are optional for native CLI mode.

Use `cli_help` to list commands for the installed app and enable the
**Run a native Obsidian command** operation for the users who should have
desktop vault access. The official CLI can grant broad access to local data
and settings, including through its developer commands. Command arguments
and output are visible to the Wick caller and may be stored in run history.
Use **CLI Vault** for the default desktop vault name. A leading `vault=…`
argument selects a vault for one call.

Pass `args_json` as a JSON array encoded as a string, with one string for
each literal argument following `obsidian`. For example:

| Native CLI invocation | Value of `args_json` |
| --- | --- |
| `obsidian search query="meeting notes"` | `["search","query=meeting notes"]` |
| `obsidian daily:append content="- [ ] Check calendar"` | `["daily:append","content=- [ ] Check calendar"]` |
| `obsidian create name="Trip to Paris" template=Travel` | `["create","name=Trip to Paris","template=Travel"]` |
| `obsidian tags counts` | `["tags","counts"]` |
| `obsidian vault="Notes" search query="status::active" format=json` | `["vault=Notes","search","query=status::active","format=json"]` |
| `obsidian dev:screenshot path=shot.png` | `["dev:screenshot","path=shot.png"]` |

The result includes the native exit code, stdout, stderr, and an output
truncation flag. Commands run individually. A routine uses one call per
command in order. Features and command syntax follow the installed Obsidian
version. GitHub sync follows the setup of the desktop vault.

Use `folder_create` with `{"path":"Projects/2027"}` to create a vault folder.
Use native file move, rename, and property commands to organize notes.

The GitHub vault mode also provides paginated `list_notes` (with inferred
folders), `read_note`, `create_note`, `update_note`, `move_note`, and
`delete_note`. These operations cover Markdown files and the text metadata
Obsidian stores in frontmatter. Use native `cli` for installed-app features
and commands that depend on plugins, workspace state, Canvas, Bases, or the
Obsidian developer API. The CLI operation forwards arbitrary native commands,
subject to the installed CLI's own capabilities.


## Vault management from Wick

Wick manages the selected repository directly. Use `list_notes` to enumerate
Markdown notes and inferred folders, `list_tags` to count frontmatter and
inline tags, and `read_note` to read a note by path. Create, replace, move,
and delete notes with the corresponding operations. `create_folder` creates
an `index.md` so GitHub stores the folder in the vault tree. Markdown
frontmatter and Obsidian-compatible links remain plain text and can be edited
with `update_note`. These operations do not require a running Obsidian app.

The connector follows Obsidian's open Markdown and API concepts. For
agent-facing authoring guidance and format conventions, consult
[Obsidian Skills](https://github.com/obsidianmd/obsidian-skills). The official
[Obsidian API](https://github.com/obsidianmd/obsidian-api) describes behavior
available to plugins running inside Obsidian. Native UI state, community
plugins, and features that require the app are outside the GitHub-backed
connector surface.
