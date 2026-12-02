// Package slack wraps Slack's Web API as a wick connector. One instance
// = one Slack workspace (bot token). Operations cover the most common
// LLM-driven workflows: reading channel/thread history, listing users
// and channels, sending/editing/deleting messages, managing reactions,
// and creating or maintaining canvases. Designed as a drop-in replacement
// for the bundled Slack MCP server.
//
// File layout:
//
//   - connector.go — Meta, Configs, Input structs, Operations, thin handlers
//   - service.go   — URL/body construction, input validation, response shaping
//   - repo.go      — outbound HTTP via http.NewRequestWithContext
package slack

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/pkg/slackmd"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/wickdocs"
)

const Key = "slack"

const defaultBaseURL = "https://slack.com/api"

// Configs is the per-instance credential set. One row = one Slack identity.
// AuthMode picks which token field the runtime reads — only the matching
// secret is shown in the admin UI thanks to visible_when.
// ClientID and ClientSecret are the Slack OAuth App credentials for this
// instance; they enable the "Connect Account" button on the detail page.
type Configs struct {
	AuthMode     string `wick:"dropdown=bot_token|user_token;default=bot_token;desc=Which Slack OAuth token type to use. Bot tokens (xoxb-) cover the standard surface, user tokens (xoxp-) act as a workspace member and are required for ops that need user identity."`
	BotToken     string `wick:"secret;desc=Bot User OAuth Token (xoxb-...). Scopes: channels:read, groups:read, im:read, mpim:read, channels:history, groups:history, im:history, mpim:history, users:read, users:read.email, chat:write, chat:write.public, reactions:write, reactions:read, files:read, files:write, canvases:read, canvases:write, lists:read, lists:write."`
	UserToken    string `wick:"secret;desc=User OAuth Token (xoxp-...). Filled automatically via the Connect Account button when ClientID is configured. Or paste manually."`
	ClientID     string `wick:"desc=Slack OAuth App Client ID. Required to use the Connect Account button for user-token OAuth flow."`
	ClientSecret string `wick:"secret;desc=Slack OAuth App Client Secret. Required for the OAuth token exchange when using Connect Account."`
	// TokenAccess is a read-only widget, not a stored value: the
	// token_access op renders who each token is and what it can do.
	TokenAccess string `wick:"html=token_access;desc=Who each stored token is, which one operations on this instance run as, and which operations each can run. Checked live with auth.test, token values are never shown."`

	// The four below are `hidden`: nobody has to fill them for Connect
	// Account to work, and four empty boxes on the credentials page read as
	// four things the operator forgot. Empty is the supported state — wick
	// then requests exactly the scopes its own operations need. Set one
	// through the config API (connector_set_config) or the DB on the rare
	// occasion it is wanted; the row is still seeded and still read by
	// c.Cfg, so only the form is skipped, not the behaviour.
	OAuthUserScopes string `wick:"key=oauth_user_scopes;hidden;desc=Override for the user scopes Connect Account asks Slack for, comma-separated. Empty means request exactly what this connector's operations need. Only worth setting when Slack answers invalid_scope, which means one of the requested scopes is not declared in the Slack app's User Token Scopes — narrowing the list to the declared ones unblocks the consent without a rebuild."`

	AppID                 string `wick:"key=app_id;hidden;desc=Slack App ID (A0...), from the app's Basic Information page — not the Client ID. Set it together with the two app-config tokens to have every Connect / Re-connect read the app's User Token Scopes from the manifest instead of deriving them."`
	AppConfigToken        string `wick:"key=app_config_token;hidden;secret;desc=App configuration token (xoxe.xoxp-...), from api.slack.com/apps → Your Apps → App Configuration Tokens. Only this token type can read the manifest — bot and user tokens answer missing_scope. Expires after 12 hours, and wick rotates it when the refresh token is set too."`
	AppConfigRefreshToken string `wick:"key=app_config_refresh_token;hidden;secret;desc=The refresh token (xoxe-1-...) issued alongside the configuration token. Without it the pair dies after 12 hours and scope lookup falls back to the derived list."`

	CustomAPIMode      string `wick:"group=Custom API|Governs the custom_api_call escape hatch — reaching Slack Web API methods this connector has no dedicated operation for. The operation itself is disabled by default; enable it on this page before these settings do anything.;dropdown=allowlist|all;default=allowlist;desc=Which Slack methods custom_api_call may reach. 'allowlist' permits only the methods listed below (recommended). 'all' permits every Slack Web API method."`
	CustomAPIAllowlist string `wick:"group=Custom API;kvlist=method;visible_when=custom_api_mode:allowlist;desc=Slack Web API method names custom_api_call may reach, one per row (e.g. emoji.list, pins.add, conversations.members). Supports a trailing * wildcard for prefixes: 'admin.*' allows every admin method. Ignored when mode is 'all'."`
	// AllowUsergroupWrite unlocks the user group write methods. A user
	// group is shared by the whole workspace and Slack has no per-group
	// scope, so they stay blocked whatever the mode or allowlist says.
	AllowUsergroupWrite bool `wick:"key=allow_usergroup_write;group=Custom API;desc=Let custom_api_call change user groups (usergroups.create, update, enable, disable, users.update). Off by default: a user group belongs to the whole workspace, so these methods stay blocked even in 'all' mode or behind an allowlist wildcard until this is checked."`
}

// ── Input structs ────────────────────────────────────────────────────

type ListChannelsInput struct {
	Types           string `wick:"desc=Comma-separated channel types: public_channel,private_channel,mpim,im. Default: public_channel,private_channel."`
	ExcludeArchived bool   `wick:"desc=Exclude archived channels. Default: true."`
	NameContains    string `wick:"desc=Optional case-insensitive substring filter on channel name (client-side)."`
	Limit           int    `wick:"desc=Max channels to return (1-1000). Default: 200."`
	Cursor          string `wick:"desc=Pagination cursor from a previous response."`
}

type SearchChannelsInput struct {
	Query           string `wick:"required;desc=Case-insensitive substring to match against channel names."`
	Types           string `wick:"desc=Comma-separated channel types. Default: public_channel,private_channel."`
	ExcludeArchived bool   `wick:"desc=Exclude archived channels. Default: true."`
	Limit           int    `wick:"desc=Max matches to return. Default: 50."`
}

type SearchMessagesInput struct {
	Query    string `wick:"required;desc=Slack search query (same syntax as the Slack search box, e.g. 'timeout in:#ops from:@someone')."`
	Count    int    `wick:"desc=Max results to return, one per thread (1-50). Default: 10."`
	After    string `wick:"desc=Only messages after this date, YYYY-MM-DD (exclusive, Slack's after: modifier)."`
	Channels string `wick:"desc=Optional allowlist of channel ids or names, comma-separated (e.g. C01ABC,ops-alerts). Results from any other channel are dropped."`
}

type GetChannelInfoInput struct {
	Channel           string `wick:"required;desc=Channel ID (C..., G..., D...) or #channel-name."`
	IncludeNumMembers bool   `wick:"desc=Include member count. Default: false."`
}

type GetChannelHistoryInput struct {
	Channel string `wick:"required;desc=Channel ID. Use list_channels to resolve names to IDs."`
	Limit   int    `wick:"desc=Max messages (1-1000). Default: 50."`
	Cursor  string `wick:"desc=Pagination cursor from previous response."`
	Oldest  string `wick:"desc=Inclusive start timestamp (Slack ts, e.g. 1700000000.000100)."`
	Latest  string `wick:"desc=Inclusive end timestamp."`
}

type GetThreadRepliesInput struct {
	Channel  string `wick:"required;desc=Channel ID containing the thread."`
	ThreadTS string `wick:"required;desc=Timestamp of the thread's parent message (e.g. 1700000000.000100)."`
	Limit    int    `wick:"desc=Max replies (1-1000). Default: 100."`
	Cursor   string `wick:"desc=Pagination cursor."`
}

type ListUsersInput struct {
	Limit          int    `wick:"desc=Max users per page (1-1000). Default: 200."`
	Cursor         string `wick:"desc=Pagination cursor."`
	IncludeDeleted bool   `wick:"desc=Include deactivated users. Default: false."`
}

type GetUserInfoInput struct {
	User string `wick:"required;desc=User ID (U... or W...)."`
}

type ListUsergroupMembersInput struct {
	Usergroup string `wick:"required;desc=User group ID (S...), e.g. from a <!subteam^S...> mention."`
}

type GetUserByEmailInput struct {
	Email string `wick:"required;email;desc=Email address registered to a workspace user."`
}

type GetPermalinkInput struct {
	Channel   string `wick:"required;desc=Channel ID where the message lives."`
	MessageTS string `wick:"required;desc=Timestamp of the target message."`
}

type SendMessageInput struct {
	Channel        string `wick:"required;desc=Channel ID, user ID (DM), or #channel-name."`
	Text           string `wick:"textarea;desc=Fallback / plain-text body. Required if Blocks is empty."`
	Blocks         string `wick:"textarea;desc=Optional Block Kit JSON array (string). When set, supersedes text rendering."`
	ThreadTS       string `wick:"desc=Parent message ts to reply in a thread."`
	ReplyBroadcast bool   `wick:"desc=When replying in a thread, also broadcast to the channel. Default: false."`
	UnfurlLinks    bool   `wick:"desc=Enable link unfurling. Default: true."`
	Mrkdwn         bool   `wick:"desc=Enable Slack markdown rendering. Default: true."`
	SessionID      string `wick:"desc=Optional. The current agent session_id (from your session context). When set, the 'Sent using @bot' footer names the bot that owns this session. Leave empty if unknown — the footer then falls back to the app name."`
}

type SendEphemeralInput struct {
	Channel  string `wick:"required;desc=Channel ID where the ephemeral will appear."`
	User     string `wick:"required;desc=User ID who will see the ephemeral message."`
	Text     string `wick:"textarea;desc=Plain-text body. Required if Blocks is empty."`
	Blocks   string `wick:"textarea;desc=Optional Block Kit JSON array (string)."`
	ThreadTS string `wick:"desc=Optional parent thread ts."`
}

type UpdateMessageInput struct {
	Channel   string `wick:"required;desc=Channel ID containing the message."`
	TS        string `wick:"required;desc=Timestamp of the message to edit."`
	Text      string `wick:"textarea;desc=New plain-text body."`
	Blocks    string `wick:"textarea;desc=New Block Kit JSON array (string)."`
	SessionID string `wick:"desc=Optional. The current agent session_id. When set, the 'Sent using @bot' footer names the bot that owns this session. Leave empty if unknown."`
}

type DeleteMessageInput struct {
	Channel string `wick:"required;desc=Channel ID containing the message."`
	TS      string `wick:"required;desc=Timestamp of the message to delete."`
}

type AddReactionInput struct {
	Channel string `wick:"required;desc=Channel ID containing the message."`
	TS      string `wick:"required;desc=Timestamp of the target message."`
	Name    string `wick:"required;desc=Emoji name without colons. Example: thumbsup, white_check_mark."`
}

type RemoveReactionInput struct {
	Channel string `wick:"required;desc=Channel ID containing the message."`
	TS      string `wick:"required;desc=Timestamp of the target message."`
	Name    string `wick:"required;desc=Emoji name without colons."`
}

type CreateCanvasInput struct {
	Title     string `wick:"desc=Optional title of the standalone canvas."`
	Markdown  string `wick:"textarea;desc=Optional initial canvas body in Slack-supported markdown."`
	ChannelID string `wick:"desc=Optional channel ID to add the standalone canvas as a channel tab with write access."`
}

type CreateChannelCanvasInput struct {
	ChannelID string `wick:"required;desc=Channel ID that will own the channel canvas."`
	Title     string `wick:"desc=Optional title of the channel canvas."`
	Markdown  string `wick:"textarea;desc=Optional initial canvas body in Slack-supported markdown."`
}

type EditCanvasInput struct {
	CanvasID  string `wick:"required;desc=Canvas ID (F...) to edit."`
	Operation string `wick:"dropdown=insert_at_end|insert_at_start|insert_after|insert_before|replace|delete|rename;default=insert_at_end;desc=Edit action. Section ID is required for insert_before, insert_after, and delete."`
	SectionID string `wick:"desc=Section ID returned by lookup_canvas_sections. Optional for replace, required for relative insertion and delete."`
	Markdown  string `wick:"textarea;desc=Markdown content for insert or replace, or new title for rename. Not used for delete."`
}

type LookupCanvasSectionsInput struct {
	CanvasID string `wick:"required;desc=Canvas ID (F...) to inspect."`
	Criteria string `wick:"required;textarea;desc=JSON criteria object, for example {\"section_types\":[\"any_header\"],\"contains_text\":\"Incident\"}."`
}

type SetCanvasAccessInput struct {
	CanvasID    string `wick:"required;desc=Standalone canvas ID (F...) to share."`
	AccessLevel string `wick:"dropdown=read|write|owner;default=read;desc=Access to grant. owner is valid only for user_ids."`
	ChannelIDs  string `wick:"desc=Comma-separated channel IDs to grant access. Cannot be combined with user_ids."`
	UserIDs     string `wick:"desc=Comma-separated user IDs to grant access. Cannot be combined with channel_ids."`
}

type ListFilesInput struct {
	Channel string `wick:"desc=Optional channel ID (C.../G.../D...) to only list files shared in that channel."`
	User    string `wick:"desc=Optional user ID (U...) to only list files created by that user."`
	TSFrom  string `wick:"desc=Optional inclusive lower bound on file creation time (Unix seconds, e.g. 1700000000)."`
	TSTo    string `wick:"desc=Optional inclusive upper bound on file creation time (Unix seconds)."`
	Types   string `wick:"desc=Comma-separated file type filter: all,spaces,snippets,images,gdocs,zips,pdfs. Default: all."`
	Limit   int    `wick:"desc=Max files per page (1-200). Default: 100."`
	Page    int    `wick:"desc=1-based page number (files.list is page-based, not cursor-based). Default: 1."`
}

// ── Lists (slackLists.*) ─────────────────────────────────────────────

type ListListsInput struct {
	Channel string `wick:"desc=Optional channel ID (C.../G...) to only return Lists shared in that channel."`
	User    string `wick:"desc=Optional user ID (U...) to only return Lists created by that user."`
	Limit   int    `wick:"desc=Max Lists per page (1-200). Default: 100."`
	Page    int    `wick:"desc=1-based page number (files.list is page-based, not cursor-based). Default: 1."`
}

type GetListInput struct {
	ListID string `wick:"required;desc=List ID (F...). Get it from list_lists or a Slack List URL."`
}

type ListListItemsInput struct {
	ListID   string `wick:"required;desc=List ID (F...) whose rows to read."`
	Limit    int    `wick:"desc=Max rows per page (1-1000). Default: 100."`
	Cursor   string `wick:"desc=Pagination cursor from a previous response."`
	Archived bool   `wick:"desc=Return archived rows instead of live ones. Default: false."`
}

type GetListItemInput struct {
	ListID string `wick:"required;desc=List ID (F...) containing the row."`
	ItemID string `wick:"required;desc=Row ID (Rec...) to fetch. Get it from list_list_items."`
}

type CreateListInput struct {
	Name        string `wick:"required;desc=Name of the new List."`
	Schema      string `wick:"textarea;desc=Optional column definitions as a JSON array, e.g. [{\"key\":\"title\",\"name\":\"Title\",\"type\":\"text\",\"is_primary_column\":true}]. Types: text, number, select, date, user, checkbox, email, phone, channel, rating, link, message, attachment, canvas, reference, created_by, last_edited_by, created_time, last_edited_time. Omit to let Slack pick defaults."`
	TodoMode    bool   `wick:"desc=Create the List in to-do mode, which pre-adds Completed, Assignee, and Due Date columns. Default: false."`
	CopyFrom    string `wick:"desc=Optional List ID (F...) to duplicate the schema from instead of passing schema."`
	CopyRecords bool   `wick:"desc=When copy_from is set, also copy that List's existing rows. Default: false."`
}

type CreateListItemInput struct {
	ListID        string `wick:"required;desc=List ID (F...) to add the row to."`
	InitialFields string `wick:"textarea;desc=Optional initial cell values as a JSON array, e.g. [{\"column_id\":\"Col012A3BCDE4\",\"rich_text\":[{\"type\":\"rich_text\",\"elements\":[]}]}]. Each entry needs column_id plus one value key matching the column type (rich_text, user, date, select, checkbox, number, email, phone, link, ...). Read the column IDs from get_list first."`
	ParentItemID  string `wick:"desc=Optional parent row ID (Rec...) to create this row as a subtask of it."`
	DuplicateFrom string `wick:"desc=Optional existing row ID (Rec...) to duplicate instead of passing initial_fields."`
}

type UpdateListItemInput struct {
	ListID string `wick:"required;desc=List ID (F...) containing the rows to update."`
	Cells  string `wick:"required;textarea;desc=JSON array of cells to write, e.g. [{\"row_id\":\"Rec018B8RR603\",\"column_id\":\"Col018AL7648J\",\"rich_text\":[...]}]. Each cell needs row_id, column_id, and one value key matching the column type. Read column IDs from get_list."`
}

type DeleteListItemInput struct {
	ListID string `wick:"required;desc=List ID (F...) containing the row."`
	ItemID string `wick:"required;desc=Row ID (Rec...) to delete. Not reversible."`
}

// ── Custom API escape hatch ──────────────────────────────────────────

type CustomAPICallInput struct {
	Method     string `wick:"required;desc=Slack Web API method name, exactly as documented, without the leading slash or base URL. Examples: emoji.list, pins.add, conversations.members, admin.users.list."`
	HTTPMethod string `wick:"dropdown=auto|get|post;default=auto;desc=Transport to use. 'auto' picks GET for read-shaped methods (.list, .info, .history, .replies, .members) and POST for everything else, which is right for nearly every Slack method."`
	Params     string `wick:"textarea;desc=Request arguments as a JSON object, e.g. {\"channel\":\"C12345\",\"limit\":50}. Sent as the query string on GET and as the JSON body on POST. Omit the token — the connector's own credential is attached automatically."`
}

type GetFileInfoInput struct {
	File string `wick:"required;desc=File ID (F...) to inspect. Get it from list_files or a message's files[]."`
}

type ReadFileInput struct {
	File     string `wick:"required;desc=File ID (F...) to download and read. The bot must be a member of a channel the file was shared in."`
	MaxBytes int    `wick:"desc=Refuse to download files larger than this many bytes. It can only lower wick's own limit (admin setting file_io.max_binary_mb, default 50 MB), which is also the default."`
	// SaveToArtifacts forces the artifacts/ path even for a small file.
	SaveToArtifacts bool `wick:"desc=Write the file to the agent session's artifacts/ folder and return only its path, even when it is small enough to return inline. Files over 2 MB (binary) or 256 KB (text) always go to artifacts/."`
}

type GetReactionsInput struct {
	Channel string `wick:"desc=Channel ID containing the target message. Required when reading reactions on a message (with ts). Omit when reading a file's reactions (use file)."`
	TS      string `wick:"desc=Timestamp of the target message. Pair with channel. Omit when reading a file's reactions."`
	File    string `wick:"desc=File ID (F...) to read reactions on. Use instead of channel+ts."`
	Full    bool   `wick:"desc=Return the full list of reacting user IDs per emoji (not just the count). Default: false."`
}

type UploadFileInput struct {
	Filename       string `wick:"desc=Filename for the upload (e.g. report.pdf, diagram.png). Slack infers the file type from the extension. Optional with path (it defaults to that file's base name). Required with content or content_base64."`
	Path           string `wick:"desc=Absolute path to a file on the wick host to upload — the way to send a PDF, image, or archive. Must sit inside wick's agents dir (session, project, and workspace files) — anything outside is refused. Mutually exclusive with content and content_base64."`
	Content        string `wick:"textarea;desc=File content as a UTF-8 string, for text files. Use path or content_base64 for binary. Mutually exclusive with path and content_base64."`
	ContentBase64  string `wick:"textarea;desc=File content as base64 — arbitrary bytes held inline (PDF, image, archive) instead of read from disk. Mutually exclusive with path and content."`
	ChannelID      string `wick:"desc=Channel ID (C...) to share the file to after upload. Omit to upload without sharing."`
	Title          string `wick:"desc=Optional display title shown in Slack. Defaults to filename when omitted."`
	ThreadTS       string `wick:"desc=Parent message ts to share the file into a thread. Requires channel_id."`
	InitialComment string `wick:"textarea;desc=Optional message text to accompany the file when shared to a channel."`
}

// Meta returns the static metadata block for this connector.
func Meta() connector.Meta {
	return connector.Meta{
		Key:         Key,
		Name:        "Slack",
		Description: "Read channels, threads, and users; send, edit, and delete messages; manage reactions and canvases on Slack via the Web API.",
		Icon:        "💬",
	}
}

// Operations returns the LLM-callable actions for this connector,
// grouped into titled categories for the admin UI.
func Operations() []connector.Category {
	return []connector.Category{
		connector.Cat("Channels", "List, search, and inspect channels, history, and threads.",
			connector.Op(
				"list_channels",
				"List Channels",
				"List channels visible to the bot. Returns id, name, is_private, is_archived, topic, purpose, and pagination cursor.",
				ListChannelsInput{},
				listChannels,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"channels":          "Array of channel objects: id, name, is_private, is_archived, topic, purpose, num_members.",
						"response_metadata": "Pagination wrapper. response_metadata.next_cursor non-empty = call again with cursor.",
					},
					Quirks: []string{
						"types defaults to public_channel,private_channel. Add mpim,im to include group DMs and DMs.",
						"exclude_archived defaults true — flip to false when auditing/restoring.",
						"name_contains is applied client-side after Slack returns the page; if your match is in a later page it won't surface without paginating.",
						"Slack caps the per-call result at 1000. Use cursor for the next page.",
					},
					PairWith:     []string{"connector:slack.search_channels", "connector:slack.get_channel_info"},
					OutputSample: `{"ok":true,"channels":[{"id":"C12345","name":"general","is_private":false,"is_archived":false}],"response_metadata":{"next_cursor":""}}`,
				},
			),
			connector.Op(
				"search_channels",
				"Search Channels by Name",
				"Find channels whose name contains the query (case-insensitive). Returns up to {limit} matches with id, name, is_private.",
				SearchChannelsInput{},
				searchChannels, wickdocs.Docs{},
			),
			connector.Op(
				"search_messages",
				"Search Messages",
				"Search messages across channels (needs a USER token; bot tokens cannot search). Read only. Returns one compact hit per thread: channel id/name, date, thread permalink, text cut to 300 chars. Direct and group-direct messages are always dropped.",
				SearchMessagesInput{},
				searchMessages,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"query":   "The query sent to Slack, after: modifier included.",
						"total":   "Total matches Slack reported before filtering.",
						"results": "Array of {channel_id, channel, ts, date (RFC3339 UTC), user, permalink, text}; newest first, one per thread.",
					},
					Quirks: []string{
						"Needs the search:read scope, which only user tokens carry: run it as a connected account (op@account), not the bot.",
						"DMs and group DMs are dropped on the server side; they never reach the caller.",
						"Several matches in the same thread collapse into the newest one; permalink points at that message inside the thread.",
					},
					PairWith:     []string{"connector:slack.get_thread_replies"},
					InputSample:  `{"query":"timeout","count":10,"after":"2026-01-01","channels":"C01TESTCHAN"}`,
					OutputSample: `{"query":"timeout after:2026-01-01","total":3,"results":[{"channel_id":"C01TESTCHAN","channel":"ops","ts":"1767225600.000100","date":"2026-01-01T00:00:00Z","user":"U01TESTUSER","permalink":"https://acme.slack.com/archives/C01TESTCHAN/p1767225600000100","text":"request timeout on ..."}]}`,
				},
			),
			connector.Op(
				"get_channel_info",
				"Get Channel Info",
				"Return metadata for a single channel: id, name, is_private, is_archived, topic, purpose, creator, created.",
				GetChannelInfoInput{},
				getChannelInfo, wickdocs.Docs{},
			),
			connector.Op(
				"get_channel_history",
				"Get Channel History",
				"Read recent messages in a channel. Returns ts, user, text, thread_ts, reply_count, reactions, and pagination cursor.",
				GetChannelHistoryInput{},
				getChannelHistory,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"messages":          "Array of message objects (ts, user, text, thread_ts, reply_count, reactions).",
						"response_metadata": "Pagination wrapper. response_metadata.next_cursor non-empty = more pages.",
						"has_more":          "True when older messages exist beyond the current page.",
					},
					Quirks: []string{
						"oldest / latest are INCLUSIVE Slack ts strings (e.g. \"1700000000.000100\"), not RFC3339.",
						"Default limit 50, max 1000. For long ranges paginate with cursor instead of bumping limit.",
						"Returns ONLY top-level messages — threaded replies need get_thread_replies on the parent ts.",
						"Requires channels:history (public), groups:history (private), or im:history / mpim:history depending on channel type.",
					},
					PairWith:     []string{"connector:slack.get_thread_replies", "connector:slack.get_permalink"},
					InputSample:  `{"channel":"C12345","limit":50,"oldest":"1700000000.000000"}`,
					OutputSample: `{"ok":true,"messages":[{"ts":"1700001234.005600","user":"U02ABCDEF","text":"hello","thread_ts":"1700001234.005600","reply_count":3}],"has_more":false,"response_metadata":{"next_cursor":""}}`,
				},
			),
			connector.Op(
				"get_thread_replies",
				"Get Thread Replies",
				"Read all replies under a parent message thread. Returns parent + replies (ts, user, text, reactions) and pagination cursor.",
				GetThreadRepliesInput{},
				getThreadReplies, wickdocs.Docs{},
			),
		),
		connector.Cat("Users", "Look up workspace members by id or email.",
			connector.Op(
				"list_users",
				"List Users",
				"List workspace members. Returns id, name, real_name, email, is_bot, is_admin, deleted, and pagination cursor.",
				ListUsersInput{},
				listUsers,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"members":           "Array of user objects (id, name, real_name, profile.email, is_bot, is_admin, deleted).",
						"response_metadata": "Pagination wrapper — response_metadata.next_cursor.",
					},
					Quirks: []string{
						"Slack returns deactivated users by default — set include_deleted=false-ish via custom filter in your workflow if you don't want them.",
						"Email visibility requires users:read.email scope. Without it the email field is empty.",
						"Tier-2 rate limit — paginate, don't tight-loop.",
					},
					PairWith:     []string{"connector:slack.get_user_info", "connector:slack.get_user_by_email"},
					OutputSample: `{"ok":true,"members":[{"id":"U02ABCDEF","name":"yoga","real_name":"Yoga Setiawan","profile":{"email":"yoga@example.com"},"is_bot":false,"deleted":false}],"response_metadata":{"next_cursor":""}}`,
				},
			),
			connector.Op(
				"get_user_info",
				"Get User Info",
				"Return profile for a single user id: id, name, real_name, email, is_bot, is_admin, deleted.",
				GetUserInfoInput{},
				getUserInfo, wickdocs.Docs{},
			),
			connector.Op(
				"list_usergroup_members",
				"List User Group Members",
				"Return the user ids in a Slack user group (S...). Read only. Use it to check whether someone belongs to a team handle such as @ops.",
				ListUsergroupMembersInput{},
				listUsergroupMembers,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"usergroup": "The user group id asked for (echo).",
						"users":     "Array of member user ids (U...).",
					},
					Quirks: []string{
						"Needs the usergroups:read scope on the token.",
						"A disabled user group returns an empty list.",
					},
					PairWith:     []string{"connector:slack.get_user_info"},
					InputSample:  `{"usergroup":"S01TESTGRP"}`,
					OutputSample: `{"usergroup":"S01TESTGRP","users":["U01TESTUSER"]}`,
				},
			),
			connector.Op(
				"get_user_by_email",
				"Get User by Email",
				"Resolve a workspace user by their email address. Returns the same shape as get_user_info.",
				GetUserByEmailInput{},
				getUserByEmail,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"user": "Single user object (id, name, real_name, profile.email, is_bot, is_admin, deleted). Empty when no match.",
					},
					Quirks: []string{
						"Requires users:read.email scope.",
						"Slack returns users_not_found when no workspace member uses that exact email — wick surfaces the error verbatim.",
						"Email is matched case-insensitively but must be the FULL address (no aliasing).",
					},
					PairWith:     []string{"connector:slack.get_user_info", "channel:slack.open_dm"},
					InputSample:  `{"email":"yoga@example.com"}`,
					OutputSample: `{"ok":true,"user":{"id":"U02ABCDEF","name":"yoga","real_name":"Yoga Setiawan","profile":{"email":"yoga@example.com"},"is_bot":false}}`,
				},
			),
		),
		connector.Cat("Messaging", "Send, edit, delete messages, manage reactions, and share files.",
			connector.Op(
				"get_permalink",
				"Get Message Permalink",
				"Return the permalink URL for a message ts in a channel.",
				GetPermalinkInput{},
				getPermalink, wickdocs.Docs{},
			),
			connector.OpDestructive(
				"send_message",
				"Send Message",
				"Post a message to a channel, DM, or thread. Returns the posted message ts and channel id. Idempotent only if the caller dedupes upstream.",
				SendMessageInput{},
				sendMessage,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"ok":      "Slack API success flag. False means the request reached Slack but the post was rejected.",
						"channel": "Channel ID the message landed in (C…/D…/G…). Resolved from #name input server-side.",
						"ts":      "Slack message timestamp / message ID. Pass to update_message, delete_message, get_permalink, add_reaction, or as thread_ts for follow-ups.",
						"message": "Echoed payload Slack accepted, including normalised text/blocks. Useful for audit fixtures.",
					},
					TemplateableFields: []string{"channel", "text", "blocks", "thread_ts"},
					Quirks: []string{
						"channel accepts: channel ID (C…), DM ID (D…), user ID (U…) for an auto-opened DM, or #channel-name (resolved server-side). #name fails when the bot isn't already a member.",
						"When blocks is set it OVERRIDES text for rendering, but Slack still requires a non-empty text for notifications. Always set both.",
						"thread_ts must be the PARENT message's ts. Replying to a reply still uses the root ts.",
						"reply_broadcast only does anything when thread_ts is set. With it true, the threaded reply also fans out to the main channel.",
						"Rate limit: 1 msg/sec per channel for posting. Bursts beyond that get queued then 429'd.",
					},
					PairWith: []string{
						"connector:slack.update_message",
						"connector:slack.delete_message",
						"connector:slack.add_reaction",
						"channel:slack.send_message",
					},
					CommonPitfalls: []string{
						"Don't put both text and blocks as templates and forget to {{jsonEscape}} text inside blocks — unescaped quotes break the JSON.",
						"Don't pass channel: \"#name\" expecting Slack to auto-invite the bot — name resolution succeeds only when the bot is already a member.",
						"Don't reuse a stored ts across days for thread_ts on a high-volume channel — Slack purges old thread state.",
					},
					InputSample:  `{"channel":"#alerts","text":"New ticket from U12345: payment refund issue","thread_ts":"1700000000.000100"}`,
					OutputSample: `{"ok":true,"channel":"C12345","ts":"1700001234.005600","message":{"text":"New ticket from U12345: payment refund issue","user":"UBOT01","ts":"1700001234.005600"}}`,
					Examples: []wickdocs.Example{
						{
							Name: "simple_send",
							Body: `- id: notify
  type: connector
  module: slack
  op: send_message
  arg_modes:
    text: expression
  args:
    channel: "#alerts"
    text: "New ticket from {{.Node.trigger.payload.user}}: {{.Node.trigger.payload.text}}"`,
						},
						{
							Name: "thread_reply",
							Body: `- id: reply
  type: connector
  module: slack
  op: send_message
  arg_modes:
    channel: expression
    text: expression
    thread_ts: expression
  args:
    channel: '{{.Node.trigger.payload.channel_id}}'
    thread_ts: '{{.Node.trigger.payload.thread}}'
    text: "Got it — looking into this now."`,
						},
						{
							Name: "with_blocks",
							Body: `- id: alert
  type: connector
  module: slack
  op: send_message
  args:
    channel: "#alerts"
    text: "Service down — payments-api"
    blocks: |
      [
        {"type":"header","text":{"type":"plain_text","text":":rotating_light: Service down"}},
        {"type":"section","fields":[
          {"type":"mrkdwn","text":"*Service:*\npayments-api"},
          {"type":"mrkdwn","text":"*Region:*\nap-southeast-1"}
        ]},
        {"type":"actions","elements":[
          {"type":"button","text":{"type":"plain_text","text":"Open runbook"},"url":"https://example.com/runbook"}
        ]}
      ]`,
						},
					},
				},
			),
			connector.OpDestructive(
				"send_ephemeral",
				"Send Ephemeral Message",
				"Post a message visible only to {user} in {channel}. Returns the message ts.",
				SendEphemeralInput{},
				sendEphemeral, wickdocs.Docs{},
			),
			connector.OpDestructive(
				"update_message",
				"Update Message",
				"Edit a previously-sent message identified by ts. Returns the new ts and text.",
				UpdateMessageInput{},
				updateMessage,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"ok":      "True on success.",
						"channel": "Channel ID (echo).",
						"ts":      "Edited message ts (matches input).",
						"text":    "Echoed new text.",
					},
					TemplateableFields: []string{"channel", "ts", "text", "blocks"},
					Quirks: []string{
						"Can only edit messages the bot itself posted. Other authors' messages return cant_update_message.",
						"Doesn't work on ephemerals — use respond_url with replace_original.",
						"blocks REPLACES the entire block set. Pass full new state, not a diff.",
					},
					PairWith:     []string{"connector:slack.send_message", "connector:slack.delete_message"},
					InputSample:  `{"channel":"C12345","ts":"1700001234.005600","text":"Resolved. Thanks!"}`,
					OutputSample: `{"ok":true,"channel":"C12345","ts":"1700001234.005600","text":"Resolved. Thanks!"}`,
				},
			),
			connector.OpDestructive(
				"delete_message",
				"Delete Message",
				"Permanently delete a message by ts. Not reversible.",
				DeleteMessageInput{},
				deleteMessage, wickdocs.Docs{},
			),
			connector.OpDestructive(
				"add_reaction",
				"Add Reaction",
				"Add an emoji reaction to a message. Emoji name is unprefixed (e.g. 'thumbsup').",
				AddReactionInput{},
				addReaction,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"ok": "True on success or already_reacted.",
					},
					TemplateableFields: []string{"channel", "ts", "name"},
					Quirks: []string{
						"name is the emoji shortname WITHOUT colons (\"thumbsup\", not \":thumbsup:\").",
						"Idempotent: re-adding the same reaction errors with already_reacted — wrap with on_failure: skip if you don't want to fail the workflow.",
						"Requires reactions:write scope.",
					},
					PairWith:     []string{"connector:slack.remove_reaction"},
					InputSample:  `{"channel":"C12345","ts":"1700001234.005600","name":"white_check_mark"}`,
					OutputSample: `{"ok":true}`,
				},
			),
			connector.OpDestructive(
				"remove_reaction",
				"Remove Reaction",
				"Remove an emoji reaction previously added by the bot.",
				RemoveReactionInput{},
				removeReaction, wickdocs.Docs{},
			),
			connector.Op(
				"get_reactions",
				"Get Reactions",
				"Read the reactions already on a message (channel+ts) or a file. Returns each emoji name, count, and (with full=true) the reacting user IDs.",
				GetReactionsInput{},
				getReactions,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"reactions": "Array of {name, count, users}. name is the emoji shortname without colons; users is populated only when full=true.",
					},
					Quirks: []string{
						"Requires reactions:read scope (distinct from reactions:write used by add/remove).",
						"Target EITHER a message (channel + ts) OR a file (file) — not both.",
						"users is capped by Slack; large reaction sets truncate the user list even with full=true.",
					},
					PairWith:    []string{"connector:slack.add_reaction", "connector:slack.get_channel_history"},
					InputSample: `{"channel":"C12345","ts":"1700001234.005600","full":true}`,
				},
			),
			connector.OpDestructive(
				"upload_file",
				"Upload File",
				"Upload a file to Slack via the v2 upload API, then optionally share it to a channel or thread. Send it from disk with path (any type — PDF, image, archive), inline bytes with content_base64, or text with content. Requires files:write scope.",
				UploadFileInput{},
				uploadFile,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"file_id":   "Slack file ID (F...).",
						"name":      "Filename as stored by Slack.",
						"title":     "Display title shown in Slack.",
						"permalink": "Permanent link to the file in the Slack UI.",
						"channel":   "Channel ID the file was shared to (only present when channel_id was provided).",
					},
					TemplateableFields: []string{"filename", "path", "content", "content_base64", "channel_id", "thread_ts", "title", "initial_comment"},
					Quirks: []string{
						"Exactly one of path, content_base64, or content. path is the one to reach for with binary files — content is UTF-8 text only.",
						"path must be absolute AND inside the agents dir. Anything outside is refused, so copy the file there first.",
						"<agents-dir> in the sample is <data-dir>/agents — by default ~/.<app>/agents, where <app> is the configured app name (wick.yml `name:`, default \"wick\"), so do not paste \".wick\" literally. When a path is rejected the error names the resolved root.",
						"filename is optional with path (it defaults to that file's base name) but required with content / content_base64.",
						"Uses Slack v2 upload API (files.getUploadURLExternal + files.completeUploadExternal). The legacy files.upload is deprecated.",
						"Slack determines the file type from the filename extension — choose the extension carefully.",
						"Omitting channel_id uploads the file without sharing it.",
						"Requires files:write scope.",
					},
					PairWith:    []string{"connector:slack.send_message", "connector:slack.read_file"},
					InputSample: `{"path":"<agents-dir>/projects/p1/files/report.pdf","channel_id":"C12345","initial_comment":"laporan minggu ini"}`,
				},
			),
		),
		connector.Cat("Files", "List, inspect, and read files shared in Slack. Reading downloads the bytes with the bot token.",
			connector.Op(
				"list_files",
				"List Files",
				"List files visible to the bot, optionally filtered by channel, user, time range, or type. Returns id, name, mimetype, size, and permalinks with page-based pagination.",
				ListFilesInput{},
				listFiles,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"files":  "Array of file objects (id, name, title, mimetype, filetype, size, user, created, channels, url_private_download, permalink).",
						"paging": "Page wrapper: {count, total, page, pages}. page < pages = call again with page+1.",
					},
					Quirks: []string{
						"Requires files:read scope.",
						"Pagination is PAGE-based (page/pages), not cursor-based like the channel/user ops.",
						"channel filters to files shared into that channel; user filters by uploader. Combine both to narrow.",
						"ts_from / ts_to are Unix SECONDS (e.g. 1700000000), not Slack message ts strings.",
					},
					PairWith:    []string{"connector:slack.get_file_info", "connector:slack.read_file"},
					InputSample: `{"channel":"C12345","types":"images","limit":50}`,
				},
			),
			connector.Op(
				"get_file_info",
				"Get File Info",
				"Return metadata for a single file id: name, title, mimetype, filetype, size, user, created, channels shared into, and download/permalink URLs. Does not download the bytes.",
				GetFileInfoInput{},
				getFileInfo,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"file": "Single file object (id, name, title, mimetype, filetype, size, user, created, channels, url_private_download, permalink, is_external).",
					},
					Quirks: []string{
						"Requires files:read scope.",
						"url_private_download is auth-gated — a plain GET returns Slack's login HTML. Use read_file to fetch the bytes with the bot token.",
					},
					PairWith:    []string{"connector:slack.read_file", "connector:slack.list_files"},
					InputSample: `{"file":"F0123ABCD"}`,
				},
			),
			connector.Op(
				"read_file",
				"Read File",
				"Download a file's contents with the bot token. Small files come back inline: text as a UTF-8 string, binary (images, PDFs) base64-encoded with their mimetype. This is what makes shared screenshots and attachments readable. Binary files over 2 MB, text over 256 KB, or any file with save_to_artifacts=true are written to the agent session's artifacts/ folder instead and only the path comes back (file.path) — pass that path to upload ops that take one.",
				ReadFileInput{},
				readFile,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"file_id":        "File ID that was read.",
						"name":           "Filename as stored by Slack.",
						"mimetype":       "Slack-reported mimetype (e.g. image/png, text/plain).",
						"size":           "Byte length of the downloaded content.",
						"is_text":        "True when content was returned as a UTF-8 string; false when base64.",
						"content":        "UTF-8 file text — present only when is_text is true.",
						"content_base64": "Base64-encoded bytes — present only when is_text is false (binary/image) and the file was returned inline.",
						"file":           "Present instead of content/content_base64 when the file went to artifacts/: {path, format, bytes}, path relative to the session folder (e.g. artifacts/clip.mp4).",
					},
					Quirks: []string{
						"Requires files:read scope AND the bot must be in a channel the file was shared to — otherwise Slack returns HTML login page bytes, not the file.",
						"Downloads via url_private_download with Authorization: Bearer <bot token>. files.info alone is not enough; the URL is auth-gated.",
						"Refuses files over wick's admin limit (setting file_io.max_binary_mb, default 50 MB) or a lower max_bytes, from Slack's reported size before downloading. A larger max_bytes does not raise the admin limit.",
						"Inline up to 2 MB binary / 256 KB text; anything larger goes to artifacts/ so a big video never travels through the MCP connection. artifacts/ needs an agent session.",
						"Binary files go to artifacts/ only for the types the admin allows (setting file_io.allowed_formats, by default png, jpg, jpeg, gif, webp, pdf, mp4, mov, webm, mp3, ogg, wav, zip, docx, xlsx, pptx). Scripts and executables are always refused. Big text files keep a csv/tsv/json/ndjson/txt extension and are saved as .txt otherwise.",
						"Text detection is by mimetype (text/*, application/json, application/xml, and a few known text subtypes). Everything else returns base64.",
					},
					PairWith:    []string{"connector:slack.get_file_info", "connector:slack.list_files"},
					InputSample: `{"file":"F0123ABCD"}`,
				},
			),
		),
		connector.Cat("Lists", "Read and write Slack Lists — the structured, spreadsheet-like records behind slackLists.*. A List is a file (F...) holding typed columns and rows.",
			connector.Op(
				"list_lists",
				"List Lists",
				"Enumerate the Slack Lists visible to the token, optionally filtered by channel or creator. Returns each List's id, title, creator, and permalink.",
				ListListsInput{},
				listLists,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"lists":  "Array of List objects: id (F...), name, title, user (creator), created, permalink, channels.",
						"paging": "Page wrapper: {count, total, page, pages}. page < pages = call again with page+1.",
					},
					Quirks: []string{
						"Slack has no slackLists.list method — Lists are files, so discovery goes through files.list with types=lists. That means this op needs files:read, not lists:read.",
						"Pagination is PAGE-based (page/pages), not cursor-based like list_list_items.",
						"Lists are a paid-plan feature. On free workspaces this returns an empty set.",
					},
					PairWith:     []string{"connector:slack.get_list", "connector:slack.list_list_items"},
					InputSample:  `{"channel":"C12345","limit":50}`,
					OutputSample: `{"ok":true,"lists":[{"id":"F1234567","name":"Sprint Board","user":"U02ABCDEF","created":1758744346}],"paging":{"count":1,"total":1,"page":1,"pages":1}}`,
				},
			),
			connector.Op(
				"get_list",
				"Get List",
				"Return a List's metadata and column schema. Read this first — the column IDs it returns are what create_list_item and update_list_item need.",
				GetListInput{},
				getList,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"list": "List object: id, title, and list_metadata.schema — an array of columns, each with id (Col...), key, name, and type.",
					},
					Quirks: []string{
						"Requires lists:read scope.",
						"Cells are addressed by the column's id (Col...), not its key or name. Always resolve IDs here before writing.",
					},
					PairWith:     []string{"connector:slack.list_list_items", "connector:slack.update_list_item"},
					InputSample:  `{"list_id":"F1234567"}`,
					OutputSample: `{"ok":true,"list":{"id":"F1234567","title":"Sprint Board","list_metadata":{"schema":[{"id":"Col018AL7648J","key":"title","name":"Title","type":"text"}]}}}`,
				},
			),
			connector.Op(
				"list_list_items",
				"List List Items",
				"Read the rows of a List. Returns each row's id, creator, timestamps, and field values, with a pagination cursor.",
				ListListItemsInput{},
				listListItems,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"items":             "Array of row objects: id (Rec...), list_id, date_created, created_by, updated_by, fields[].",
						"response_metadata": "Pagination wrapper. response_metadata.next_cursor non-empty = call again with cursor.",
					},
					Quirks: []string{
						"Requires lists:read scope.",
						"fields[] carries column_id plus one value key named after the column type — a text column returns text, a user column returns user, and so on. There is no fixed value key.",
						"archived=true returns archived rows INSTEAD of live ones, not in addition to them.",
					},
					PairWith:     []string{"connector:slack.get_list", "connector:slack.get_list_item"},
					InputSample:  `{"list_id":"F1234567","limit":100}`,
					OutputSample: `{"ok":true,"items":[{"id":"Rec018B8X2B3M","list_id":"F1234567","date_created":1758744346,"created_by":"W0AB1CDE2","fields":[{"key":"rich_text_notes","column_id":"Col018B8C91TM","text":"Onboard new hire"}]}],"response_metadata":{"next_cursor":""}}`,
				},
			),
			connector.Op(
				"get_list_item",
				"Get List Item",
				"Return one row of a List by id, along with the parent List's schema and any subtasks.",
				GetListItemInput{},
				getListItem,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"list":     "Parent List object including list_metadata.schema.",
						"record":   "The requested row: id, list_id, date_created, fields[].",
						"subtasks": "Array of child rows created with parent_item_id pointing at this row.",
					},
					Quirks: []string{
						"Requires lists:read scope.",
						"Returns the row under the key `record`, not `item` — create_list_item returns `item`. The shapes differ between the two ops.",
					},
					PairWith:    []string{"connector:slack.list_list_items", "connector:slack.update_list_item"},
					InputSample: `{"list_id":"F1234567","item_id":"Rec014K005UQJ"}`,
				},
			),
			connector.OpDestructive(
				"create_list",
				"Create List",
				"Create a new Slack List, optionally with an explicit column schema, in to-do mode, or duplicated from an existing List.",
				CreateListInput{},
				createList,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"list_id":       "ID of the new List (F...).",
						"list_metadata": "Contains schema[] — the created columns with their generated ids (Col...). Keep these to write rows.",
					},
					TemplateableFields: []string{"name", "schema"},
					Quirks: []string{
						"Requires lists:write scope, and Lists are a paid-plan feature.",
						"schema must be a JSON ARRAY of column objects. Exactly one column should carry is_primary_column: true.",
						"todo_mode and an explicit schema are additive — to-do mode appends Completed, Assignee, and Due Date on top of the columns given.",
						"copy_from duplicates the source List's schema; pass copy_records to bring its rows across too.",
					},
					PairWith:    []string{"connector:slack.create_list_item", "connector:slack.get_list"},
					InputSample: `{"name":"Sprint Board","schema":"[{\"key\":\"title\",\"name\":\"Title\",\"type\":\"text\",\"is_primary_column\":true},{\"key\":\"status\",\"name\":\"Status\",\"type\":\"select\"}]"}`,
				},
			),
			connector.OpDestructive(
				"create_list_item",
				"Create List Item",
				"Add a row to a List, optionally pre-filled with cell values, as a subtask of another row, or duplicated from an existing row.",
				CreateListItemInput{},
				createListItem,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"item": "The created row: id (Rec...), list_id, date_created, created_by, fields[].",
					},
					TemplateableFields: []string{"list_id", "initial_fields", "parent_item_id"},
					Quirks: []string{
						"Requires lists:write scope.",
						"initial_fields entries are keyed by column_id (Col...), not by column name — call get_list first to resolve them.",
						"The value key inside each entry must match the column's type: a text column takes rich_text, a user column takes user, a date column takes date.",
						"Omitting initial_fields creates an empty row, which is valid — fill it later with update_list_item.",
					},
					PairWith:    []string{"connector:slack.get_list", "connector:slack.update_list_item"},
					InputSample: `{"list_id":"F1234567","initial_fields":"[{\"column_id\":\"Col018AL7648J\",\"rich_text\":[{\"type\":\"rich_text\",\"elements\":[{\"type\":\"rich_text_section\",\"elements\":[{\"type\":\"text\",\"text\":\"Onboard new hire\"}]}]}]}]"}`,
				},
			),
			connector.OpDestructive(
				"update_list_item",
				"Update List Item",
				"Write cell values into one or more rows of a List. Each cell targets a row id and a column id.",
				UpdateListItemInput{},
				updateListItem,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"ok": "True on success. Slack returns no row payload — re-read with get_list_item to see the result.",
					},
					TemplateableFields: []string{"list_id", "cells"},
					Quirks: []string{
						"Requires lists:write scope.",
						"cells is a JSON ARRAY and may span several rows in one call — it is not limited to a single row.",
						"Each cell needs row_id, column_id, and one value key matching the column type. Set row_id_to_create: true to have Slack create the row instead of updating one.",
						"The response is a bare {\"ok\":true} with no echo of what was written.",
					},
					PairWith:    []string{"connector:slack.get_list", "connector:slack.get_list_item"},
					InputSample: `{"list_id":"F1234567","cells":"[{\"row_id\":\"Rec018B8RR603\",\"column_id\":\"Col018AL7648J\",\"rich_text\":[{\"type\":\"rich_text\",\"elements\":[{\"type\":\"rich_text_section\",\"elements\":[{\"type\":\"text\",\"text\":\"Done\"}]}]}]}]"}`,
				},
			),
			connector.OpDestructive(
				"delete_list_item",
				"Delete List Item",
				"Permanently delete a row from a List. Not reversible.",
				DeleteListItemInput{},
				deleteListItem,
				wickdocs.Docs{
					Quirks: []string{
						"Requires lists:write scope.",
						"Deleting a parent row also removes its subtasks.",
					},
					PairWith:    []string{"connector:slack.list_list_items"},
					InputSample: `{"list_id":"F1234567","item_id":"Rec1234567"}`,
				},
			),
		),
		connector.Cat("Custom", "Escape hatch for Slack Web API methods this connector has no dedicated operation for. Disabled by default — enable it here when you need a method that is not listed above.",
			connector.OpDestructive(
				"custom_api_call",
				"Custom API Call",
				"Call any Slack Web API method by name with a JSON parameter object, using this connector's own token. Use this when the method you need has no dedicated operation above — for example emoji.list, pins.add, or conversations.members. Prefer a dedicated operation when one exists: those validate inputs and return a tidied shape, while this returns Slack's raw response. Which methods are reachable is governed by the Custom API settings on this connector's page.",
				CustomAPICallInput{},
				customAPICall,
				wickdocs.Docs{
					OutputShape: map[string]string{
						"method":   "The Slack method that was called (echo).",
						"http":     "Transport actually used, GET or POST, after resolving http_method=auto.",
						"response": "Slack's raw, unshaped response body for that method. The shape is whatever Slack documents — this op does not normalise it.",
					},
					TemplateableFields: []string{"method", "params"},
					Quirks: []string{
						"Disabled by default. An admin must enable the operation on the connector page before it can run at all.",
						"Reachable methods are governed by custom_api_mode: 'allowlist' (default) permits only the methods in custom_api_allowlist; 'all' permits every method. A blocked call fails with the reason and the allowlist contents.",
						"Allowlist entries support a trailing * wildcard, so 'admin.*' covers every admin method.",
						"User group writes (usergroups.create, update, enable, disable, users.update) are blocked in every mode until allow_usergroup_write is checked on the connector page; usergroups.list stays reachable through the allowlist.",
						"Never pass token in params — the connector attaches its own credential, and a token key in params is rejected.",
						"The token still bounds what is possible: a method needing a scope the token lacks fails with Slack's missing_scope error no matter what the allowlist says.",
						"Responses are returned verbatim, so a method returning a large payload lands in the agent's context unshaped. Pass a limit in params for .list methods.",
						"http_method=auto picks GET for .list/.info/.history/.replies/.members and POST otherwise, which matches Slack's own convention.",
					},
					CommonPitfalls: []string{
						"Don't reach for this when a dedicated op exists — send_message validates and appends the footer, chat.postMessage through here does neither.",
						"Don't pass params as a JSON array or a bare string. Slack arguments are always a JSON object.",
					},
					PairWith:     []string{"connector:slack.list_channels", "connector:slack.send_message"},
					InputSample:  `{"method":"conversations.members","params":"{\"channel\":\"C12345\",\"limit\":100}"}`,
					OutputSample: `{"method":"conversations.members","http":"GET","response":{"ok":true,"members":["U02ABCDEF"],"response_metadata":{"next_cursor":""}}}`,
					Examples: []wickdocs.Example{
						{
							Name: "list_custom_emoji",
							Body: `- id: emoji
  type: connector
  module: slack
  op: custom_api_call
  args:
    method: emoji.list`,
						},
						{
							Name: "pin_a_message",
							Body: `- id: pin
  type: connector
  module: slack
  op: custom_api_call
  arg_modes:
    params: expression
  args:
    method: pins.add
    params: '{"channel":"{{.Node.trigger.payload.channel_id}}","timestamp":"{{.Node.trigger.payload.ts}}"}'`,
						},
					},
				},
			),
		),
		connector.Cat("Canvases", "Create, edit, inspect, and share Slack canvases.",
			connector.OpDestructive(
				"create_canvas",
				"Create Canvas",
				"Create a standalone Slack canvas, optionally pre-filled with markdown and added as a channel tab.",
				CreateCanvasInput{},
				createCanvas,
				wickdocs.Docs{
					TemplateableFields: []string{"title", "markdown", "channel_id"},
					Quirks: []string{
						"Requires canvases:write scope.",
						"On free Slack teams, channel_id is required because non-tabbed standalone canvases cannot be created.",
						"Use set_canvas_access to share a standalone canvas after creation.",
					},
					PairWith: []string{"connector:slack.set_canvas_access", "connector:slack.send_message"},
				},
			),
			connector.OpDestructive(
				"create_channel_canvas",
				"Create Channel Canvas",
				"Create the dedicated canvas for a channel, optionally pre-filled with markdown.",
				CreateChannelCanvasInput{},
				createChannelCanvas,
				wickdocs.Docs{
					TemplateableFields: []string{"channel_id", "title", "markdown"},
					Quirks: []string{
						"Each channel can have only one channel canvas; Slack returns channel_canvas_already_exists if one is already present.",
						"Access follows channel membership, so set_canvas_access is unnecessary for this operation.",
					},
				},
			),
			connector.OpDestructive(
				"edit_canvas",
				"Edit Canvas",
				"Append, insert, replace, delete a section, or rename an existing Slack canvas.",
				EditCanvasInput{},
				editCanvas,
				wickdocs.Docs{
					TemplateableFields: []string{"canvas_id", "operation", "section_id", "markdown"},
					PairWith:           []string{"connector:slack.lookup_canvas_sections"},
				},
			),
			connector.Op(
				"lookup_canvas_sections",
				"Lookup Canvas Sections",
				"Find canvas section IDs by heading type or contained text for subsequent targeted edits.",
				LookupCanvasSectionsInput{},
				lookupCanvasSections,
				wickdocs.Docs{
					PairWith: []string{"connector:slack.edit_canvas"},
				},
			),
			connector.OpDestructive(
				"set_canvas_access",
				"Set Canvas Access",
				"Grant read, write, or owner access to a standalone canvas for channels or users.",
				SetCanvasAccessInput{},
				setCanvasAccess,
				wickdocs.Docs{
					TemplateableFields: []string{"canvas_id", "access_level", "channel_ids", "user_ids"},
					Quirks: []string{
						"Provide channel_ids or user_ids, never both.",
						"Only user_ids may receive owner access.",
						"Slack requires the canvas link to have been shared with each target channel or user before setting its access.",
					},
				},
			),
		),
		connector.Cat("Maintenance", "Backs the config page's Token & access panel; not meant for agent use.",
			connector.OpConfigOnly(
				"token_access",
				"Token & Access",
				"Render who each stored token is, which one operations run with, and what each can do per operation. Read-only: one auth.test per token.",
				TokenAccessInput{},
				tokenAccess,
				wickdocs.Docs{},
			),
		),
	}
}

// HealthCheck verifies the configured token and reports per-operation
// permission status. Surfaced in the framework: the connector detail
// page renders a "Check Permissions" button when this is non-nil, and
// failing ops get system-disabled with a reason like
// "needs scope: chat:write".
func HealthCheck(c *connector.Ctx) ([]connector.OpHealth, error) {
	return runHealthCheck(c)
}

// ── Operation handlers ───────────────────────────────────────────────

func listChannels(c *connector.Ctx) (any, error) {
	form := map[string]string{
		"types":            firstNonEmpty(c.Input("types"), "public_channel,private_channel"),
		"exclude_archived": boolForm(c.InputBool("exclude_archived"), true),
		"limit":            fmt.Sprintf("%d", clampInt(c.InputInt("limit"), 1, 1000, 200)),
	}
	if cursor := strings.TrimSpace(c.Input("cursor")); cursor != "" {
		form["cursor"] = cursor
	}
	raw, err := slackGet(c, "conversations.list", form)
	if err != nil {
		return nil, err
	}
	return shapeChannelList(raw, strings.ToLower(strings.TrimSpace(c.Input("name_contains")))), nil
}

func searchChannels(c *connector.Ctx) (any, error) {
	q := strings.TrimSpace(c.Input("query"))
	if q == "" {
		return nil, fmt.Errorf("query is required")
	}
	limit := clampInt(c.InputInt("limit"), 1, 1000, 50)
	form := map[string]string{
		"types":            firstNonEmpty(c.Input("types"), "public_channel,private_channel"),
		"exclude_archived": boolForm(c.InputBool("exclude_archived"), true),
		"limit":            "1000",
	}
	raw, err := slackGet(c, "conversations.list", form)
	if err != nil {
		return nil, err
	}
	return shapeChannelSearch(raw, strings.ToLower(q), limit), nil
}

// searchMessagesPage is how many matches one search.messages call asks
// for; searchMessagesMaxPages bounds the pages read to fill count after
// DMs, off-allowlist channels and same-thread duplicates are dropped.
const (
	searchMessagesPage     = 100
	searchMessagesMaxPages = 3
	searchMessagesTextMax  = 300
)

func searchMessages(c *connector.Ctx) (any, error) {
	q := strings.TrimSpace(c.Input("query"))
	if q == "" {
		return nil, fmt.Errorf("query is required")
	}
	if after := strings.TrimSpace(c.Input("after")); after != "" {
		if _, err := time.Parse("2006-01-02", after); err != nil {
			return nil, fmt.Errorf("after must be YYYY-MM-DD, got %q", after)
		}
		q += " after:" + after
	}
	count := clampInt(c.InputInt("count"), 1, 50, 10)
	allow := parseChannelAllowlist(c.Input("channels"))
	f := newSearchFilter(count, allow)
	total := 0
	for page := 1; page <= searchMessagesMaxPages && !f.full(); page++ {
		raw, err := slackGet(c, "search.messages", map[string]string{
			"query":    q,
			"count":    fmt.Sprintf("%d", searchMessagesPage),
			"page":     fmt.Sprintf("%d", page),
			"sort":     "timestamp",
			"sort_dir": "desc",
		})
		if err != nil {
			return nil, err
		}
		matches, t, pages := searchMatches(raw)
		if page == 1 {
			total = t
		}
		for _, m := range matches {
			f.add(m)
		}
		if page >= pages || len(matches) == 0 {
			break
		}
	}
	return map[string]any{"query": q, "total": total, "results": f.results}, nil
}

// searchMatches pulls messages.matches, messages.total and the page count
// out of a search.messages reply.
func searchMatches(raw any) ([]any, int, int) {
	m, _ := raw.(map[string]any)
	msgs, _ := m["messages"].(map[string]any)
	matches, _ := msgs["matches"].([]any)
	total, _ := msgs["total"].(float64)
	pages := 1
	if p, ok := msgs["paging"].(map[string]any); ok {
		if n, ok := p["pages"].(float64); ok {
			pages = int(n)
		}
	}
	return matches, int(total), pages
}

func parseChannelAllowlist(raw string) map[string]struct{} {
	out := map[string]struct{}{}
	for _, part := range strings.Split(raw, ",") {
		v := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(part), "#"))
		if v != "" {
			out[v] = struct{}{}
		}
	}
	return out
}

// searchFilter keeps at most limit hits, one per thread, dropping DMs and
// channels outside the allowlist (an empty allowlist allows every channel).
type searchFilter struct {
	limit   int
	allow   map[string]struct{}
	seen    map[string]struct{}
	results []map[string]any
}

func newSearchFilter(limit int, allow map[string]struct{}) *searchFilter {
	return &searchFilter{limit: limit, allow: allow, seen: map[string]struct{}{}, results: []map[string]any{}}
}

func (f *searchFilter) full() bool { return len(f.results) >= f.limit }

func (f *searchFilter) add(raw any) {
	if f.full() {
		return
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return
	}
	ch, _ := m["channel"].(map[string]any)
	chID, _ := ch["id"].(string)
	chName, _ := ch["name"].(string)
	if isDirectChannel(ch, chID, chName) {
		return
	}
	if len(f.allow) > 0 {
		_, byID := f.allow[strings.ToLower(chID)]
		_, byName := f.allow[strings.ToLower(chName)]
		if !byID && !byName {
			return
		}
	}
	ts, _ := m["ts"].(string)
	permalink, _ := m["permalink"].(string)
	key := chID + "/" + threadKey(permalink, ts)
	if _, dup := f.seen[key]; dup {
		return
	}
	f.seen[key] = struct{}{}
	user, _ := m["user"].(string)
	if user == "" {
		user, _ = m["username"].(string)
	}
	text, _ := m["text"].(string)
	f.results = append(f.results, map[string]any{
		"channel_id": chID,
		"channel":    chName,
		"ts":         ts,
		"date":       slackTSDate(ts),
		"user":       user,
		"permalink":  permalink,
		"text":       truncateRunes(text, searchMessagesTextMax),
	})
}

// isDirectChannel reports a DM or group DM, by flag or by the id/name
// shape Slack uses for them.
func isDirectChannel(ch map[string]any, id, name string) bool {
	if b, _ := ch["is_im"].(bool); b {
		return true
	}
	if b, _ := ch["is_mpim"].(bool); b {
		return true
	}
	return strings.HasPrefix(id, "D") || strings.HasPrefix(name, "mpdm-")
}

// threadKey is the thread a match belongs to: the thread_ts in its
// permalink for a reply, its own ts for a parent or a loose message.
func threadKey(permalink, ts string) string {
	if u, err := url.Parse(permalink); err == nil {
		if t := u.Query().Get("thread_ts"); t != "" {
			return t
		}
	}
	return ts
}

func slackTSDate(ts string) string {
	sec, _, _ := strings.Cut(ts, ".")
	n, err := strconv.ParseInt(sec, 10, 64)
	if err != nil || n <= 0 {
		return ""
	}
	return time.Unix(n, 0).UTC().Format(time.RFC3339)
}

// truncateRunes cuts s to n runes without splitting a multi-byte one.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

func getChannelInfo(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	form := map[string]string{
		"channel":             ch,
		"include_num_members": boolForm(c.InputBool("include_num_members"), false),
	}
	raw, err := slackGet(c, "conversations.info", form)
	if err != nil {
		return nil, err
	}
	return shapeChannelInfo(raw), nil
}

func getChannelHistory(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	form := map[string]string{
		"channel": ch,
		"limit":   fmt.Sprintf("%d", clampInt(c.InputInt("limit"), 1, 1000, 50)),
	}
	if v := strings.TrimSpace(c.Input("cursor")); v != "" {
		form["cursor"] = v
	}
	if v := strings.TrimSpace(c.Input("oldest")); v != "" {
		form["oldest"] = v
		form["inclusive"] = "true"
	}
	if v := strings.TrimSpace(c.Input("latest")); v != "" {
		form["latest"] = v
		form["inclusive"] = "true"
	}
	raw, err := slackGet(c, "conversations.history", form)
	if err != nil {
		return nil, err
	}
	return shapeMessageList(raw), nil
}

func getThreadReplies(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	ts := strings.TrimSpace(c.Input("thread_ts"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	if ts == "" {
		return nil, fmt.Errorf("thread_ts is required")
	}
	form := map[string]string{
		"channel": ch,
		"ts":      ts,
		"limit":   fmt.Sprintf("%d", clampInt(c.InputInt("limit"), 1, 1000, 100)),
	}
	if v := strings.TrimSpace(c.Input("cursor")); v != "" {
		form["cursor"] = v
	}
	raw, err := slackGet(c, "conversations.replies", form)
	if err != nil {
		return nil, err
	}
	return shapeMessageList(raw), nil
}

func listUsers(c *connector.Ctx) (any, error) {
	form := map[string]string{
		"limit": fmt.Sprintf("%d", clampInt(c.InputInt("limit"), 1, 1000, 200)),
	}
	if v := strings.TrimSpace(c.Input("cursor")); v != "" {
		form["cursor"] = v
	}
	raw, err := slackGet(c, "users.list", form)
	if err != nil {
		return nil, err
	}
	return shapeUserList(raw, c.InputBool("include_deleted")), nil
}

func getUserInfo(c *connector.Ctx) (any, error) {
	u := strings.TrimSpace(c.Input("user"))
	if u == "" {
		return nil, fmt.Errorf("user is required")
	}
	raw, err := slackGet(c, "users.info", map[string]string{"user": u})
	if err != nil {
		return nil, err
	}
	return shapeUserSingle(raw), nil
}

func listUsergroupMembers(c *connector.Ctx) (any, error) {
	g := strings.TrimSpace(c.Input("usergroup"))
	if g == "" {
		return nil, fmt.Errorf("usergroup is required")
	}
	raw, err := slackGet(c, "usergroups.users.list", map[string]string{"usergroup": g})
	if err != nil {
		return nil, err
	}
	return shapeUsergroupMembers(g, raw), nil
}

// shapeUsergroupMembers keeps the member ids of a usergroups.users.list
// reply.
func shapeUsergroupMembers(group string, raw any) map[string]any {
	users := []string{}
	if m, ok := raw.(map[string]any); ok {
		if list, ok := m["users"].([]any); ok {
			for _, u := range list {
				if id, ok := u.(string); ok && id != "" {
					users = append(users, id)
				}
			}
		}
	}
	return map[string]any{"usergroup": group, "users": users}
}

func getUserByEmail(c *connector.Ctx) (any, error) {
	email := strings.TrimSpace(c.Input("email"))
	if email == "" {
		return nil, fmt.Errorf("email is required")
	}
	raw, err := slackGet(c, "users.lookupByEmail", map[string]string{"email": email})
	if err != nil {
		return nil, err
	}
	return shapeUserSingle(raw), nil
}

func getPermalink(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	ts := strings.TrimSpace(c.Input("message_ts"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	if ts == "" {
		return nil, fmt.Errorf("message_ts is required")
	}
	raw, err := slackGet(c, "chat.getPermalink", map[string]string{
		"channel":    ch,
		"message_ts": ts,
	})
	if err != nil {
		return nil, err
	}
	if m, ok := raw.(map[string]any); ok {
		return map[string]any{
			"permalink": m["permalink"],
			"channel":   m["channel"],
		}, nil
	}
	return raw, nil
}

func sendMessage(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	text := c.Input("text")
	blocksRaw := strings.TrimSpace(c.Input("blocks"))
	if strings.TrimSpace(text) == "" && blocksRaw == "" {
		return nil, fmt.Errorf("text or blocks is required")
	}
	body := map[string]any{"channel": ch}
	if text != "" {
		// Keep text for notification preview / fallback even when we
		// render via blocks below.
		body["text"] = text
	}
	// Append the signed footer to every send_message. If the caller
	// supplied blocks, append onto theirs; otherwise wrap the plain
	// text in a section block first so the footer renders alongside.
	var outBlocks []any
	if blocksRaw != "" {
		parsed, err := parseBlocks(blocksRaw)
		if err != nil {
			return nil, err
		}
		if arr, ok := parsed.([]any); ok {
			outBlocks = arr
		}
	} else if text != "" {
		outBlocks = []any{textBlock(body, text)}
	}
	outBlocks = append(outBlocks, signedFooterBlock(c))
	body["blocks"] = outBlocks
	if v := strings.TrimSpace(c.Input("thread_ts")); v != "" {
		body["thread_ts"] = v
		if c.InputBool("reply_broadcast") {
			body["reply_broadcast"] = true
		}
	}
	body["unfurl_links"] = c.InputBool("unfurl_links") || strings.TrimSpace(c.Input("unfurl_links")) == ""
	body["mrkdwn"] = c.InputBool("mrkdwn") || strings.TrimSpace(c.Input("mrkdwn")) == ""

	raw, err := slackPost(c, "chat.postMessage", body)
	if err != nil {
		return nil, err
	}
	return shapePostResult(raw), nil
}

// textBlock wraps text-only input in the block that renders it. Markdown that
// mrkdwn cannot render (pipe tables, headings, **bold**, …) goes in a Slack
// `markdown` block, and the top-level text becomes a short plain fallback
// for notifications. Anything else keeps the mrkdwn section as before.
func textBlock(body map[string]any, text string) map[string]any {
	if slackmd.NeedsBlock(text) && len(text) <= slackmd.MaxBlockChars {
		body["text"] = slackmd.Fallback(text)
		return map[string]any{"type": "markdown", "text": text}
	}
	return map[string]any{
		"type": "section",
		"text": map[string]any{"type": "mrkdwn", "text": text},
	}
}

func sendEphemeral(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	user := strings.TrimSpace(c.Input("user"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	if user == "" {
		return nil, fmt.Errorf("user is required")
	}
	text := c.Input("text")
	blocks := strings.TrimSpace(c.Input("blocks"))
	if strings.TrimSpace(text) == "" && blocks == "" {
		return nil, fmt.Errorf("text or blocks is required")
	}
	body := map[string]any{"channel": ch, "user": user}
	if text != "" {
		body["text"] = text
	}
	if blocks != "" {
		parsed, err := parseBlocks(blocks)
		if err != nil {
			return nil, err
		}
		body["blocks"] = parsed
	}
	if v := strings.TrimSpace(c.Input("thread_ts")); v != "" {
		body["thread_ts"] = v
	}
	raw, err := slackPost(c, "chat.postEphemeral", body)
	if err != nil {
		return nil, err
	}
	if m, ok := raw.(map[string]any); ok {
		return map[string]any{"message_ts": m["message_ts"]}, nil
	}
	return raw, nil
}

func updateMessage(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	ts := strings.TrimSpace(c.Input("ts"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	if ts == "" {
		return nil, fmt.Errorf("ts is required")
	}
	text := c.Input("text")
	blocks := strings.TrimSpace(c.Input("blocks"))
	if strings.TrimSpace(text) == "" && blocks == "" {
		return nil, fmt.Errorf("text or blocks is required")
	}
	body := map[string]any{"channel": ch, "ts": ts}
	if text != "" {
		body["text"] = text
	}
	// chat.update REPLACES the whole block set, so re-append the signed
	// footer — otherwise editing a send_message-posted message drops the
	// "Sent using <@bot>" line. Mirror sendMessage: wrap plain text in a
	// section first, then append the footer.
	var outBlocks []any
	if blocks != "" {
		parsed, err := parseBlocks(blocks)
		if err != nil {
			return nil, err
		}
		if arr, ok := parsed.([]any); ok {
			outBlocks = arr
		}
	} else if text != "" {
		outBlocks = []any{textBlock(body, text)}
	}
	outBlocks = append(outBlocks, signedFooterBlock(c))
	body["blocks"] = outBlocks
	raw, err := slackPost(c, "chat.update", body)
	if err != nil {
		return nil, err
	}
	return shapePostResult(raw), nil
}

func deleteMessage(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	ts := strings.TrimSpace(c.Input("ts"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	if ts == "" {
		return nil, fmt.Errorf("ts is required")
	}
	raw, err := slackPost(c, "chat.delete", map[string]any{"channel": ch, "ts": ts})
	if err != nil {
		return nil, err
	}
	if m, ok := raw.(map[string]any); ok {
		return map[string]any{"channel": m["channel"], "ts": m["ts"]}, nil
	}
	return raw, nil
}

func addReaction(c *connector.Ctx) (any, error) {
	return reactionAction(c, "reactions.add")
}

func removeReaction(c *connector.Ctx) (any, error) {
	return reactionAction(c, "reactions.remove")
}

func reactionAction(c *connector.Ctx, method string) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	ts := strings.TrimSpace(c.Input("ts"))
	name := strings.TrimSpace(c.Input("name"))
	if ch == "" {
		return nil, fmt.Errorf("channel is required")
	}
	if ts == "" {
		return nil, fmt.Errorf("ts is required")
	}
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	name = strings.Trim(name, ":")
	_, err := slackPost(c, method, map[string]any{
		"channel":   ch,
		"timestamp": ts,
		"name":      name,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "channel": ch, "ts": ts, "name": name}, nil
}

func getReactions(c *connector.Ctx) (any, error) {
	ch := strings.TrimSpace(c.Input("channel"))
	ts := strings.TrimSpace(c.Input("ts"))
	file := strings.TrimSpace(c.Input("file"))
	// Target is EITHER a file OR a message (channel+ts), never both — reject
	// the ambiguous case instead of silently letting file win, so a stray
	// file value can't quietly shadow an intended message lookup.
	if file != "" && (ch != "" || ts != "") {
		return nil, fmt.Errorf("provide either file, or channel and ts — not both")
	}
	form := map[string]string{"full": boolForm(c.InputBool("full"), false)}
	switch {
	case file != "":
		form["file"] = file
	case ch != "" && ts != "":
		form["channel"] = ch
		form["timestamp"] = ts
	default:
		return nil, fmt.Errorf("provide either file, or both channel and ts")
	}
	raw, err := slackGet(c, "reactions.get", form)
	if err != nil {
		return nil, err
	}
	return shapeReactions(raw), nil
}

func listFiles(c *connector.Ctx) (any, error) {
	form := map[string]string{
		"count": fmt.Sprintf("%d", clampInt(c.InputInt("limit"), 1, 200, 100)),
		"page":  fmt.Sprintf("%d", clampInt(c.InputInt("page"), 1, 100, 1)),
	}
	if v := strings.TrimSpace(c.Input("channel")); v != "" {
		form["channel"] = v
	}
	if v := strings.TrimSpace(c.Input("user")); v != "" {
		form["user"] = v
	}
	if v := strings.TrimSpace(c.Input("ts_from")); v != "" {
		form["ts_from"] = v
	}
	if v := strings.TrimSpace(c.Input("ts_to")); v != "" {
		form["ts_to"] = v
	}
	if v := strings.TrimSpace(c.Input("types")); v != "" {
		form["types"] = v
	}
	raw, err := slackGet(c, "files.list", form)
	if err != nil {
		return nil, err
	}
	return shapeFileList(raw), nil
}

func getFileInfo(c *connector.Ctx) (any, error) {
	file := strings.TrimSpace(c.Input("file"))
	if file == "" {
		return nil, fmt.Errorf("file is required")
	}
	raw, err := slackGet(c, "files.info", map[string]string{"file": file})
	if err != nil {
		return nil, err
	}
	if m, ok := raw.(map[string]any); ok {
		if f, ok := m["file"].(map[string]any); ok {
			return map[string]any{"file": shapeOneFile(f)}, nil
		}
	}
	return raw, nil
}

func readFile(c *connector.Ctx) (any, error) {
	file := strings.TrimSpace(c.Input("file"))
	if file == "" {
		return nil, fmt.Errorf("file is required")
	}
	// max_bytes can only lower wick's own limit (the admin setting): a
	// file wick would refuse to write is never downloaded.
	adminLimit := connector.MaxBinaryBytes()
	maxBytes := clampInt(c.InputInt("max_bytes"), 1, adminLimit, adminLimit)

	// Resolve the auth-gated download URL + mimetype/size from files.info.
	raw, err := slackGet(c, "files.info", map[string]string{"file": file})
	if err != nil {
		return nil, err
	}
	m, _ := raw.(map[string]any)
	fm, _ := m["file"].(map[string]any)
	if fm == nil {
		return nil, fmt.Errorf("files.info returned no file object for %q", file)
	}
	downloadURL := firstNonEmpty(strAt(fm, "url_private_download"), strAt(fm, "url_private"))
	if downloadURL == "" {
		return nil, fmt.Errorf("file %q has no download URL (external or deleted file?)", file)
	}
	mimetype := strAt(fm, "mimetype")
	name := strAt(fm, "name")
	// Refuse from the reported size before downloading anything.
	size, sized := fm["size"].(float64)
	if sized && int64(size) > int64(maxBytes) {
		return nil, readFileLimitError(int64(size), maxBytes, adminLimit)
	}

	// Large downloads run a couple at a time: each holds the whole file in
	// memory until wick has written it, and a batch could start several.
	if !sized || int(size) > readFileInlineBinary {
		select {
		case readFileBigSlots <- struct{}{}:
			defer func() { <-readFileBigSlots }()
		case <-c.Context().Done():
			return nil, c.Context().Err()
		}
	}
	body, err := slackDownload(c, downloadURL, maxBytes)
	if err != nil {
		var over errDownloadTooLarge
		if errors.As(err, &over) {
			return nil, readFileLimitError(over.size, maxBytes, adminLimit)
		}
		return nil, err
	}
	return readFileResult(file, name, mimetype, body, c.InputBool("save_to_artifacts"))
}

func createCanvas(c *connector.Ctx) (any, error) {
	body := map[string]any{}
	if title := strings.TrimSpace(c.Input("title")); title != "" {
		body["title"] = title
	}
	if markdown := c.Input("markdown"); strings.TrimSpace(markdown) != "" {
		body["document_content"] = canvasDocument(markdown)
	}
	if channelID := strings.TrimSpace(c.Input("channel_id")); channelID != "" {
		body["channel_id"] = channelID
	}
	return slackPost(c, "canvases.create", body)
}

func createChannelCanvas(c *connector.Ctx) (any, error) {
	channelID := strings.TrimSpace(c.Input("channel_id"))
	if channelID == "" {
		return nil, fmt.Errorf("channel_id is required")
	}
	body := map[string]any{"channel_id": channelID}
	if title := strings.TrimSpace(c.Input("title")); title != "" {
		body["title"] = title
	}
	if markdown := c.Input("markdown"); strings.TrimSpace(markdown) != "" {
		body["document_content"] = canvasDocument(markdown)
	}
	return slackPost(c, "conversations.canvases.create", body)
}

func editCanvas(c *connector.Ctx) (any, error) {
	canvasID := strings.TrimSpace(c.Input("canvas_id"))
	if canvasID == "" {
		return nil, fmt.Errorf("canvas_id is required")
	}
	operation := firstNonEmpty(strings.TrimSpace(c.Input("operation")), "insert_at_end")
	sectionID := strings.TrimSpace(c.Input("section_id"))
	markdown := c.Input("markdown")
	change := map[string]any{"operation": operation}

	switch operation {
	case "insert_after", "insert_before":
		if sectionID == "" {
			return nil, fmt.Errorf("section_id is required for %s", operation)
		}
		if strings.TrimSpace(markdown) == "" {
			return nil, fmt.Errorf("markdown is required for %s", operation)
		}
		change["section_id"] = sectionID
		change["document_content"] = canvasDocument(markdown)
	case "insert_at_start", "insert_at_end":
		if strings.TrimSpace(markdown) == "" {
			return nil, fmt.Errorf("markdown is required for %s", operation)
		}
		change["document_content"] = canvasDocument(markdown)
	case "replace":
		if strings.TrimSpace(markdown) == "" {
			return nil, fmt.Errorf("markdown is required for replace")
		}
		if sectionID != "" {
			change["section_id"] = sectionID
		}
		change["document_content"] = canvasDocument(markdown)
	case "delete":
		if sectionID == "" {
			return nil, fmt.Errorf("section_id is required for delete")
		}
		change["section_id"] = sectionID
	case "rename":
		if strings.TrimSpace(markdown) == "" {
			return nil, fmt.Errorf("markdown is required for rename")
		}
		change["title_content"] = canvasDocument(markdown)
	default:
		return nil, fmt.Errorf("unsupported operation %q", operation)
	}

	return slackPost(c, "canvases.edit", map[string]any{
		"canvas_id": canvasID,
		"changes":   []map[string]any{change},
	})
}

func lookupCanvasSections(c *connector.Ctx) (any, error) {
	canvasID := strings.TrimSpace(c.Input("canvas_id"))
	if canvasID == "" {
		return nil, fmt.Errorf("canvas_id is required")
	}
	rawCriteria := strings.TrimSpace(c.Input("criteria"))
	if rawCriteria == "" {
		return nil, fmt.Errorf("criteria is required")
	}
	var criteria map[string]any
	if err := json.Unmarshal([]byte(rawCriteria), &criteria); err != nil {
		return nil, fmt.Errorf("criteria must be a JSON object: %w", err)
	}
	return slackPost(c, "canvases.sections.lookup", map[string]any{
		"canvas_id": canvasID,
		"criteria":  criteria,
	})
}

func setCanvasAccess(c *connector.Ctx) (any, error) {
	canvasID := strings.TrimSpace(c.Input("canvas_id"))
	if canvasID == "" {
		return nil, fmt.Errorf("canvas_id is required")
	}
	level := firstNonEmpty(strings.TrimSpace(c.Input("access_level")), "read")
	if level != "read" && level != "write" && level != "owner" {
		return nil, fmt.Errorf("access_level must be read, write, or owner")
	}
	channelIDs := parseCanvasIDs(c.Input("channel_ids"))
	userIDs := parseCanvasIDs(c.Input("user_ids"))
	if len(channelIDs) == 0 && len(userIDs) == 0 {
		return nil, fmt.Errorf("channel_ids or user_ids is required")
	}
	if len(channelIDs) > 0 && len(userIDs) > 0 {
		return nil, fmt.Errorf("channel_ids and user_ids cannot be combined")
	}
	if level == "owner" && len(channelIDs) > 0 {
		return nil, fmt.Errorf("owner access is valid only for user_ids")
	}
	body := map[string]any{"canvas_id": canvasID, "access_level": level}
	if len(channelIDs) > 0 {
		body["channel_ids"] = channelIDs
	} else {
		body["user_ids"] = userIDs
	}
	return slackPost(c, "canvases.access.set", body)
}

func canvasDocument(markdown string) map[string]any {
	return map[string]any{"type": "markdown", "markdown": markdown}
}

func parseCanvasIDs(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, value := range strings.Split(raw, ",") {
		if id := strings.TrimSpace(value); id != "" {
			out = append(out, id)
		}
	}
	return out
}

func uploadFile(c *connector.Ctx) (any, error) {
	channelID := strings.TrimSpace(c.Input("channel_id"))
	title := strings.TrimSpace(c.Input("title"))
	threadTS := strings.TrimSpace(c.Input("thread_ts"))
	initialComment := c.Input("initial_comment")

	if threadTS != "" && channelID == "" {
		return nil, fmt.Errorf("channel_id is required when thread_ts is set")
	}

	content, filename, err := resolveUploadSource(
		c.Input("path"), c.Input("content_base64"), c.Input("content"), c.Input("filename"),
	)
	if err != nil {
		return nil, err
	}

	raw, err := slackPostMultipart(c, filename, content, title, channelID, threadTS, initialComment)
	if err != nil {
		return nil, err
	}
	return shapeUploadResult(raw)
}

// ── Lists handlers ───────────────────────────────────────────────────

// listLists enumerates Slack Lists. Slack ships no slackLists.list
// method — a List is a file — so discovery rides on files.list with
// types=lists, and this op needs files:read rather than lists:read.
func listLists(c *connector.Ctx) (any, error) {
	form := map[string]string{
		"types": "lists",
		"count": fmt.Sprintf("%d", clampInt(c.InputInt("limit"), 1, 200, 100)),
		"page":  fmt.Sprintf("%d", clampInt(c.InputInt("page"), 1, 1000, 1)),
	}
	if v := strings.TrimSpace(c.Input("channel")); v != "" {
		form["channel"] = v
	}
	if v := strings.TrimSpace(c.Input("user")); v != "" {
		form["user"] = v
	}
	raw, err := slackGet(c, "files.list", form)
	if err != nil {
		return nil, err
	}
	return shapeListsList(raw), nil
}

func getList(c *connector.Ctx) (any, error) {
	listID := strings.TrimSpace(c.Input("list_id"))
	if listID == "" {
		return nil, fmt.Errorf("list_id is required")
	}
	return slackPost(c, "slackLists.info", map[string]any{"list_id": listID})
}

func listListItems(c *connector.Ctx) (any, error) {
	listID := strings.TrimSpace(c.Input("list_id"))
	if listID == "" {
		return nil, fmt.Errorf("list_id is required")
	}
	body := map[string]any{
		"list_id": listID,
		"limit":   clampInt(c.InputInt("limit"), 1, 1000, 100),
	}
	if v := strings.TrimSpace(c.Input("cursor")); v != "" {
		body["cursor"] = v
	}
	if c.InputBool("archived") {
		body["archived"] = true
	}
	return slackPost(c, "slackLists.items.list", body)
}

func getListItem(c *connector.Ctx) (any, error) {
	listID := strings.TrimSpace(c.Input("list_id"))
	itemID := strings.TrimSpace(c.Input("item_id"))
	if listID == "" {
		return nil, fmt.Errorf("list_id is required")
	}
	if itemID == "" {
		return nil, fmt.Errorf("item_id is required")
	}
	return slackPost(c, "slackLists.items.info", map[string]any{
		"list_id": listID,
		"id":      itemID,
	})
}

func createList(c *connector.Ctx) (any, error) {
	name := strings.TrimSpace(c.Input("name"))
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	body := map[string]any{"name": name}
	if raw := strings.TrimSpace(c.Input("schema")); raw != "" {
		schema, err := parseJSONArray(raw, "schema")
		if err != nil {
			return nil, err
		}
		body["schema"] = schema
	}
	if c.InputBool("todo_mode") {
		body["todo_mode"] = true
	}
	if v := strings.TrimSpace(c.Input("copy_from")); v != "" {
		body["copy_from_list_id"] = v
		if c.InputBool("copy_records") {
			body["include_copied_list_records"] = true
		}
	}
	return slackPost(c, "slackLists.create", body)
}

func createListItem(c *connector.Ctx) (any, error) {
	listID := strings.TrimSpace(c.Input("list_id"))
	if listID == "" {
		return nil, fmt.Errorf("list_id is required")
	}
	body := map[string]any{"list_id": listID}
	if raw := strings.TrimSpace(c.Input("initial_fields")); raw != "" {
		fields, err := parseJSONArray(raw, "initial_fields")
		if err != nil {
			return nil, err
		}
		body["initial_fields"] = fields
	}
	if v := strings.TrimSpace(c.Input("parent_item_id")); v != "" {
		body["parent_item_id"] = v
	}
	if v := strings.TrimSpace(c.Input("duplicate_from")); v != "" {
		body["duplicated_item_id"] = v
	}
	return slackPost(c, "slackLists.items.create", body)
}

func updateListItem(c *connector.Ctx) (any, error) {
	listID := strings.TrimSpace(c.Input("list_id"))
	if listID == "" {
		return nil, fmt.Errorf("list_id is required")
	}
	raw := strings.TrimSpace(c.Input("cells"))
	if raw == "" {
		return nil, fmt.Errorf("cells is required")
	}
	cells, err := parseJSONArray(raw, "cells")
	if err != nil {
		return nil, err
	}
	if len(cells) == 0 {
		return nil, fmt.Errorf("cells must contain at least one cell")
	}
	return slackPost(c, "slackLists.items.update", map[string]any{
		"list_id": listID,
		"cells":   cells,
	})
}

func deleteListItem(c *connector.Ctx) (any, error) {
	listID := strings.TrimSpace(c.Input("list_id"))
	itemID := strings.TrimSpace(c.Input("item_id"))
	if listID == "" {
		return nil, fmt.Errorf("list_id is required")
	}
	if itemID == "" {
		return nil, fmt.Errorf("item_id is required")
	}
	return slackPost(c, "slackLists.items.delete", map[string]any{
		"list_id": listID,
		"id":      itemID,
	})
}

// ── Custom API handler ───────────────────────────────────────────────

// customAPICall reaches any Slack Web API method the connector has no
// dedicated op for. Two gates stand in front of it: the op is
// Destructive so it starts disabled on every new instance, and the
// per-instance custom_api_mode / custom_api_allowlist config decides
// which method names are reachable once it is enabled.
func customAPICall(c *connector.Ctx) (any, error) {
	method, err := normalizeAPIMethod(c.Input("method"))
	if err != nil {
		return nil, err
	}
	if err := checkMethodAllowed(c, method); err != nil {
		return nil, err
	}
	params, err := parseAPIParams(c.Input("params"))
	if err != nil {
		return nil, err
	}

	verb := resolveHTTPVerb(strings.TrimSpace(c.Input("http_method")), method)
	var raw any
	if verb == http.MethodGet {
		raw, err = slackGet(c, method, stringifyParams(params))
	} else {
		raw, err = slackPost(c, method, params)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"method":   method,
		"http":     verb,
		"response": raw,
	}, nil
}
