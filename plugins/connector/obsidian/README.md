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

## Vault management from Wick

Wick manages the selected repository directly. Use `list_notes` to enumerate
Markdown notes and inferred folders, `list_tags` to count frontmatter and
inline tags, and `read_note` to read a note by path. Create, replace, move,
and delete notes with the corresponding operations. `create_folder` creates
a `.keep` file so GitHub stores the folder in the vault tree. Markdown
frontmatter and Obsidian-compatible links remain plain text and can be edited
with `update_note`. These operations do not require a running Obsidian app.

Use `upload_file` to save files such as Python scripts, PDFs or ZIP archives
without changing their name or converting them to Markdown. For example, send
`{"path":"Infrastructure/rathole_manager.py","content_base64":"cHJpbnQoMSkK"}`.
The upload is create-only, accepts up to 8 MiB decoded, and is limited to visible
paths in the configured vault and branch. Enable the operation in permissions
and use a token with `Contents: Read and write`. Uploaded bytes go into Git
history: do not use this operation for credentials. Markdown-only search
continues to ignore non-Markdown attachments; `upload_image` is unchanged.

The connector follows Obsidian's open Markdown and API concepts. For
agent-facing authoring guidance and format conventions, consult
[Obsidian Skills](https://github.com/obsidianmd/obsidian-skills). The official
[Obsidian API](https://github.com/obsidianmd/obsidian-api) describes behavior
available to plugins running inside Obsidian. Native UI state, community
plugins, and features that require the app are outside the GitHub-backed
connector surface.
