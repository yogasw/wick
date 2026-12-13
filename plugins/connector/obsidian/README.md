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
