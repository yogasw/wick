package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/accessreq"
	"github.com/yogasw/wick/internal/connectors"
)

// AccessRequests backs wick_request_access. Wired by the server; nil
// leaves the tool answering that access requests are not available.
var AccessRequests interface {
	Create(ctx context.Context, in accessreq.CreateInput) (accessreq.View, error)
	ViewFor(ctx context.Context, id, viewerID string) (accessreq.View, error)
	Cancel(ctx context.Context, id, sessionID string) error
	SessionRequests(ctx context.Context, sessionID string, limit int) ([]accessreq.View, error)
}

const accessRequestTool = "wick_request_access"

// AccessRequestDescriptor is the wick_request_access descriptor.
// AccessRequestsOn reports whether a session's project turned access
// requests on (wired at boot). nil = off everywhere: the tool is not
// listed and refuses.
var AccessRequestsOn func(sessionID string) bool

// AccessRequestListed reports whether wick_request_access is shown to a
// session.
func AccessRequestListed(sessionID string) bool {
	return AccessRequestsOn != nil && sessionID != "" && AccessRequestsOn(sessionID)
}

func AccessRequestDescriptor() ToolDescriptor {
	return ToolDescriptor{
		Name: accessRequestTool,
		Description: "Ask a person to approve connector actions YOUR access cannot run (wick_execute refused them: " +
			"\"not allowed for this agent\", a read-only grant, a role that may only read, or an access rule that holds the call " +
			"for a person). Try wick_execute FIRST: an action a project auto_approve rule covers already runs on a plain wick_execute, " +
			"as the rule's owner, with no card, so never file a request for it up front. Use it too for an action your access DOES allow when your instructions say that target needs a " +
			"person's approval first (a post to another team's channel, say): file it here instead of running it. One request carries up to 50 " +
			"exact actions ({tool_id, params}, the same shape as wick_execute). A card appears where this conversation lives " +
			"(the Slack thread, the web); an approver opens it, sees every action with its real parameters, and decides each " +
			"one: once, for 1 / 8 / 24 hours or for this session (same operation on the same target, and the same config_override, only), or deny (standing access is a rule, set in the project settings, Access requests). Approved actions run with the APPROVER's access — you do NOT run " +
			"them again. When a rule approves EVERY action, the request runs inline and returns auto_ran: true with the results (no card unless show_card): carry on as after a normal execute. " +
			"Otherwise this call returns at once with status pending: say what you asked for and END YOUR TURN; the " +
			"outcome of every action is delivered to this conversation later. An approval holds for those exact parameters " +
			"only; changed parameters need a new request. Never ask for something the user did not want done. " +
			"To propose a project's access rule (only when a person asked for it), use tool_id conn:wick-access-rules/save_rule " +
			"with params {project_id, doc: the rule as YAML, rule_id: to change an existing one, reason}; it is saved only when " +
			"the project's owner or an admin approves it. " +
			"Works only where the session's project turned access requests on (project settings); elsewhere it refuses and a refused op simply stays refused. " +
			"ONE CARD PER PLAN STEP: put the whole step in one request (actions run in order and stop at the first failure; the rest is skipped) instead of many small cards. " +
			"Give each step a stable key (e.g. \"deploy-step-2\"). Filing the same key again REPLACES the earlier card while none of it was decided (it becomes v2, the old card says \"replaced\"); " +
			"once part of it ran, the new one follows it instead. supersedes=<id> replaces another untouched request explicitly. " +
			"after=<id or key>: the card can be approved any time but runs only after that request finished OK, and is skipped when it did not. " +
			"A create that repeats a pending request's tool and target is refused with how to replace it; pass force=true only to keep both cards on purpose. " +
			"Every turn opens with an [access requests] line listing this session's requests, so check it before filing. " +
			"action=list shows every request of this session, action=status reads one, action=cancel withdraws one, action=rules reads this project's access rules (rule_id, rev, YAML; read-only). " +
			"Do not post the payload or a \"card X ran\" message to the thread yourself: the card shows the summary, a payload file and the result. " +
			"When you tell the person, keep it to one line (\"waiting for approval\"): never repeat the request id, who can approve, the params or config_override; the card already shows them.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{"type": "string", "enum": []string{"create", "status", "cancel", "list", "rules"},
					"description": "create (default), list, status, cancel, or rules (read this project's access rules: rule_id, rev, YAML)."},
				"key":        map[string]any{"type": "string", "description": "create: a stable name for this plan step, e.g. \"deploy-step-2\". The same key again replaces the untouched earlier card (v2) or follows the one that already ran."},
				"supersedes": map[string]any{"type": "string", "description": "create: id (or key) of an untouched request of this session that this one replaces."},
				"after":      map[string]any{"type": "string", "description": "create: id or key of a request of this session that must finish OK before this one runs."},
				"force":      map[string]any{"type": "boolean", "description": "create: file even when a pending request has the same tool and target (rare; normally replace it with key)."},
				"show_card":  map[string]any{"type": "boolean", "description": "create: post the card even when a rule auto-approves every action. Default false: such a request runs inline like a plain execute and returns its results, no card. Set it only when the person asked to see the card."},
				"actions": map[string]any{
					"type":        "array",
					"description": "create: the actions to approve, in order.",
					"items": map[string]any{
						"type":     "object",
						"required": []string{"tool_id"},
						"properties": map[string]any{
							"tool_id": map[string]any{"type": "string", "description": "conn:<connector_id>/<op_key> exactly as wick_execute takes it."},
							"params":  map[string]any{"type": "object", "description": "The exact parameters the action runs with. To run it with a few config keys set differently for this call only (when the connector lists them as overridable, e.g. an op off because mode is read), add config_override: {\"mode\": \"write\"} here; such an action is approved once, by someone who may configure the connector."},
							"fill":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Parameter names the APPROVER types in on the card when approving, for values only a person has (a fresh token, a password, an OTP). Leave them out of params: the card asks for them, they reach the action only, are never stored and never shown to you. Such an action is approved once, never auto-approved."},
						},
					},
				},
				"reason":     map[string]any{"type": "string", "description": "create (required): one or two plain sentences for the approver: WHAT each action changes (which record, field or draft, from what to what) and WHY (the case it fixes). Shown on the card as your claim, so the approver can decide without opening the web."},
				"request_id": map[string]any{"type": "string", "description": "status / cancel: the request id create returned (or its key)."},
			},
		},
		Annotations: &ToolAnnotation{Title: "Request access", ReadOnlyHint: PtrBool(false), DestructiveHint: PtrBool(false)},
	}
}

// WickRequestAccess handles wick_request_access.
func WickRequestAccess(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, args map[string]any) {
	ctx := r.Context()
	sessionID := ResolveCallSession(SessionOf(r), "")
	if AccessRequests == nil {
		rsp.ToolError(w, req.ID, "access requests are not available on this wick", accessRequestTool)
		return
	}
	if sessionID == "" || !SessionTrusted(ctx, sessionID) {
		rsp.ToolError(w, req.ID, "access requests are only available from an agent session", accessRequestTool)
		return
	}
	action, _ := args["action"].(string)
	switch strings.TrimSpace(action) {
	case "", "create":
	case "list":
		vs, err := AccessRequests.SessionRequests(ctx, sessionID, 30)
		rows := make([]map[string]any, 0, len(vs))
		for _, v := range vs {
			rows = append(rows, accessListRow(v))
		}
		writeAccessResult(w, req, rsp, map[string]any{"requests": rows}, err)
		return
	case "status":
		id, _ := args["request_id"].(string)
		v, err := accessViewByRef(ctx, sessionID, strings.TrimSpace(id))
		writeAccessResult(w, req, rsp, accessSummary(v), err)
		return
	case "cancel":
		id, _ := args["request_id"].(string)
		v, err := accessViewByRef(ctx, sessionID, strings.TrimSpace(id))
		if err == nil {
			err = AccessRequests.Cancel(ctx, v.ID, sessionID)
		}
		writeAccessResult(w, req, rsp, map[string]any{"request_id": v.ID, "status": accessreq.StatusCancelled}, err)
		return
	case "rules":
		rl, ok := AccessRequests.(interface {
			SessionRules(ctx context.Context, sessionID string) (string, []accessreq.SessionRule, error)
		})
		if !ok {
			rsp.ToolError(w, req.ID, "reading rules is not available on this wick", accessRequestTool)
			return
		}
		pid, rules, err := rl.SessionRules(ctx, sessionID)
		writeAccessResult(w, req, rsp, map[string]any{"project_id": pid, "rules": rules,
			"note": "Read-only. To change one, propose save_rule with its rule_id (a person approves it)."}, err)
		return
	default:
		rsp.ToolError(w, req.ID, "action must be create, list, status, cancel or rules", accessRequestTool)
		return
	}
	raw, _ := args["actions"].([]any)
	in := accessreq.CreateInput{SessionID: sessionID, AgentID: connectors.AgentIDOf(ctx)}
	in.Key, _ = args["key"].(string)
	in.Supersedes, _ = args["supersedes"].(string)
	in.After, _ = args["after"].(string)
	in.Force, _ = args["force"].(bool)
	in.ShowCard, _ = args["show_card"].(bool)
	in.Reason, _ = args["reason"].(string)
	in.Reason = strings.TrimSpace(in.Reason)
	if in.Reason == "" {
		rsp.ToolError(w, req.ID, "reason is required: one or two sentences saying what the actions change and why, for the approver", accessRequestTool)
		return
	}
	for i, a := range raw {
		m, _ := a.(map[string]any)
		toolID, _ := m["tool_id"].(string)
		connectorID, opKey, accountID, err := ParseToolIDFull(strings.TrimSpace(toolID))
		if err != nil {
			rsp.ToolError(w, req.ID, "actions["+itoa(i)+"].tool_id: "+err.Error(), accessRequestTool)
			return
		}
		params, _ := m["params"].(map[string]any)
		var fill []string
		if fl, ok := m["fill"].([]any); ok {
			for _, f := range fl {
				if k, ok := f.(string); ok {
					fill = append(fill, k)
				}
			}
		}
		in.Actions = append(in.Actions, accessreq.ActionInput{ConnectorID: connectorID, OpKey: opKey, AccountID: accountID, Params: params, Fill: fill})
	}
	v, err := AccessRequests.Create(ctx, in)
	out := accessSummary(v)
	if err == nil {
		out["next"] = "Tell the person what you asked for and end your turn. The outcome arrives in this conversation; approved actions run on their own — do not run them yourself."
		if v.AutoRan {
			out["next"] = autoRanNext
		}
	}
	writeAccessResult(w, req, rsp, out, err)
}

// accessReplyNote tells the agent how to word its reply: the card already
// shows everything an approver needs, so repeating its id, who may approve
// or the raw parameters only leaks details into the conversation.
const accessReplyNote = "The card is already posted where this conversation lives. In your reply do NOT repeat the request id, " +
	"who can approve or decided, the params or any config_override. One short line is enough, e.g. \"Waiting for approval.\""

// autoRanNext is the guidance when a rule approved every action: they
// already ran inside this call and no card was posted.
const autoRanNext = "A rule approved every action, so they already ran in this call and no card was posted: the results are in actions. " +
	"Carry on with your work as after a normal execute; do not run them again and do not say you are waiting for approval. " +
	"Next time call wick_execute directly for actions like these: the same rule approves them there, no request needed."

// accessSummary is the request as the agent sees it: outcomes and, at
// most, the approver group label from a rule. No person's name is
// returned: agents copied it into client threads.
func accessSummary(v accessreq.View) map[string]any {
	items := make([]map[string]any, 0, len(v.Items))
	var groups []string
	seen := map[string]bool{}
	for _, it := range v.Items {
		m := map[string]any{
			"n": it.Idx + 1, "tool": it.ConnectorKey + "." + it.OpKey, "status": it.Status,
		}
		if it.Target != "" {
			m["target"] = it.Target
		}
		if it.Mode != "" {
			m["mode"] = it.Mode
		}
		if it.Note != "" {
			m["note"] = it.Note
		}
		if it.Error != "" {
			m["error"] = it.Error
		}
		if it.Result != "" {
			m["result"] = it.Result
		}
		items = append(items, m)
		if g := strings.TrimSpace(it.ApproversText); g != "" && !seen[g] {
			seen[g] = true
			groups = append(groups, g)
		}
	}
	out := map[string]any{"request_id": v.ID, "status": v.Status, "pending": v.Pending, "actions": items, "reply_note": accessReplyNote}
	if v.AutoRan {
		out["auto_ran"] = true
		delete(out, "reply_note")
	}
	if v.Key != "" {
		out["key"] = v.Key
	}
	if v.Version > 1 {
		out["version"] = v.Version
	}
	if v.AfterRef != nil {
		out["after"] = map[string]any{"request_id": v.AfterRef.ID, "name": v.AfterRef.Name(), "state": v.AfterState}
	}
	if v.Replacement != nil {
		out["replaced_by"] = v.Replacement.ID
	}
	if len(groups) > 0 {
		out["approver_group"] = strings.Join(groups, "; ")
	}
	return out
}

func writeAccessResult(w http.ResponseWriter, req RPCRequest, rsp Responder, out any, err error) {
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), accessRequestTool)
		return
	}
	b, _ := json.Marshal(out)
	rsp.WriteResult(w, req.ID, ToolCallResult{Content: []ToolContent{{Type: "text", Text: string(b)}}})
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

// accessViewByRef finds a request of this session by id, id prefix or
// key (its newest version).
func accessViewByRef(ctx context.Context, sessionID, ref string) (accessreq.View, error) {
	if ref == "" {
		return accessreq.View{}, accessreq.ErrNotFound
	}
	if v, err := AccessRequests.ViewFor(ctx, ref, ""); err == nil {
		if v.SessionID != sessionID {
			return accessreq.View{}, accessreq.ErrNotFound
		}
		return v, nil
	}
	vs, err := AccessRequests.SessionRequests(ctx, sessionID, 100)
	if err != nil {
		return accessreq.View{}, err
	}
	for _, v := range vs { // newest first: a key names its latest version
		if v.Key == ref || (len(ref) >= 8 && strings.HasPrefix(v.ID, ref)) {
			return v, nil
		}
	}
	return accessreq.View{}, accessreq.ErrNotFound
}

// accessListRow is one request in action=list: like a todo line.
func accessListRow(v accessreq.View) map[string]any {
	row := map[string]any{
		"request_id": v.ID, "status": v.Status, "version": v.Version, "actions": len(v.Items),
		"counts": accessreq.CountsLine(v.Counts), "created_at": v.CreatedAt.Format(time.RFC3339),
	}
	if v.Key != "" {
		row["key"] = v.Key
	}
	if v.AfterRef != nil {
		row["after"] = v.AfterRef.Name()
		row["after_state"] = v.AfterState
	}
	if v.Replacement != nil {
		row["replaced_by"] = v.Replacement.ID
	}
	if v.URL != "" {
		row["url"] = v.URL
	}
	for _, it := range v.Items {
		if it.Status == accessreq.ItemError {
			row["stopped_at"] = map[string]any{"n": it.Idx + 1, "tool": it.ConnectorKey + "." + it.OpKey, "error": it.Error}
			break
		}
	}
	return row
}
