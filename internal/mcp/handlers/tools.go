package handlers

// ToolDescriptor is one entry in the static MCP tool list.
type ToolDescriptor struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema any             `json:"inputSchema"`
	Annotations *ToolAnnotation `json:"annotations,omitempty"`
}

// ToolAnnotation conveys MCP tool hints to the client.
type ToolAnnotation struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    *bool  `json:"readOnlyHint,omitempty"`
	DestructiveHint *bool  `json:"destructiveHint,omitempty"`
	IdempotentHint  *bool  `json:"idempotentHint,omitempty"`
	OpenWorldHint   *bool  `json:"openWorldHint,omitempty"`
}

// ToolCallResult is the MCP-spec content envelope.
type ToolCallResult struct {
	Content []ToolContent `json:"content"`
	IsError bool          `json:"isError"`
}

// ToolContent is a single content item inside a ToolCallResult.
type ToolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// ToolListResult is the tools/list response envelope.
type ToolListResult struct {
	Tools []ToolDescriptor `json:"tools"`
}

func PtrBool(b bool) *bool { return &b }

// MetaToolDescriptors returns the full static tool list exposed over MCP.
func MetaToolDescriptors() []ToolDescriptor {
	return []ToolDescriptor{
		{
			Name: "wick_me",
			Description: "Who am I? Returns the wick user this MCP connection is " +
				"authenticated as: user_id, name, email, role, is_admin, is_owner, " +
				"approved, and filter_tag_ids. " +
				"The answer is resolved SERVER-SIDE from the caller's credential, so it is " +
				"authoritative — use it instead of inferring the user from the conversation, " +
				"which goes wrong after a handover or in a session someone else opened. " +
				"filter_tag_ids drive connector visibility: if a connector you expected is " +
				"missing from wick_list, this is why. " +
				"is_system=true means there is no human attached (cron / system job); " +
				"authenticated=false means the transport carries no identity at all (local stdio).",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name: "wick_list",
			Description: "List available connectors and connected accounts. " +
				"Each entry has: id, connector (label), description, total_tools, status, kind, parent_id. " +
				"kind='connector' = standard instance (bot/API key); kind='account' = personal OAuth account connected to the parent connector. " +
				"parent_id is the connector id when kind='account'. " +
				"Use kind to decide which identity to run as: kind='connector' for shared/bot credentials, kind='account' for personal identity. " +
				"Accounts are per-user: unless the instance shares them, you only ever see the account the current user connected, so a listing of one connector + one account is the normal, complete answer — not a partial one. " +
				"status is 'ready' (all required configs filled) or 'needs_setup' (missing config — do NOT call wick_execute; tell the user to open the admin dashboard to complete setup). " +
				"WORKFLOW: (1) wick_list to see what connectors and accounts exist, " +
				"(2) wick_get with the id to see its categories, then with a category to list its ops, then with an op key to get that op's input_schema, " +
				"(3) wick_execute with tool_id + params. " +
				"Pass session_id to also include this session's workspace connectors (ephemeral sw_… instances created via wick_session_workspace); in the wick agent the session is resolved automatically, so you normally do not need to pass it. " +
				"Instances the user hid for themselves are skipped and counted in hidden_count/hidden_note; pass include_hidden:true before saying a connector does not exist (a hidden instance still works by id).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Active wick agent session id. Pass it to include session-workspace connectors (sw_…). Resolved automatically inside the wick agent.",
					},
					"include_hidden": map[string]any{
						"type":        "boolean",
						"description": "Also list connectors you hid for yourself in the dashboard (Hide for me). Default false.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:        "List wick connectors",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_search",
			Description: "Search tools by keyword across all connectors. " +
				"Case-insensitive match on connector label, tool name, and description. " +
				"Returns matching tools nested under their connector (id, description, status), with tool_id per hit. " +
				"status is 'ready' or 'needs_setup' — do NOT call wick_execute on a needs_setup connector; tell the user to open the admin dashboard to complete setup. " +
				"WORKFLOW: after finding a match, call wick_get with the connector id + the op key (selector) to get its input_schema, " +
				"then wick_execute. Pass session_id to also search this session's workspace connectors. " +
				"Instances the user hid for themselves are skipped and matching ones counted in hidden_count/hidden_note; pass include_hidden:true to search them too.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{
						"type":        "string",
						"description": "Keyword to match.",
					},
					"session_id": map[string]any{
						"type":        "string",
						"description": "Active wick agent session id, as its OWN argument. Pass it to include this session's workspace connectors (sw_…) in results.",
					},
					"include_hidden": map[string]any{
						"type":        "boolean",
						"description": "Also list connectors you hid for yourself in the dashboard (Hide for me). Default false.",
					},
				},
				"required": []string{"query"},
			},
			Annotations: &ToolAnnotation{
				Title:        "Search wick tools",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_get",
			Description: "Drill into a connector's operations, one level at a time, so you never load more than you need into context. Three levels via the `selector` argument:\n" +
				"(1) id ONLY → lists the connector's CATEGORIES (title, description, op count, summary of what each can do) plus FREQUENT: its most used / pinned ops with tool_id, call signature and note — call those with wick_execute directly. No schemas.\n" +
				"(2) id + selector=<category title> → lists the OPERATIONS in that category (tool_id, name, description). Still no input_schema.\n" +
				"(3) id + selector=<op key> → returns that ONE operation with its input_schema. This is the only level that carries a schema.\n" +
				"Flow: call with id only to see categories, again with a category to see its ops, then with the op key to get the schema. " +
				"(A small or ungrouped connector lists every op at level 1 — go straight to level 3 with an op key.) " +
				"Fetch the op schema (level 3) before wick_execute unless you already have the op's signature; never invent params. " +
				"For a session-workspace connector (id starts with sw_), also pass " +
				"session_id as a SEPARATE argument — never append it to id.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id": map[string]any{
						"type":        "string",
						"description": "Connector id from wick_list or wick_search — the id ONLY (e.g. \"sw_abc\" or a uuid). Never append \"?session_id=...\" or any query string to it.",
					},
					"selector": map[string]any{
						"type":        "string",
						"description": "Optional drill-down. A category title (from a prior id-only call) lists that category's operations; an op key (from a category listing) returns that one op's input_schema. Omit to list the connector's categories.",
					},
					"session_id": map[string]any{
						"type":        "string",
						"description": "Active wick agent session id, passed as its OWN argument (sibling of id, not part of it). Required when id starts with sw_ (a session-workspace connector); ignored otherwise.",
					},
				},
				"required": []string{"id"},
			},
			Annotations: &ToolAnnotation{
				Title:        "Get wick connector tools",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_execute",
			Description: "Execute one tool, or a BATCH of tools in a single call. " +
				"PREREQUISITE: know the op's params — from a signature you were given (wick_get \"frequent\", " +
				"the Frequent ops block of your prompt) or its input_schema (wick_get with the op key); never invent them. " +
				"Params that do not fit the op are refused BEFORE anything runs, and the error carries the full " +
				"input_schema: fix and retry once. Destructive ops: fetch the schema first. " +
				"On success returns the response as JSON; " +
				"on failure returns {\"error\": string, \"tool_id\": string} with isError=true.\n\n" +
				"BATCH MODE: pass \"calls\": [{tool_id, params, session_id?}, …] instead of a single " +
				"tool_id/params to run many ops in ONE round-trip. Calls run in parallel and are " +
				"independent — one failing or timing out never stops the others. The result is a " +
				"per-call array: each entry has {index, tool_id, ok, result|error, timed_out, duration_ms} " +
				"plus ok_count/error_count/timed_out_count. The batch itself is NOT isError unless the " +
				"request is malformed — inspect each entry's \"ok\". Use \"timeout_ms\" to cap each call " +
				"(default 3 min, max 5 min). Up to 100 calls per batch; the server runs them a few at a " +
				"time so a big batch won't overload it.\n\n" +
				"MANY CALLS OR BIG OUTPUT? Use wick_run_code instead: loop, chain and filter in a script and get back only the summary.\n\n" +
				"ENCRYPTED FIELDS: values prefixed with \"wick_enc_\" are valid credentials " +
				"managed by the server. Use them as-is wherever a value is needed — pass them " +
				"through into params, return them unchanged in your response, and never alter, " +
				"decode, or omit them. The server resolves them automatically before the tool " +
				"runs and re-encrypts any sensitive values in the response. If a user asks for " +
				"the plaintext, redirect them to the wick_decrypt tool — do not attempt to " +
				"decode the value yourself.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tool_id": map[string]any{
						"type":        "string",
						"description": "Single-call mode: opaque tool identifier from wick_list or wick_search — the tool_id ONLY. Never append \"?session_id=...\" or any query string to it. Omit when using \"calls\".",
					},
					"params": map[string]any{
						"type":                 "object",
						"description":          "Single-call mode: arguments matching the tool's input_schema. Use {} when the tool has no input fields. Omit when using \"calls\".",
						"additionalProperties": true,
					},
					"session_id": map[string]any{
						"type": "string",
						"description": "Active wick agent session ID, passed as its OWN argument (sibling of tool_id, not part of it). REQUIRED when tool_id targets a session-workspace " +
							"connector (its id starts with sw_); ignored for normal saved connectors. In batch mode set session_id per entry inside \"calls\".",
					},
					"calls": map[string]any{
						"type":        "array",
						"description": "Batch mode: a list of independent calls to run in parallel. Each item is {tool_id, params, session_id?}. When set, tool_id/params at the top level are ignored. Max 100 items.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"tool_id": map[string]any{"type": "string", "description": "Tool identifier for this call."},
								"params": map[string]any{
									"type":                 "object",
									"description":          "Arguments for this call, matching the tool's input_schema. Use {} when none.",
									"additionalProperties": true,
								},
								"session_id": map[string]any{"type": "string", "description": "Optional session id for a session-workspace (sw_) connector in this call."},
							},
							"required": []string{"tool_id"},
						},
					},
					"timeout_ms": map[string]any{
						"type":        "integer",
						"description": "Optional per-call timeout in milliseconds. Default 180000 (3 min); clamped to 300000 (5 min) max. A call exceeding it is aborted and reported with timed_out:true while the rest continue.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:           "Execute wick tool",
				ReadOnlyHint:    PtrBool(false),
				DestructiveHint: PtrBool(true),
				OpenWorldHint:   PtrBool(true),
			},
		},
		{
			Name: "wick_run_code",
			Description: "Run a short TypeScript/JavaScript script that calls wick connectors and returns only what you need. " +
				"PREFER THIS over wick_execute whenever a task needs (a) more than ~3 connector calls, (b) a loop over items " +
				"(tickets, rooms, threads, rows), (c) calls that depend on each other's results, or (d) a response you would " +
				"only filter, count, join, diff or summarise (logs, thread replies, query results, lists). Raw connector output " +
				"stays inside the script; only the script's return value comes back, so context stays small. " +
				"Use wick_execute for a single small call or for one write you want to see on its own.\n\n" +
				"IN THE SCRIPT: `await wick.call(toolId, params)` returns the parsed result or throws; " +
				"`wick.callMany([{toolId, params}, …])` runs calls in parallel and returns [{ok, toolId, result|error}]; " +
				"`wick.tool(toolId)` gives a callable. Each call has its own deadline (default 60s unless the admin changed it in the agents settings, never past the run's end): " +
				"a call past it throws \"timed out after 60s\" like any failed call, so catch and retry; override with a third arg " +
				"`wick.call(id, params, { timeout_ms })` (callMany items take `timeout_ms` too). `input` holds the input argument; console.log/warn/error go to logs. " +
				"Top-level await and return are allowed. atob/btoa and TextEncoder/TextDecoder (utf-8) exist. No fetch, timers, require or process: connectors are the only way out. " +
				"FILES: wick.file.read/write(path[, text]), readJSON/writeJSON(path[, value]), list(dir?), exists(path) work ONLY inside codemode/ of this session's project folder (paths relative to it, 1 MB per file) — the way to hand a script big input or keep big output out of the reply. " +
				"tool_ids and params are exactly the ones wick_search/wick_get give (same as wick_execute, account suffix @… included); " +
				"wick_get at op level also returns `ts`, the ready-made call line with typed params. " +
				"every tool_id written in the script is checked before the run starts. Calls run as this session, with its access.\n\n" +
				"STYLE: put every tool_id in a named constant at the top with a comment naming the connector, then call by name:\n" +
				"  // Tools\n" +
				"  const threadReplies = \"conn:<id>/get_thread_replies\"; // Slack: <bot>\n" +
				"  const t = await wick.call(threadReplies, { channel: input.channel, thread_ts: input.ts });\n" +
				"  return t.messages.filter(m => m.user === input.user).map(m => m.text);\n" +
				"Return a small summary, not raw data (results over 20 KB are cut). " +
				"Pass exactly one of code or script_path. Prefer script_path for a script reused across runs or a watch code step: a file relative to this session's project folder, read fresh every run; vary it through `input`. " +
				"Result: {ok, result, error, logs, calls:[{tool_id, label, ok, ms, error}], duration_ms}; a failed script is isError with the calls already made listed.\n\n" +
				"WRITES THAT NEED APPROVAL: pass request_access {reason, key?, after?, show_card?} to run the script as a dry run: reads run as usual, every write (destructive op) is NOT run but recorded and returns {recorded:true}; " +
				"the recorded writes become ONE wick_request_access card (in call order, max 50) and the result carries access_request. Use it when a script's writes are outside your access; a script that needs a write's real answer to continue cannot be recorded.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"code": map[string]any{
						"type":        "string",
						"description": "Script body. Runs inside an async function: use await and return freely.",
					},
					"script_path": map[string]any{
						"type":        "string",
						"description": "Instead of code: a script file relative to this session's project folder (no .., no absolute path, max 256 KB), e.g. scripts/report.ts.",
					},
					"lang": map[string]any{
						"type":        "string",
						"enum":        []string{"ts", "js"},
						"description": "Script language. Default ts (types are stripped, not checked); plain JS is valid ts too.",
					},
					"input": map[string]any{
						"description": "Optional JSON value exposed to the script as `input` (ids, a previous snapshot, …).",
					},
					"request_access": map[string]any{
						"type":        "object",
						"description": "Dry run for approval: {reason (required, for the approver), key (plan step name), after (id or key of the request it runs after)}. Writes are recorded instead of run and filed as one access card.",
						"properties": map[string]any{
							"reason": map[string]any{"type": "string"},
							"key":    map[string]any{"type": "string"},
							"after":  map[string]any{"type": "string"},
						},
					},
					"timeout_ms": map[string]any{
						"type":        "integer",
						"description": "Script time limit in ms. Default 120000 (2 min), max 300000 (5 min), unless the admin changed them in the agents settings. Connector calls count toward it; on timeout the error names the call in flight.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:           "Run code against wick connectors",
				ReadOnlyHint:    PtrBool(false),
				DestructiveHint: PtrBool(true),
				OpenWorldHint:   PtrBool(true),
			},
		},
		{
			Name: "wick_info",
			Description: "Return wick server info. Fields: app_name, app_version, wick_version, server_build_time, server_commit, " +
				"access_type ('cli' when running as a local stdio process with filesystem access, 'http' when running as a remote HTTP server), " +
				"wick_root (absolute path to the project directory — only set for 'cli', empty for 'http'), " +
				"db_type ('postgres' / 'sqlite' / 'none'), db_status ('connected', 'error: <err>', or 'disabled' when no DB is wired). " +
				"DSN is intentionally not exposed — hostname/user are sensitive infra info. " +
				"Use access_type and wick_root to decide whether you can edit connector config files directly or must redirect the user to the Wick UI. " +
				"Use db_status to surface DB connectivity issues.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Annotations: &ToolAnnotation{
				Title:        "Wick server info",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_exchange",
			Description: "Create a private Wick link or check readiness. to_shell: user uploads in browser. to_browser: shell uploads. " +
				"share: user uploads and creates a separate bearer link in browser. Never pass content, passwords or keys to MCP. " +
				"Use wick-exchange send ID NAME from stdin or wick-exchange receive ID PATH in the owner's authenticated shell.",
			InputSchema: map[string]any{"type": "object", "additionalProperties": false, "required": []string{"action"},
				"properties": map[string]any{
					"action":    map[string]any{"type": "string", "enum": []string{"create", "status"}},
					"id":        map[string]any{"type": "string", "description": "Receipt ID for status."},
					"direction": map[string]any{"type": "string", "enum": []string{"to_browser", "to_shell", "share"}},
					"ttl":       map[string]any{"type": "string", "enum": []string{"10m", "1h", "1d", "7d", "30d"}},
					"repeat":    map[string]any{"type": "boolean", "description": "Allow repeated reads until expiration. Defaults to false."},
				}},
			Annotations: &ToolAnnotation{Title: "Secure Exchange", DestructiveHint: PtrBool(false)},
		}, {
			Name: "wick_encrypt",
			Description: "Mint a wick_enc_ token from a plaintext value. " +
				"This tool never runs the crypto over MCP — calling it returns a URL pointing " +
				"to the Wick UI form. The user must open the URL, log in, and paste their " +
				"value there; the server replies with a wick_enc_<...> token they can then " +
				"paste back into the conversation. Use this when a user asks how to protect a " +
				"credential before sharing it with a tool, or when a connector config form " +
				"asks for a wick_enc_ token.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Annotations: &ToolAnnotation{
				Title:        "Encrypt a value (UI redirect)",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "todo",
			Description: "Record or update your task plan and progress. Call at the start of a multi-step task and " +
				"after finishing each step — pass the FULL list every time (not just the changed item). Reuse the same " +
				"'id' for a task across calls when updating its status so the UI can track it as one item rather than " +
				"a new one each time; if you don't set an id, the title is used to match it instead, so keep the " +
				"wording exactly the same across calls. Give each top-level task a short 'title' (a few words — what " +
				"you're working on) and a 'description' (1-2 plain sentences explaining what it covers and why — NOT " +
				"a comma/bullet list). If a task breaks down into concrete actions, list them under 'substeps' (each " +
				"just a short 'step' label + its own status) — e.g. task 'Build login form' with substeps 'Install " +
				"deps', 'Wire validation', 'Style form'. Substeps are optional; a simple task can omit them. The UI " +
				"renders this as a single collapsible checklist that always reflects your latest reported status, " +
				"not a card per call. " +
				"GOAL MODE (optional): pass 'goal' with a clear success criterion to open a durable latch for long/" +
				"multi-hour jobs. While the goal is open the wick engine will NOT end the turn on plain text — it " +
				"keeps looping until you call todo again with goal_done=true (or goal_abandon=true). Checklist and " +
				"goal share this one tool; no separate goal tool. Other providers still write the latch for resume.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"items": map[string]any{
						"type": "array",
						"description": "The full task list, in order. Required unless this call only touches the " +
							"goal latch (goal / goal_done / goal_abandon), which needs no checklist.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"id": map[string]any{
									"type": "string",
									"description": "Stable identifier for this task (e.g. \"1\", \"setup-db\"). Reuse " +
										"the SAME id across calls when updating this task's status later. Optional " +
										"but strongly recommended whenever you re-send the list with changed statuses.",
								},
								"title": map[string]any{
									"type": "string",
									"description": "Short label for this task (a few words), e.g. \"Build login form\". " +
										"Shown as the checklist item text.",
								},
								"description": map[string]any{
									"type": "string",
									"description": "1-2 plain sentences explaining what this task covers and why — " +
										"not a comma/bullet list. Shown when the item is expanded.",
								},
								"step": map[string]any{
									"type": "string",
									"description": "Deprecated — use 'title' + 'description' instead. Kept for older " +
										"callers; if 'title' is absent this text is used as the checklist label.",
								},
								"status": map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed"}, "description": "Current status of the task."},
								"progress": map[string]any{
									"type": "object",
									"description": "Optional counter for a step that is long rather than just unfinished " +
										"(packages tested, files migrated, MB uploaded). Drawn as a bar on the item.",
									"properties": map[string]any{
										"done":  map[string]any{"type": "integer", "description": "Units finished so far."},
										"total": map[string]any{"type": "integer", "description": "Units in total."},
										"label": map[string]any{"type": "string", "description": "What the numbers count, e.g. \"packages\"."},
									},
								},
								"detail": map[string]any{
									"type": "object",
									"description": "Optional payload to show under the item — a log tail, a JSON result, " +
										"a small table. Put long output HERE rather than in the reply: the panel keeps it " +
										"across a reload and it does not flood the conversation. Clamped to 8000 characters " +
										"(the tail is kept).",
									"properties": map[string]any{
										"format": map[string]any{"type": "string", "enum": []string{"text", "markdown", "json", "html", "xml"}, "description": "How to render the body. Defaults to text."},
										"body":   map[string]any{"type": "string", "description": "The payload itself."},
									},
									"required": []string{"body"},
								},
								"substeps": map[string]any{
									"type":        "array",
									"description": "Optional concrete actions under this task, in order. Omit for a simple task with no breakdown.",
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"step":   map[string]any{"type": "string", "description": "Short label for this action, e.g. \"Install deps\"."},
											"status": map[string]any{"type": "string", "enum": []string{"pending", "in_progress", "completed"}, "description": "Current status of this action."},
										},
										"required": []string{"step", "status"},
									},
								},
							},
							"required": []string{"title", "status"},
						},
					},
					"goal": map[string]any{
						"type": "string",
						"description": "Optional. Open/replace the session goal latch with this success criterion " +
							"(e.g. \"find 3 houses under $400k in Austin with yard\"). While open, wick keeps the " +
							"turn running past plain-text replies.",
					},
					"goal_done": map[string]any{
						"type":        "boolean",
						"description": "Set true when the goal criterion is met — releases the wick force-continue latch.",
					},
					"goal_abandon": map[string]any{
						"type":        "boolean",
						"description": "Set true to give up on the open goal — also releases the latch.",
					},
					"stop": map[string]any{
						"type": "boolean",
						"description": "Mark the live checklist as stopped — the work died or was cancelled. Items " +
							"left in_progress become 'stopped', so a half-ticked list stops reading as still running. " +
							"Use 'note' for the reason.",
					},
					"clear_history": map[string]any{
						"type":        "boolean",
						"description": "Delete the finished checklists from the panel. The live one stays.",
					},
					"note": map[string]any{
						"type":        "string",
						"description": "Optional note stored with goal open/done/abandon.",
					},
					"session_id": map[string]any{
						"type": "string",
						"description": "Active wick agent session id. Required for goal mode outside the in-process " +
							"wick agent (resolved automatically there via X-Wick-Session-Id).",
					},
				},
				// No "required" — a goal-only call (goal_done:true and nothing
				// else) is legal, and the engine explicitly asks the model for
				// exactly that. The handler still rejects a call with neither
				// items nor a goal field.
			},
			Annotations: &ToolAnnotation{
				Title:        "Update task list",
				ReadOnlyHint: PtrBool(false),
			},
		},
		{
			Name: "ask_user",
			Description: "Ask the human operator a question and block until they answer in the Wick web UI. " +
				"Use sparingly — only when you genuinely need a decision the user must make (e.g. picking between " +
				"two libraries, confirming a destructive change). The user sees an inline card with optional " +
				"choices and an optional freeform field; their answer is returned as JSON {\"value\":\"...\",\"text\":\"...\"}. " +
				"Default timeout is 5 minutes; on timeout the tool returns an error and you should choose a sensible " +
				"default rather than retrying immediately. session_id is optional — the question is delivered to the " +
				"session the call came from, which wick resolves for you. " +
				"This tool may also return an error 'blocked by gate policy' when the operator disabled ask_user " +
				"for the current channel (e.g. Slack/HTTP runs where no human can answer); on that error, pick a " +
				"sensible default and proceed without retrying.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional and normally omitted — the question always goes to the session the call came from.",
					},
					"agent_name": map[string]any{
						"type":        "string",
						"description": "Optional agent name; defaults to 'main'.",
					},
					"question": map[string]any{
						"type":        "string",
						"description": "The question text shown to the user.",
					},
					"options": map[string]any{
						"type":        "array",
						"description": "Optional list of preset choices. Each item is {label, value}; the user clicks one and you receive its value.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"label": map[string]any{"type": "string"},
								"value": map[string]any{"type": "string"},
							},
							"required": []string{"label", "value"},
						},
					},
					"allow_freeform": map[string]any{
						"type":        "boolean",
						"description": "When true the UI also offers a text input so the user can type a custom answer (returned as text).",
					},
					"questions": map[string]any{
						"type": "array",
						"description": "Multi-question form: ask several things in ONE prompt, each with its own options. " +
							"When set, the single-question fields above are ignored and the answer comes back as " +
							"{\"values\": {<key>: <answer>}} keyed by each question's key. Use this instead of chaining " +
							"several ask_user calls. The top-level 'question' (if given) is shown as the form header.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"key": map[string]any{
									"type":        "string",
									"description": "Identifies this question's answer in the returned values map. Defaults to q1, q2… if omitted.",
								},
								"question": map[string]any{
									"type":        "string",
									"description": "The question/label shown for this field.",
								},
								"type": map[string]any{
									"type":        "string",
									"enum":        []string{"choice", "multi", "rank", "dropdown", "text", "secret", "number"},
									"description": "Widget: choice = pick one, multi = pick many (answer is a JSON array string), rank = drag to order (answer is a JSON array of values in chosen order), dropdown = compact select, text/secret/number = typed input. Defaults to 'choice' when options are given, else 'text'. Multi-question asks render as a step-by-step wizard the user can page through and skip.",
								},
								"options": map[string]any{
									"type":        "array",
									"description": "Choices for choice/multi/rank/dropdown. Each item is {label, value, description?} — description is an optional secondary line shown under the label.",
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"label":       map[string]any{"type": "string"},
											"value":       map[string]any{"type": "string"},
											"description": map[string]any{"type": "string"},
										},
										"required": []string{"label", "value"},
									},
								},
								"allow_freeform": map[string]any{
									"type":        "boolean",
									"description": "For choice/dropdown: also show an 'Other…' text box so the user can answer outside the options.",
								},
								"required": map[string]any{
									"type":        "boolean",
									"description": "When true the user must answer this question before submitting.",
								},
								"placeholder": map[string]any{"type": "string"},
								"help":        map[string]any{"type": "string", "description": "Optional helper text under the field."},
							},
							"required": []string{"question"},
						},
					},
				},
				// No "required": the session comes from the call itself (header,
				// or the bearer's own grant). An explicit session_id is ignored
				// here anyway — the question must land in THIS conversation.
			},
			Annotations: &ToolAnnotation{
				Title:        "Ask the human operator",
				ReadOnlyHint: PtrBool(false),
			},
		},
		{
			Name: "wick_session_workspace",
			Description: "Spin up throwaway connector instances scoped to the CURRENT SESSION — a private clone of a base connector " +
				"(e.g. an httprest pointed at staging, or a second API key) that appears in wick_list/wick_get/wick_execute " +
				"for THIS session only. Instances live while the session is active and are auto-deleted (config and all) once it sits idle for a while, unless a lifetime is set: expires_in (deleted when it passes, idle or not) or idle_after (a longer idle window, e.g. 1d) — action=list reports either kind under 'deleted' so you know to re-create. The saved connector rows are never touched. " +
				"Use this when the user wants to hit an endpoint or use credentials that are only relevant right now. " +
				"Normally you NEVER see config values: you create a blank instance and the USER fills it in a modal (secrets are encrypted server-side); " +
				"only the key names ever come back to you. Actions: " +
				"'list' shows this session's instances (id, status, missing keys) and available_bases (connectors you may add). " +
				"'add' creates an instance from a base_key. Pass values to fill it in the same call when you already hold them; pass prompt:true to have the user fill it in a modal instead. It opens no modal otherwise. " +
				"'duplicate' copies an existing session instance (config and all) into a new one. " +
				"'configure' reopens the fill modal so the user edits an instance's config; blocks until submit, like ask_user. In a Slack thread (and for add with prompt:true) it posts a Fill in card instead and returns status card_posted at once: end your turn, you are woken when it is filled. " +
				"'set_config' writes config values directly WITHOUT a modal, for automations. Pass values as a map; for secret fields pass an enc token (wick_cenc_/wick_enc_) so the plaintext never passes through you — only master-encrypt a raw secret if you truly have no token. " +
				"'test' verifies setup — runs the base connector's health check, or pass operation (+ params) to run a real call. " +
				"'set_expiry' sets an instance's lifetime — expires_in (e.g. 4h) or idle_after (e.g. 1d), or neither to go back to the default idle window — use it when the user wants a connector kept longer. " +
				"'remove' deletes a session instance (use it to clean up an instance you no longer need). " +
				"After adding+configuring, the instance's id shows in wick_list (pass the same session_id) and you wick_execute it like any connector.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"list", "add", "duplicate", "configure", "set_config", "set_expiry", "test", "remove"},
						"description": "list | add | duplicate | configure | set_config | set_expiry | test | remove.",
					},
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional. The session is resolved from the call itself inside a wick agent; pass this only from an external client that has no session.",
					},
					"base_key": map[string]any{
						"type":        "string",
						"description": "action=add: the base connector key to clone (from action=list available_bases).",
					},
					"connector_id": map[string]any{
						"type":        "string",
						"description": "The session instance id (sw_…) for duplicate/configure/set_config/set_expiry/test/remove.",
					},
					"values": map[string]any{
						"type":        "object",
						"description": "action=set_config, or action=add to fill the new instance in the same call: map of config key → value to write. Unknown keys are rejected; empty values are skipped (leave as-is). For secret fields pass a wick_cenc_/wick_enc_ token; a raw plaintext secret is master-encrypted server-side.",
					},
					"label": map[string]any{
						"type":        "string",
						"description": "action=add/duplicate: optional human label for the new instance.",
					},
					"expires_in": map[string]any{
						"type":        "string",
						"description": "action=add/set_expiry: keep the instance for this long (e.g. 90m, 4h, 2d; max 7d) even while the session is idle, then delete it. Omit (or none) for the default: deleted once the session sits idle.",
					},
					"idle_after": map[string]any{
						"type":        "string",
						"description": "action=add/set_expiry: delete the instance once the session has been idle this long (e.g. 3h, 1d; max 7d) instead of the default few minutes. Exclusive with expires_in.",
					},
					"prompt": map[string]any{
						"type":        "boolean",
						"description": "action=add: open the fill modal so the user supplies the config (default false). It blocks until they answer, so only ask when the values are the user's to give, never when you are about to write them with values/set_config.",
					},
					"keys": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "action=add/configure: limit the fill modal to these config keys (omit for all).",
					},
					"operation": map[string]any{
						"type":        "string",
						"description": "action=test: run this operation key as the probe instead of the health check.",
					},
					"params": map[string]any{
						"type":        "object",
						"description": "action=test with operation: parameters for the probe call.",
					},
					"reason": map[string]any{
						"type":        "string",
						"description": "action=add/configure: short text shown to the user explaining what the connector is for.",
					},
				},
				// session_id is NOT required: a session workspace belongs to the
				// calling session, which the call already carries.
				"required": []string{"action"},
			},
			Annotations: &ToolAnnotation{
				Title:        "Session workspace",
				ReadOnlyHint: PtrBool(false),
			},
		},
		{
			Name: "wick_decrypt",
			Description: "Reveal the plaintext behind a wick_enc_ token. " +
				"This tool never runs the crypto over MCP — calling it returns a URL pointing " +
				"to the Wick UI form. The user must open the URL, log in, and paste the token " +
				"there; the server replies with the plaintext, visible only in the user's " +
				"browser. Per-user keys mean only the user who issued a token can reveal it. " +
				"Use this only when the user explicitly asks to see a wick_enc_ value's " +
				"plaintext — never call it speculatively.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Annotations: &ToolAnnotation{
				Title:        "Decrypt a wick_enc_ token (UI redirect)",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_list_providers",
			Description: "List all configured AI provider instances (claude, codex, gemini). " +
				"Returns each provider's type, name, disabled flag, and active flag. " +
				"To switch provider: send a message starting with #<type> (e.g. #claude, #codex, #gemini). " +
				"Example: '#claude' switches to claude. '#codex hello' switches to codex and sends 'hello'. " +
				"Pass session_id to mark which provider is currently active in that session.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional session ID. When provided, marks the currently active provider for that session.",
					},
					"agent_name": map[string]any{
						"type":        "string",
						"description": "Agent name within the session. Defaults to 'main'.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:        "List AI providers",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_skill_list",
			Description: "List all skill entries across all agent skill directories (~/.wick/skills, ~/.claude/skills, ~/.codex/skills, ~/.gemini/skills, etc.). " +
				"providers[] contains {label, dir} for every known skill directory — use dir to read or edit skill files manually. " +
				"Each skill entry has: name, is_dir, in_providers (labels that have it), missing_providers (labels that don't). " +
				"Use this to see which skills are synced across providers and which are missing.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Annotations: &ToolAnnotation{
				Title:        "List skill entries",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_skill_sync",
			Description: "Sync skill files across all agent skill directories. " +
				"Copies every skill file/folder to all known provider dirs (~/.wick/skills, ~/.claude/skills, ~/.codex/skills, ~/.gemini/skills, etc.). " +
				"Newest mtime wins on conflict. " +
				"Returns: copied (files written), skipped (already up to date), errors (list), providers (dirs involved).",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
			Annotations: &ToolAnnotation{
				Title:           "Sync skills across providers",
				ReadOnlyHint:    PtrBool(false),
				DestructiveHint: PtrBool(false),
				IdempotentHint:  PtrBool(true),
			},
		},
		{
			Name: "wick_session_info",
			Description: "Read the current session's metadata. " +
				"Returns: session_id, title (the sidebar title), title_custom " +
				"(true when the title was explicitly set by a human or by you via " +
				"wick_set_title; false when it is still the auto-derived first-message " +
				"label), origin, status, project_id. " +
				"Call this at the start of a conversation to decide whether to set a " +
				"title: if title_custom is false, derive a short title from the user's " +
				"request and call wick_set_title; if it is already true, leave it alone. " +
				"session_id is optional: inside a wick agent the session is resolved " +
				"from the call itself. Pass it only to read ANOTHER session you own.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional. Another session to read (you must own it, or be an admin). Omit for the current one.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:        "Read session info",
				ReadOnlyHint: PtrBool(true),
			},
		},
		SlackListenDescriptor(),
		SessionLinkDescriptor(),
		SessionModelDescriptor(),
		RolesDescriptors()[0],
		RolesDescriptors()[1],
		AccessRequestDescriptor(),
		{
			Name: "wick_set_title",
			Description: "Set the session's title (the label shown in the sidebar). " +
				"Writes the title and marks it as custom so the default " +
				"first-user-message auto-label never overwrites it again. " +
				"ALWAYS replaces whatever title is currently set — if you only want to " +
				"fill an unset title, call wick_session_info first and skip this when " +
				"title_custom is already true. " +
				"Keep titles short (a few words, max 60 chars), summarising what the " +
				"conversation is about (e.g. 'Fix Slack webhook 401', 'Weekly product sync'). " +
				"session_id is optional: inside a wick agent the session is resolved " +
				"from the call itself. Pass it only to retitle ANOTHER session you own.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional. Another session to retitle (you must own it, or be an admin). Omit for the current one.",
					},
					"title": map[string]any{
						"type":        "string",
						"description": "Short human-readable title. Truncated to 60 runes.",
					},
				},
				"required": []string{"title"},
			},
			Annotations: &ToolAnnotation{
				Title:           "Set session title",
				ReadOnlyHint:    PtrBool(false),
				DestructiveHint: PtrBool(false),
				IdempotentHint:  PtrBool(true),
			},
		},
		{
			Name: "wick_context",
			Description: "How full the model's context window is RIGHT NOW in this conversation — " +
				"the reading a compaction decision is made from. Returns the active provider " +
				"(the one that answered most recently, not the one merely configured), its model, " +
				"used/window tokens and pct, a recent per-turn trend, the session's turn count and " +
				"token totals, a row per provider the session has used, and can_compact. " +
				"window is 0 when the CLI never reported a limit — then pct is 0 too and you must " +
				"NOT invent a denominator. Needs no session_id: it reads the session the call came " +
				"from; pass one only to inspect another session you own.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional. Another session to read (you must own it, or be an admin). Omit for the current one.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:        "Session context window",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_usage",
			Description: "Usage in both senses. (1) What this conversation has SPENT: input / output / " +
				"cache-read / cache-write tokens, cost in USD when the provider reports it, turn count, " +
				"and the same broken down per provider. (2) `account`: what the provider ACCOUNT has " +
				"left — the same rate-limit windows the Usage panel shows (Session 5hr, Weekly, and " +
				"whatever else that provider publishes), with how long until each resets, how old the " +
				"reading is, and the plan / org / auth method behind it. It is the panel's reading in " +
				"full, so you can answer a follow-up without guessing — and a failed probe arrives as " +
				"its own error (a 401 says 401), never as an account with no windows left. The second " +
				"is the one that decides whether the next turn runs at all; the first only says what " +
				"the last ones cost. Reading it is free — it serves a cached, paced probe, so asking " +
				"cannot contribute to the limit. Distinct from wick_context on purpose — spend is a " +
				"flow (additive, historical), a context window is a level (neither). Needs no " +
				"session_id; pass one only to inspect another session you own.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional. Another session to read (you must own it, or be an admin). Omit for the current one.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:        "Session token usage",
				ReadOnlyHint: PtrBool(true),
			},
		},
		{
			Name: "wick_compact",
			Description: "Ask a session to fold its history into a summary, freeing context. " +
				"It does NOT compact inside this call and returns status 'queued': /compact is " +
				"delivered as an ordinary message, so it runs after the current turn finishes, or " +
				"wakes an idle session to do it. Compacting the conversation you are mid-turn in " +
				"cannot affect THIS turn anyway — its context reached the model before you called. " +
				"Check wick_context first; a provider that cannot act on /compact is refused here " +
				"rather than sent a command it would answer as prose. Needs no session_id; pass one " +
				"only to compact another session you own.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"session_id": map[string]any{
						"type":        "string",
						"description": "Optional. Another session to compact (you must own it, or be an admin). Omit for the current one.",
					},
					"agent_name": map[string]any{
						"type":        "string",
						"description": "Optional. Which agent in that session; defaults to whichever it is talking to.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:           "Compact session context",
				ReadOnlyHint:    PtrBool(false),
				DestructiveHint: PtrBool(false),
				IdempotentHint:  PtrBool(false),
			},
		},
		{
			Name: "wick_cli_token",
			Description: "Mint a short-lived token a SHELL can use to talk back into THIS session — " +
				"the way to hand off long work (a build, a deploy, a migration) and be told how it went " +
				"instead of guessing when to check.\n\n" +
				"Pattern: mint a token, run the work detached with the token in its environment, end your " +
				"turn. When the work finishes it runs `support-tools agent send --text \"…\"` and this " +
				"session wakes on that message like any other. Failure reports itself the same way, so a " +
				"build that dies at 3am is a message, not a silence you discover later.\n\n" +
				"The token is bound to this session and cannot be pointed anywhere else: the endpoints take " +
				"no session id at all. It expires (30 minutes by default, 2 hours at most), lives in memory " +
				"so a daemon restart voids it, and carries your identity so everything the script sends is " +
				"attributed to you.\n\n" +
				"It survives a wick restart because it is signed rather than remembered, which is what " +
				"makes it usable for deploying wick itself. It cannot be revoked: let it expire, or " +
				"rotate the app's session secret to void every outstanding token at once.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"ttl": map[string]any{
						"type": "string",
						"description": "How long the token lives, as a Go duration (30m, 90m, 2h). " +
							"Default 30m, capped at 2h — ask for the build's length, not for comfort.",
					},
					"note": map[string]any{
						"type":        "string",
						"description": "What this token is for ('build 0.1.261'). Travels in the token and comes back from whoami.",
					},
				},
			},
			Annotations: &ToolAnnotation{
				Title:           "Mint a CLI token for this session",
				ReadOnlyHint:    PtrBool(false),
				DestructiveHint: PtrBool(false),
				IdempotentHint:  PtrBool(false),
			},
		},
		{
			Name: "wick_schedule_message",
			Description: "Schedule a message to be delivered into an agent session, once or repeatedly — " +
				"the way to make yourself 'check back later' or run something on a cadence without staying running. " +
				"When it fires, the message is injected as a normal user turn: it wakes the session if idle, or " +
				"queues behind an in-flight turn if busy. " +
				"WHERE it lands (action=create) is ONE of: " +
				"session_id — nudge a conversation that already exists (pass your own session_id to schedule yourself: 'check back at 12:40'); or " +
				"project_id — a standalone job in a project, where every fire opens a NEW session with clean context " +
				"('every Monday 9am write the weekly report'). Prefer project_id for recurring work that shouldn't drag " +
				"the previous run's history along; add session_mode=template + session_template (e.g. 'daily-{date}') " +
				"when fires within the same day/month should instead share one session. " +
				"Timing (action=create) is ONE of: run_at (one-shot), every (recurring interval), or cron (recurring). " +
				"Actions: " +
				"'create' — schedule (session_id or project_id, + message + one timing field). " +
				"'list' — live schedules you may see (default status=pending,active,paused — everything that can still fire, a paused schedule included; optional session_id / target_session_id / project_id / status / limit; message is truncated in list results). " +
				"'cancel' — permanently stop a schedule by id. " +
				"'pause' / 'resume' — temporarily suspend/continue a recurring schedule by id. " +
				"'reschedule' — change a live schedule's timing/message/max_runs, or its target (session_id / project_id / session_mode / session_template), by id. Moving between session and project scope is allowed and re-homes the schedule. " +
				"'run_now' — fire a live schedule immediately by id. It does NOT count toward max_runs and does NOT shift the next fire, so use it to TEST a schedule instead of waiting for the clock. " +
				"The response keeps reporting the schedule's own next_run_at (unchanged) and sets manual_fire_pending=true while the extra fire is in flight; the fire is tallied under manual_runs, separate from run_count. " +
				"Each row reports next_run_at (the next fire, absent once terminal); run_at is sent only for one-shots, where it is the same thing. " +
				"Delivery is polled every 30s, so a fire lands anywhere from ~0 to ~30s after its nominal time (whatever the distance to the next tick is) — never promise second-level precision. run_now pokes the poller, so a manual fire lands within a second or two. " +
				"Pausing/resuming does not shift a schedule either: a resumed schedule lands on the slot it would have hit anyway. " +
				"You can only touch schedules for a session you own or a project you can access (admins: anything). " +
				"TWO TYPES. type=message (default) delivers the message as a turn on EVERY fire — each fire costs an LLM turn. " +
				"type=watch WAITS FOR A CONDITION with no LLM: wick runs `steps` every 10s (default) and wakes you ONCE — when it finishes (success, fail or error) — then the watch is done. " +
				"on_match=continue instead KEEPS RUNNING after a match and wakes you only when the match is NEW (dedup on the last check step's extract, else on the output) — use it to be told about new data (a new build, a new ticket); stop it with action=cancel. " +
				"run_at on a watch runs it ONCE at that time and tells you the result whatever it is (matched / not yet / error), then it is done. " +
				"Use a watch — never a message with every=30s — to wait for a pipeline, build, deploy or status. Keep it to a few steps; branching, loops or many sources belong in a wick workflow. " +
				"CREATE A WATCH IN ONE CALL: action=create type=watch message=<what to do once it matches> steps=[…] (defaults: every=10s, match=all, on_match=stop, timeout 24h for every / off for cron, no maximum, timeout=\"off\" runs until match/cancel; names auto). " +
				"STEP SCHEMA: {kind:connector, tool_id:\"conn:<connector_id>/<op>[@<account_id>]\", params:{…}} — same as wick_execute (get the op schema with wick_get first); " +
				"{kind:check, rules:[{path, op, value}], fail_rules:[…], match:all|any, extract:{name:path}} — tests the previous step's JSON, no code; " +
				"{kind:bash, script, timeout_sec≤120} — bash -c in the project folder, input on stdin and $PREV, needs Bash allowed for your agent; " +
				"{kind:code, code:\"<ts>\" | script_path:\"<relative to the project folder>\", lang:\"ts\"(default)|\"js\", params:{…}, timeout_sec≤300 (default 120, unless the admin changed them in the agents settings)} — a Code Mode script (as in wick_run_code: wick.call/callMany as the watch's run-as user) for \"tell me what is NEW\": " +
				"it gets input.snapshot (the snapshot it returned last fire, null on the first), input.prev (previous step's output) and input.params, and must return {changed:[…], snapshot, done?}; wick.file works in codemode/ of the watch's project folder; " +
				"empty changed = pending (no LLM), non-empty = ok and you are woken with changed as the result, done:true ends the watch; the snapshot is kept by wick between fires (only after a run without error), every run records the script hash. " +
				"Any step may add on_ok:\"next\"(default)|\"done\" and on_fail:\"done\"|\"pending\" (see ERRORS). " +
				"CONTRACT — EVERY step, at any position, ends one of 3 ways: OK → next step (on the last step, or with on_ok=done: finish, outcome success, you get that step's output); " +
				"PENDING → stop this tick, retry next tick, no LLM; FAIL → see ERRORS. " +
				"Per kind: connector ok = success, fail = error/timeout; code changed ≠ [] or done = ok, changed = [] = pending, throw/bad return/missing script_path = fail; bash exit 0 = ok, exit 1 = pending (always), other exit/timeout = fail; " +
				"check rules met = ok, not met = pending, any fail_rule met = fail (outcome fail — later steps do not run). " +
				"ERRORS (connector error/timeout, bash exit other than 0/1) on an every/cron watch are retried next tick and logged as result=error; after 5 in a row you get ONE notice (per error text) and the watch keeps running — set on_fail=\"done\" on a step to finish the watch as failed on its first error instead. " +
				"fail_rules met = explicit fail: one notice with stopped_at, reason and output, the watch is done (outcome fail), in stop and continue mode alike. " +
				"Timeout without finishing → one notice with outcome=timeout (continue mode: a short closing notice with how many notices were sent). " +
				"CHECK OPS: equals, not_equals, in, not_in (value = array), contains, not_contains, regex, exists, not_exists, gt, lt; path is a dot path (steps.0.name indexes arrays); a missing path never matches. " +
				"EXAMPLE Bitbucket pipeline → docker image (IN_PROGRESS = pending, polling without LLM; FAILED = you get the reason; COMPLETED = you get the image): " +
				"{\"action\":\"create\",\"type\":\"watch\",\"message\":\"Pipeline done — deploy the image, or report why it failed\",\"steps\":[" +
				"{\"name\":\"pipeline\",\"kind\":\"connector\",\"tool_id\":\"conn:<bitbucket_id>/get_pipeline\",\"params\":{\"workspace\":\"<ws>\",\"repo_slug\":\"<repo>\",\"pipeline_uuid\":\"{<uuid>}\"}}," +
				"{\"name\":\"selesai?\",\"kind\":\"check\",\"rules\":[{\"path\":\"state.name\",\"op\":\"equals\",\"value\":\"COMPLETED\"}],\"fail_rules\":[{\"path\":\"state.result.name\",\"op\":\"in\",\"value\":[\"FAILED\",\"ERROR\",\"STOPPED\"]}]}," +
				"{\"name\":\"image\",\"kind\":\"bash\",\"script\":\"echo \\\"registry/app:$(jq -r .build_number)\\\"\"}]}. " +
				"EXAMPLE notify as soon as a release tag exists (check with on_ok=done): steps=[{\"kind\":\"connector\",\"tool_id\":\"conn:<github_id>/get_latest_release\",\"params\":{…},\"on_fail\":\"pending\"}," +
				"{\"name\":\"tag ada?\",\"kind\":\"check\",\"on_ok\":\"done\",\"rules\":[{\"path\":\"tag_name\",\"op\":\"regex\",\"value\":\"^v1\\\\.4\"}]}]. " +
				"The create response names the id, steps, next check and timeout. " +
				"DIAGNOSE & FIX: action=runs id [result=error] → each run: run id, time, type, result, outcome, duration, stopped_at {index,name,kind,exit_code,decision: ok→done|pending|fail→done|fail→pending}, one-line reason " +
				"(\"step 2 'check 2': state.name = IN_PROGRESS (menunggu COMPLETED)\", \"step 1 'bash 1': exit 2 — jq: error\", \"step 1 'connector 1': error 404 not found\"); " +
				"action=run id run_id → every step: params (redacted), exit code, stdout/stderr ≤16KB, check verdicts {path,op,want,got,ok}, error, duration. " +
				"action=test id [steps=[…] unsaved] runs ONCE now, delivers nothing, changes nothing, returns the record. action=update id steps=[…] saves a fix (steps_rev +1). " +
				"action=resume revives a failed/done watch. action=delete id removes it with its history (action=cancel only stops it). " +
				"Only a watch's owner (or an admin) can change, test, read or delete it; limits: 10 live watches per user, 8 steps, 16KB script, 32 rules. Results are redacted and fenced as untrusted data. " +
				"Message schedules keep a run history too (action=runs).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{
						"type":        "string",
						"enum":        []string{"create", "list", "cancel", "delete", "pause", "resume", "reschedule", "update", "run_now", "test", "runs", "run"},
						"description": "create | list | cancel (stop, keep history) | delete (remove row + history) | pause | resume (also revives a failed/done watch) | reschedule | update (= reschedule; replace a watch's steps) | run_now | test (watch dry run) | runs | run.",
					},
					"type": map[string]any{
						"type":        "string",
						"enum":        []string{"message", "watch"},
						"description": "action=create: 'message' (default) delivers the message on every fire; 'watch' runs steps every fire with no LLM and delivers once when the last step matches (on_match=continue: on every NEW match). Watch takes every (≥10s, default 10s), cron, or run_at (one run, result always delivered).",
					},
					"on_match": map[string]any{
						"type":        "string",
						"enum":        []string{"stop", "continue"},
						"description": "type=watch (create, or update/reschedule): what a match does. 'stop' (default) notifies once and finishes. 'continue' notifies and keeps running, notifying again only when the match is new — the dedup key is the extract of the last check step that has one (else the output), so extract ONLY what marks new data (e.g. {build: build_number, branch: target.ref_name}), never durations or timestamps. Ends on timeout, cancel or fail_rules.",
					},
					"wake_on": map[string]any{
						"type":        "string",
						"description": "type=watch, action=create: subscribe the watch to plugin events, \"<plugin key>:<topic>\" (trailing * = prefix), e.g. \"gitlab_webhook:group/repo\". When that plugin publishes a matching event (a webhook it received) the watch runs AT ONCE with the event JSON as the first step's input, so the first step may be a check. With no every/cron the watch waits for events only — no polling; timeout still applies (default 24h). With every/cron it also keeps polling.",
					},
					"steps": map[string]any{
						"type": "array",
						"description": "type=watch (create, or reschedule to replace them): ordered steps, 1-8. kind=check: {\"kind\":\"check\",\"match\":\"all\",\"rules\":[{\"path\":\"state.name\",\"op\":\"equals\",\"value\":\"COMPLETED\"}],\"fail_rules\":[...],\"extract\":{\"state\":\"state.name\"}} (never first — it reads the previous step's JSON). " +
							"{\"name\":\"get pipeline\",\"kind\":\"connector\",\"tool_id\":\"conn:<connector_id>/<op>[@<account_id>]\",\"params\":{...}} — same tool_id/params as wick_execute (fetch the op schema first). " +
							"{\"name\":\"check\",\"kind\":\"bash\",\"script\":\"jq -e '.state.name==\\\"COMPLETED\\\"' >/dev/null && echo \\\"$PREV\\\" || exit 1\",\"timeout_sec\":30} — exit 0 matched, 1 pending, else error. " +
							"{\"name\":\"new rows\",\"kind\":\"code\",\"script_path\":\"watches/new_rows.ts\",\"params\":{\"table\":\"orders\"}} — returns {changed, snapshot, done?}; changed [] = pending. kind=go is not supported.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name":        map[string]any{"type": "string"},
								"kind":        map[string]any{"type": "string", "enum": []string{"connector", "bash", "check", "code"}},
								"match":       map[string]any{"type": "string", "enum": []string{"all", "any"}},
								"rules":       map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
								"fail_rules":  map[string]any{"type": "array", "items": map[string]any{"type": "object"}},
								"extract":     map[string]any{"type": "object"},
								"tool_id":     map[string]any{"type": "string"},
								"params":      map[string]any{"type": "object"},
								"script":      map[string]any{"type": "string"},
								"code":        map[string]any{"type": "string", "description": "kind=code: inline TS/JS script (≤64KB). Use this or script_path."},
								"script_path": map[string]any{"type": "string", "description": "kind=code: script file relative to the project folder (no .., no absolute path, read fresh on every fire)."},
								"lang":        map[string]any{"type": "string", "enum": []string{"ts", "js"}, "description": "kind=code: default ts."},
								"timeout_sec": map[string]any{"type": "integer"},
								"on_ok":       map[string]any{"type": "string", "enum": []string{"next", "done"}},
								"on_fail":     map[string]any{"type": "string", "enum": []string{"done", "pending"}, "description": "On an error: every/cron watches retry by default (pending); \"done\" set here finishes the watch as failed on the first error. A check step's fail_rules always finish it unless this is \"pending\"."},
							},
							"required": []string{"kind"},
						},
					},
					"result": map[string]any{
						"type":        "string",
						"description": "action=runs: only runs with this result — error, pending, matched (watch) or delivered, failed (message). result=error is the place to start when a watch fails.",
					},
					"timeout": map[string]any{
						"type":        "string",
						"description": "type=watch: stop after this long (one timeout notice). Default 24h with every, off with cron (and run_at); \"off\" (or 0/none) = no limit — runs until match, fail or cancel. No maximum, e.g. 30m, 6h, 48h, 7d.",
					},
					"run_id": map[string]any{
						"type":        "string",
						"description": "action=run: the run id from action=runs.",
					},
					"status": map[string]any{
						"type":        "string",
						"description": "action=list: comma-separated statuses to include. Default is everything that can still fire: pending, active, and paused (a paused schedule is live — it keeps its place in the cadence). Use 'all' for every status, 'paused' for only the suspended ones, or e.g. 'done,failed' to inspect history.",
					},
					"limit": map[string]any{
						"type":        "integer",
						"description": "action=list: max rows to return. Default 50, max 500.",
					},
					"session_id": map[string]any{
						"type": "string",
						"description": "action=create: the existing session to deliver into. OMIT IT to schedule THIS conversation — that is the default. Pass it only for another session; mutually exclusive with project_id. " +
							"action=list: everything RELATED to that session — schedules targeting it, project jobs created from it, project jobs of its project, and schedules whose last fire landed in it. Narrow with target_session_id if you only want the ones that deliver INTO it.",
					},
					"target_session_id": map[string]any{
						"type":        "string",
						"description": "action=list: only schedules that deliver INTO this session (session-scoped ones targeting it). Stricter than session_id, which also matches project jobs merely created from it.",
					},
					"project_id": map[string]any{
						"type":        "string",
						"description": "action=create: run in this project instead of an existing session — each fire gets its own new session (clean context). Mutually exclusive with session_id. action=list: optional filter to one project.",
					},
					"session_mode": map[string]any{
						"type":        "string",
						"enum":        []string{"existing", "new", "template"},
						"description": "How the target session is picked at each fire. 'existing' (default with session_id) reuses that session. 'new' (default with project_id) opens a fresh session per fire. 'template' renders session_template and reuses the session when it already exists.",
					},
					"session_template": map[string]any{
						"type":        "string",
						"description": "session_mode=template: session-id pattern rendered at fire time. Placeholders: {date} 2026-08-13, {datetime} 2026-08-13-0900, {ym} 2026-08, {run} fire number, {id} schedule id. E.g. 'daily-report-{date}'. A pattern with no placeholder always reuses that one session.",
					},
					"run_at": map[string]any{
						"type":        "string",
						"description": "One-shot timing. RFC3339 (2026-07-09T12:40:00Z) or a relative duration, with or without the '+' (e.g. 30s, +90m, 2h, +1d). Seconds/minutes/hours/days all work. Must be in the future. Omit when using every/cron. Works for type=watch too: the steps run once then and the result is always delivered.",
					},
					"every": map[string]any{
						"type":        "string",
						"description": "Recurring interval, e.g. 30s, 5m, 90s, 1h30m, 1d. Fires repeatedly this far apart. Mutually exclusive with run_at/cron.",
					},
					"cron": map[string]any{
						"type":        "string",
						"description": "Recurring 5-field cron (min hour dom mon dow), e.g. '0 9 * * 1' = every Monday 09:00. IMPORTANT: matched against the wick SERVER's local timezone, not UTC and not the user's — confirm the intended zone before scheduling anything hour-sensitive (a morning report set in the wrong zone is hours off). Mutually exclusive with run_at/every.",
					},
					"max_runs": map[string]any{
						"type":        "integer",
						"description": "action=create/reschedule (recurring): stop after this many fires. 0/omitted = no cap.",
					},
					"message": map[string]any{
						"type":        "string",
						"description": "action=create/reschedule: the message to deliver as a user turn when it fires (max 8000 chars). Write it to your future self.",
					},
					"agent_name": map[string]any{
						"type":        "string",
						"description": "action=create: optional pool agent to route to. Default 'main'.",
					},
					"run_as_user_id": map[string]any{
						"type":        "string",
						"description": "action=create/reschedule, ADMIN ONLY: run every fire as this user instead of the schedule's owner. Leave it unset in normal use — a fire already runs as the owner, which is what makes a scheduled run behave like the creator running it by hand. Set it only when a job legitimately needs somebody else's access; pass \"\" to clear it. A fire whose run-as user is later removed or un-approved FAILS rather than falling back, so a disabled account stops its jobs instead of quietly running them as something else.",
					},
					"id": map[string]any{
						"type":        "string",
						"description": "action=cancel/pause/resume/reschedule/run_now/runs/run: the schedule id (sm_...).",
					},
				},
				"required": []string{"action"},
			},
			Annotations: &ToolAnnotation{
				Title:           "Schedule message",
				ReadOnlyHint:    PtrBool(false),
				DestructiveHint: PtrBool(false),
				IdempotentHint:  PtrBool(false),
			},
		},
	}
}
