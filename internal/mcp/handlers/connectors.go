package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/pkg/connector"
)

// connectorSummary is one entry in the wick_list response.
type connectorSummary struct {
	ID          string `json:"id"`
	Connector   string `json:"connector"`
	Description string `json:"description"`
	// OperatorNote is the per-instance AI description an admin typed by hand
	// (entity.Connector.Description) — separate from the built-in Description so
	// the LLM can tell it's an operator-authored instruction (access rules, team
	// notes, constraints) deserving extra attention, not product copy. Omitted
	// when blank.
	OperatorNote string `json:"operator_note,omitempty"`
	TotalTools   int    `json:"total_tools"`
	Status       string `json:"status"`
	// Kind is "connector" for a standard instance or "account" for a
	// connected OAuth account entry. Use kind to distinguish bot vs personal.
	Kind string `json:"kind"`
	// ParentID is the connector row ID when Kind == "account".
	ParentID string `json:"parent_id,omitempty"`
}

type ListResult struct {
	Connectors      []connectorSummary `json:"connectors"`
	TotalConnectors int                `json:"total_connectors"`
	TotalTools      int                `json:"total_tools"`
	// SessionConfigBases lists connectors that CAN be cloned into a
	// per-session instance (capability + admin opt-in) but aren't shown as
	// usable tools until added. Populated only when session_id is passed,
	// so the agent can proactively offer to spin one up. Add via
	// wick_session_workspace action=add base_key=<base_key>.
	SessionConfigBases []sessionBaseHint `json:"session_config_bases,omitempty"`
	// HiddenCount is how many instances the caller hid for themselves
	// (Hide for me) were left out; HiddenNote tells the agent how to get
	// them back. Both omitted when nothing was skipped.
	HiddenCount int    `json:"hidden_count,omitempty"`
	HiddenNote  string `json:"hidden_note,omitempty"`
}

// sessionBaseHint names a connector the caller may clone into the current
// session workspace.
type sessionBaseHint struct {
	BaseKey string `json:"base_key"`
	Label   string `json:"label"`
}

type searchTool struct {
	ToolID      string `json:"tool_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Destructive bool   `json:"destructive"`
}

type searchGroup struct {
	ID           string       `json:"id"`
	Connector    string       `json:"connector"`
	Description  string       `json:"description"`
	OperatorNote string       `json:"operator_note,omitempty"`
	Status       string       `json:"status"`
	Tools        []searchTool `json:"tools"`
}

type searchResult struct {
	Connectors []searchGroup `json:"connectors"`
	Total      int           `json:"total"`
	Query      string        `json:"query"`
	// HiddenCount counts only hidden instances that matched the query.
	HiddenCount int    `json:"hidden_count,omitempty"`
	HiddenNote  string `json:"hidden_note,omitempty"`
}

type toolDetail struct {
	ToolID      string `json:"tool_id,omitempty"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Destructive bool   `json:"destructive"`
	Category    string `json:"category,omitempty"`
	// Unavailable is set for an op the instance's config switched off: it
	// is listed so the agent knows it exists. In list mode it has no
	// tool_id; asked for by its op key it carries its tool_id and schema, so
	// an access request (with a config override when allowed) can name it.
	Unavailable string `json:"unavailable,omitempty"`
	// InputSchema is a pointer so it can be omitted in list mode
	// (wick_get without a category). It is populated only when the caller
	// scopes the request to a single category.
	InputSchema *JSONSchema `json:"input_schema,omitempty"`
	// TS is the op as a wick_run_code line (op schema level only).
	TS string `json:"ts,omitempty"`
	// Signature is the compact param list ("op(id: string, live?: boolean)")
	// on frequent entries, enough to call wick_execute without a schema.
	Signature string `json:"signature,omitempty"`
	// Note is the curated one-line pitfall/usage note of this op.
	Note string `json:"note,omitempty"`
}

// categoryDetail is one group entry in the wick_get list-mode response.
type categoryDetail struct {
	Category    string `json:"category"`
	Description string `json:"description"`
	TotalTools  int    `json:"total_tools"`
	// UnavailableTools counts the category's ops the instance's config
	// switched off — listed with a reason when the category is opened.
	UnavailableTools int `json:"unavailable_tools,omitempty"`
	// Summary is what the group can do, from its op names
	// ("list · get · logs · deploy · delete⚠"), so an op that is never used
	// is still known to exist without opening the group.
	Summary string `json:"summary,omitempty"`
}

type connectorDetail struct {
	ID           string `json:"id"`
	Connector    string `json:"connector"`
	Description  string `json:"description"`
	OperatorNote string `json:"operator_note,omitempty"`
	// Categories lists the op groups when wick_get is called without a
	// category argument (list mode). The caller picks one and re-calls
	// wick_get with category=<title> to get the op schemas.
	Categories []categoryDetail `json:"categories,omitempty"`
	// Frequent lists the ops used most (or pinned) on this instance, with
	// a call signature: call wick_execute on them directly.
	Frequent []toolDetail `json:"frequent,omitempty"`
	// Tools carries the per-op schemas. In list mode (no category arg) it
	// holds lightweight entries WITHOUT input_schema; in scoped mode (a
	// category was supplied) it holds the full schemas for that category.
	Tools []toolDetail `json:"tools"`
}

// WickList renders the connector catalogue for one caller: every instance
// their tags reach, plus — for OAuth instances — the connected accounts they
// may run as. Accounts are per-user by default (see
// connectors.AccountVisibleTo), so two people listing the same multi-account
// instance each see the connector plus their OWN account, not the whole pool.
func WickList(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, args map[string]any, tagIDs []string, user *entity.User) {
	callerID, isAdmin := callerIdentity(user)
	// The filtering lives in VisibleCatalog so the agent checklist offers
	// exactly what this listing shows.
	catalog, err := svc.VisibleCatalog(r.Context(), callerID, tagIDs, isAdmin)
	if err != nil {
		rsp.ToolError(w, req.ID, "list connectors: "+err.Error(), "")
		return
	}
	// Hide for me is a per-user display preference, not access: it is
	// applied here and never in VisibleCatalog, which also feeds the agent
	// checklist and team grants. An account entry goes with its parent.
	var hidden map[string]bool
	if user != nil && !argBool(args, "include_hidden") {
		hidden = user.Metadata.HiddenConnectorSet()
	}
	hiddenCount := 0
	summaries := make([]connectorSummary, 0, len(catalog))
	totalTools := 0
	for _, e := range catalog {
		row, mod, count := e.Row, e.Module, len(e.Ops)
		if hidden[row.ID] {
			hiddenCount++
			continue
		}
		totalTools += count
		// Always add the connector entry itself.
		summaries = append(summaries, connectorSummary{
			ID:           row.ID,
			Connector:    row.Label,
			Description:  mod.Meta.Description,
			OperatorNote: strings.TrimSpace(row.Description),
			TotalTools:   count,
			Status:       e.Status,
			Kind:         "connector",
		})
		// For OAuth connectors, also add one entry per connected account.
		for _, acc := range e.Accounts {
			summaries = append(summaries, connectorSummary{
				ID:        row.ID + "/" + acc.ID,
				Connector: row.Label + " – @" + acc.DisplayName,
				Description: mod.Meta.Description +
					" (running as @" + acc.DisplayName + ")",
				TotalTools: count,
				Status:     e.Status,
				Kind:       "account",
				ParentID:   row.ID,
			})
		}
	}
	// Session-workspace instances: ephemeral connectors scoped to the
	// caller's session, listed only when a session_id is passed. They
	// appear like brand-new connectors but live and die with the session.
	// Never filtered by Hide for me: the user added them on purpose.
	var sessionBases []sessionBaseHint
	if sid := CallSession(r, args); sid != "" {
		sessSummaries, sessTools := sessionInstanceSummaries(svc, layout, sid)
		summaries = append(summaries, sessSummaries...)
		totalTools += sessTools
		// Connectors that COULD be cloned per-session — surfaced so the
		// agent knows the option exists without being asked.
		sessionBases = sessionConfigBases(r, svc, tagIDs, isAdmin)
	}

	rsp.ToolJSON(w, req.ID, ListResult{
		Connectors:         summaries,
		TotalConnectors:    len(summaries),
		TotalTools:         totalTools,
		SessionConfigBases: sessionBases,
		HiddenCount:        hiddenCount,
		HiddenNote:         hiddenNote(hiddenCount),
	})
}

// argBool reads an optional boolean argument, accepting the string "true"
// as well since some providers send booleans as strings.
func argBool(args map[string]any, key string) bool {
	switch v := args[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return false
}

// hiddenNote is the hint attached to wick_list / wick_search when instances
// the caller hid for themselves were left out. Empty when none were.
func hiddenNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("%d connector(s) hidden by you — pass include_hidden:true to see them", n)
}

// hiddenSetFromCtx returns the instance ids the authenticated caller hid for
// themselves, or nil when there is no caller (synthetic/test transports).
func hiddenSetFromCtx(ctx context.Context) map[string]bool {
	if u := login.GetUser(ctx); u != nil {
		return u.Metadata.HiddenConnectorSet()
	}
	return nil
}

// callerIdentity unpacks the two things the listing gates on — who is asking
// and whether they are an admin — tolerating a nil user (test transports).
func callerIdentity(user *entity.User) (userID string, isAdmin bool) {
	if user == nil {
		return "", false
	}
	return user.ID, user.IsAdmin()
}

// callerIDFromCtx reads the authenticated caller the auth middleware stamped
// on the request, for the handlers and helpers that are handed tagIDs +
// isAdmin but no user value. Visibility needs the id as well now that a row's
// creator reaches it by ownership, and the tagIDs those callers pass are
// derived from this same principal — so taking the id from the context is the
// same answer without threading a parameter through every helper.
//
// Empty when unauthenticated, which ownership treats as "no owner match"
// rather than "matches every ownerless row".
func callerIDFromCtx(ctx context.Context) string {
	if u := login.GetUser(ctx); u != nil {
		return u.ID
	}
	return ""
}

func WickSearch(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, args map[string]any, tagIDs []string, isAdmin bool) {
	query, _ := args["query"].(string)
	query = strings.TrimSpace(query)
	if query == "" {
		rsp.ToolError(w, req.ID, "query is required", "")
		return
	}
	rows, err := svc.ListVisibleTo(r.Context(), callerIDFromCtx(r.Context()), tagIDs, isAdmin)
	if err != nil {
		rsp.ToolError(w, req.ID, "search: "+err.Error(), "")
		return
	}
	needle := strings.ToLower(query)
	// Same Hide for me filter as wick_list; only hidden instances that
	// would have matched are counted so the note stays relevant.
	var hidden map[string]bool
	if !argBool(args, "include_hidden") {
		hidden = hiddenSetFromCtx(r.Context())
	}
	hiddenCount := 0
	groups := make([]searchGroup, 0)
	total := 0
	// Curated keywords and notes widen the match ("revert" finds rollback).
	prefs := svc.OpPrefs(r.Context(), "")
	for _, row := range rows {
		if row.Key == wickManagerKey {
			continue // surfaced as top-level wick_manager_* tools, not via meta-tools
		}
		mod, ok := svc.Module(row.Key)
		if !ok {
			continue
		}
		// Type-level off-switch: a disabled connector type is hidden from the
		// LLM entirely (the manager UI still shows it with a Disabled badge).
		if !svc.TypeEnabled(row.Key) {
			continue
		}
		states, err := svc.OperationStates(r.Context(), row.ID, row.Key)
		if err != nil {
			continue
		}
		matched := make([]searchTool, 0)
		for _, op := range mod.AllOps() {
			if !states[op.Key] {
				continue
			}
			hay := strings.ToLower(row.Label + " " + op.Name + " " + op.Description)
			if p, ok := prefs[row.ID+"/"+op.Key]; ok {
				hay += " " + strings.ToLower(p.Keywords+" "+p.Note)
			}
			if !strings.Contains(hay, needle) {
				continue
			}
			searchDesc := op.Description
			if op.Destructive {
				searchDesc += " ⚠ DESTRUCTIVE: Always confirm with the user before executing this operation."
			}
			matched = append(matched, searchTool{
				ToolID:      FormatToolID(row.ID, op.Key),
				Name:        op.Name,
				Description: searchDesc,
				Destructive: op.Destructive,
			})
		}
		if len(matched) == 0 {
			continue
		}
		status := svc.Status(row)
		if status == "needs_setup" {
			continue
		}
		if hidden[row.ID] {
			hiddenCount++
			continue
		}
		total += len(matched)
		groups = append(groups, searchGroup{
			ID:           row.ID,
			Connector:    row.Label,
			Description:  mod.Meta.Description,
			OperatorNote: strings.TrimSpace(row.Description),
			Status:       status,
			Tools:        matched,
		})
	}
	// Session-workspace instances: matched only when a session_id is
	// passed, same as wick_list. Without this, searching for a connector
	// the user spun up for this session returns nothing.
	if sid := CallSession(r, args); sid != "" {
		sg, st := sessionInstanceSearch(svc, layout, sid, needle)
		groups = append(groups, sg...)
		total += st
	}

	rsp.ToolJSON(w, req.ID, searchResult{
		Connectors:  groups,
		Total:       total,
		Query:       query,
		HiddenCount: hiddenCount,
		HiddenNote:  hiddenNote(hiddenCount),
	})
}

func WickGet(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, args map[string]any, tagIDs []string, isAdmin bool) {
	rawID, _ := args["id"].(string)
	rawID = strings.TrimSpace(rawID)
	// id may be composite "connectorID/accountID" from wick_list account entries.
	connectorID, scopedAccountID, _ := strings.Cut(rawID, "/")
	if connectorID == "" {
		rsp.ToolError(w, req.ID, "id is required", "")
		return
	}
	// The drill-down selector accepts a category title or an op key. Accept a
	// few arg names so the LLM can pass whichever reads naturally.
	selector := firstNonEmpty(args, "selector", "category", "op_key")
	// Session-workspace instance: resolve from the session file and render
	// the base module's category list / op list / op schema, no DB row involved.
	if target, ok, err := SessionInstanceForCaller(r.Context(), layout, CallSession(r, args), connectorID); err != nil {
		rsp.ToolError(w, req.ID, err.Error(), connectorID)
		return
	} else if ok {
		detail, found, derr := sessionInstanceDetail(svc, target, connectorID, selector)
		if !found {
			rsp.ToolError(w, req.ID, "session connector base module not registered", connectorID)
			return
		}
		if derr != nil {
			rsp.ToolError(w, req.ID, derr.Error(), connectorID)
			return
		}
		rsp.ToolJSON(w, req.ID, detail)
		return
	}
	allowed, err := svc.IsVisibleTo(r.Context(), connectorID, callerIDFromCtx(r.Context()), tagIDs, isAdmin)
	if err != nil || !allowed {
		rsp.ToolError(w, req.ID, svc.AccessDeniedMessage(r.Context(), "connector", connectorID, callerIDFromCtx(r.Context()), tagIDs, isAdmin), connectorID)
		return
	}
	row, err := svc.Get(r.Context(), connectorID)
	if err != nil {
		rsp.ToolError(w, req.ID, "get connector: "+err.Error(), connectorID)
		return
	}
	// Type-level off-switch: a disabled connector type is invisible to the LLM,
	// matching wick_list (the manager UI still shows it with a Disabled badge).
	if !svc.TypeEnabled(row.Key) {
		rsp.ToolError(w, req.ID, "connector not found or not accessible", connectorID)
		return
	}
	// Custom MCP connectors lazily re-sync their live tool catalog here
	// (throttled), so the schemas the LLM reads are near-fresh without
	// wick_list paying a network round-trip per call.
	svc.CatalogRefresh(r.Context(), row.Key, row.ID)
	mod, ok := svc.Module(row.Key)
	if !ok {
		rsp.ToolError(w, req.ID, "connector module not registered", connectorID)
		return
	}
	states, err := svc.OperationStates(r.Context(), row.ID, row.Key)
	if err != nil {
		rsp.ToolError(w, req.ID, "load operation states: "+err.Error(), connectorID)
		return
	}
	toolIDFor := func(opKey string) string {
		if scopedAccountID != "" {
			return FormatToolIDWithAccount(row.ID, opKey, scopedAccountID)
		}
		return FormatToolID(row.ID, opKey)
	}
	off := svc.ConfigOffOps(r.Context(), row.ID, row.Key, SessionOf(r))
	detail, err := buildConnectorDetail(mod, row.ID, row.Label, row.Description, selector, toolIDFor,
		func(opKey string) bool { return states[opKey] },
		func(opKey string) string { return off[opKey] })
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), connectorID)
		return
	}
	decorateDetail(r.Context(), svc, mod, row.ID, selector, &detail, toolIDFor, func(opKey string) bool { return states[opKey] })
	rsp.ToolJSON(w, req.ID, detail)
}

// buildConnectorDetail renders a wick_get response across three drill-down
// levels, selected by the `selector` argument. This keeps the LLM's context
// from ballooning: a connector with dozens of ops never dumps every op (let
// alone every schema) in one response — the caller asks for exactly the next
// level it needs.
//
//   - selector == "": CATEGORY LIST. Returns just the category groups (title +
//     description + enabled-op count). No ops, no schemas. The cheapest level.
//     (For a flat connector with no named categories there is nothing to group
//     by, so this falls through to the OP LIST of every op instead.)
//   - selector matches a category title: OP LIST. Returns the lightweight op
//     entries (tool_id, name, description, destructive) in that category. Still
//     no input_schema.
//   - selector matches an op key: OP SCHEMA. Returns that single op with its
//     input_schema — the only level that carries a schema.
//
// A selector that matches neither a category nor an op key is an error.
//
// enabled reports whether an op key is currently enabled for this instance;
// offReason, for an op that is not, says why when its config switched it
// off ("" = keep it out of the listing); toolIDFor builds the tool_id for an op key (account suffix handled by the
// caller). Sharing this between the DB-row and session-instance paths keeps
// the two from drifting.
func buildConnectorDetail(mod connector.Module, id, label, operatorNote, selector string, toolIDFor func(opKey string) string, enabled func(opKey string) bool, offReason func(opKey string) string) (connectorDetail, error) {
	detail := connectorDetail{ID: id, Connector: label, Description: mod.Meta.Description, OperatorNote: strings.TrimSpace(operatorNote)}
	selector = strings.TrimSpace(selector)

	// OP SCHEMA: selector names an enabled op key → return just that op + schema.
	if selector != "" {
		for _, op := range mod.AllOps() {
			if op.Key != selector {
				continue
			}
			if !enabled(op.Key) {
				if reason := offReason(op.Key); reason != "" {
					// Keep the id and schema: an op that is off only by
					// config can still be asked for (an access request,
					// possibly with a config override), and that needs the
					// exact params.
					t := unavailableTool(mod, op, reason)
					schema := ConfigsToJSONSchema(op.Input)
					t.ToolID = toolIDFor(op.Key)
					t.InputSchema = &schema
					t.TS = TSCall(t.ToolID, op.Input)
					detail.Tools = append(detail.Tools, t)
					return detail, nil
				}
				return connectorDetail{}, fmt.Errorf("operation %q is disabled on this connector", selector)
			}
			schema := ConfigsToJSONSchema(op.Input)
			toolID := toolIDFor(op.Key)
			detail.Tools = append(detail.Tools, toolDetail{
				ToolID:      toolID,
				Name:        op.Name,
				Description: opDescription(op),
				Destructive: op.Destructive,
				Category:    mod.CategoryOf(op.Key),
				InputSchema: &schema,
				TS:          TSCall(toolID, op.Input),
			})
			return detail, nil
		}
	}

	// OP LIST: selector names a category → list its enabled ops, no schema.
	if selector != "" {
		for i := range mod.Operations {
			if !strings.EqualFold(mod.Operations[i].Title, selector) {
				continue
			}
			cat := mod.Operations[i]
			for _, op := range cat.Ops {
				if !enabled(op.Key) {
					if reason := offReason(op.Key); reason != "" {
						detail.Tools = append(detail.Tools, unavailableTool(mod, op, reason))
					}
					continue
				}
				detail.Tools = append(detail.Tools, toolDetail{
					ToolID:      toolIDFor(op.Key),
					Name:        op.Name,
					Description: opDescription(op),
					Destructive: op.Destructive,
					Category:    cat.Title,
				})
			}
			if len(detail.Tools) == 0 {
				return connectorDetail{}, fmt.Errorf("category %q has no enabled operations", cat.Title)
			}
			return detail, nil
		}
		// Matched neither an op key nor a category.
		return connectorDetail{}, fmt.Errorf("unknown category or operation %q — call wick_get with no selector to list categories, then with a category to list its operations", selector)
	}

	// CATEGORY LIST (selector == ""). Flat connectors (no named categories)
	// have nothing to group by, and a small one is cheaper listed whole in
	// one call than drilled into, so both list every enabled op.
	if !hasNamedCategories(mod) || enabledCount(mod, enabled) <= FlatOpThreshold {
		for _, op := range mod.AllOps() {
			if !enabled(op.Key) {
				if reason := offReason(op.Key); reason != "" {
					detail.Tools = append(detail.Tools, unavailableTool(mod, op, reason))
				}
				continue
			}
			detail.Tools = append(detail.Tools, toolDetail{
				ToolID:      toolIDFor(op.Key),
				Name:        op.Name,
				Description: opDescription(op),
				Destructive: op.Destructive,
				Category:    mod.CategoryOf(op.Key),
			})
		}
		return detail, nil
	}
	for _, cat := range mod.Operations {
		count, off := 0, 0
		for _, op := range cat.Ops {
			switch {
			case enabled(op.Key):
				count++
			case offReason(op.Key) != "":
				off++
			}
		}
		if count > 0 || off > 0 {
			detail.Categories = append(detail.Categories, categoryDetail{
				Category:         cat.Title,
				Description:      cat.Description,
				TotalTools:       count,
				UnavailableTools: off,
				Summary:          capabilitySummary(cat, enabled),
			})
		}
	}
	return detail, nil
}

// unavailableTool lists an op its config switched off: name and reason,
// no tool_id or schema, so it reads as "exists, not callable here".
func unavailableTool(mod connector.Module, op connector.Operation, reason string) toolDetail {
	return toolDetail{
		Name:        op.Name,
		Description: op.Description,
		Destructive: op.Destructive,
		Category:    mod.CategoryOf(op.Key),
		Unavailable: reason,
	}
}

// firstNonEmpty returns the first arg value (by key, in order) that is a
// non-empty trimmed string, or "".
func firstNonEmpty(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k].(string); ok {
			if t := strings.TrimSpace(v); t != "" {
				return t
			}
		}
	}
	return ""
}

// hasNamedCategories reports whether the module groups its ops under at
// least one non-empty category title. False for the flat Cat("", "", …)
// case, where there is nothing to drill into — wick_get lists every op
// directly at the top level.
func hasNamedCategories(mod connector.Module) bool {
	for _, cat := range mod.Operations {
		if strings.TrimSpace(cat.Title) != "" {
			return true
		}
	}
	return false
}

// opDescription appends the destructive warning suffix used across wick_get.
func opDescription(op connector.Operation) string {
	if op.Destructive {
		return op.Description + " ⚠ DESTRUCTIVE: Always confirm with the user before executing this operation."
	}
	return op.Description
}

// maxBatchCalls caps how many calls one wick_execute batch may carry. The
// LLM may submit up to this many; the server runs them a few at a time
// (batchConcurrency) so a big batch can't exhaust memory or sockets.
const maxBatchCalls = 100

// batchConcurrency is how many calls run at once, fixed server-side. It is
// deliberately NOT exposed to the caller — bounding it here protects the
// process regardless of how large a batch the LLM submits.
const batchConcurrency = 5

// defaultBatchTimeout / maxBatchTimeout bound a per-call deadline. The caller
// may set timeout_ms; absent → default, above max → clamped.
const (
	defaultBatchTimeout = 3 * time.Minute
	maxBatchTimeout     = 5 * time.Minute
)

// batchCall is one entry in a wick_execute batch request.
type batchCall struct {
	ToolID    string         `json:"tool_id"`
	Params    map[string]any `json:"params"`
	SessionID string         `json:"session_id"`
	// idx is the call's position, so per-call side results (auto-track
	// notes) land on the right entry.
	idx int
}

// batchResult is one entry in the per-call result array. Result and Error
// are mutually exclusive; TimedOut marks a call aborted by its deadline.
type batchResult struct {
	Index      int             `json:"index"`
	ToolID     string          `json:"tool_id"`
	OK         bool            `json:"ok"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	TimedOut   bool            `json:"timed_out,omitempty"`
	DurationMS int64           `json:"duration_ms"`
	// ResultOmitted is set when Result was dropped so the whole batch fits
	// in one message; OK still says how the call itself went.
	ResultOmitted string `json:"result_omitted,omitempty"`
	// Tracked is the auto-track note when the op started a job wick now
	// follows by itself (see autoTrack).
	Tracked string `json:"tracked,omitempty"`
}

func WickExecute(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, args map[string]any, user *entity.User, tagIDs []string) {
	// Batch mode: "calls" present and non-empty.
	if rawCalls, ok := args["calls"].([]any); ok && len(rawCalls) > 0 {
		wickExecuteBatch(w, r, req, rsp, svc, layout, args, rawCalls, user, tagIDs)
		return
	}

	// Single-call mode (unchanged behaviour).
	toolID, _ := args["tool_id"].(string)
	toolID = strings.TrimSpace(toolID)
	if toolID == "" {
		rsp.ToolError(w, req.ID, "tool_id is required", toolID)
		return
	}
	rawParams, _ := args["params"].(map[string]any)
	resJSON, note, execErr := executeTracked(r.Context(), r, svc, layout, toolID, rawParams, CallSession(r, args), user, tagIDs)
	if execErr != nil {
		rsp.ToolError(w, req.ID, execErr.Error(), toolID)
		return
	}
	if note != "" {
		resJSON += "\n\n[wick] " + note
	}
	writeExecuteResult(w, req.ID, rsp, resJSON, toolID)
}

// executeTracked runs one agent call and, when the op starts a job that
// carries a Track spec, has wick follow it (checklist item + one message
// when it ends). The no_track param opts a single call out. The note is ""
// for an untracked op.
func executeTracked(ctx context.Context, r *http.Request, svc *connectors.Service, layout agentconfig.Layout, toolID string, rawParams map[string]any, sessionID string, user *entity.User, tagIDs []string) (string, string, error) {
	params, skip := popNoTrack(rawParams)
	res, err := executeOneCtx(ctx, r, svc, layout, toolID, params, sessionID, user, tagIDs)
	if err != nil || skip {
		return res, "", err
	}
	sid := ResolveCallSession(SessionOf(r), sessionID)
	if !SessionTrusted(ctx, sid) {
		sid = ""
	}
	// Detached from the request: the call already succeeded, and a client
	// that hangs up now must not leave the job half-followed.
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	return res, autoTrack(tctx, svc, layout, toolID, params, res, sid, user), nil
}

// writeExecuteResult sends a wick_execute result, or a tool error when it
// is over MaxToolResultBytes: an oversized message would close the
// client's connection rather than arrive.
func writeExecuteResult(w http.ResponseWriter, id json.RawMessage, rsp Responder, text, toolID string) {
	if msg := OversizedResult(text); msg != "" {
		rsp.ToolError(w, id, msg, toolID)
		return
	}
	rsp.WriteResult(w, id, ToolCallResult{
		Content: ExecuteContent(text),
		IsError: false,
	})
}

// callSessionID reads the optional top-level session_id used by single-call
// mode for session-workspace (sw_) connectors. executeOne re-applies the
// header on top of it, so this stays argument-only.
func callSessionID(args map[string]any) string {
	s, _ := args["session_id"].(string)
	return strings.TrimSpace(s)
}

// executeOne runs a single tool_id+params against the connector service and
// returns the response JSON, applying the same access checks as the legacy
// single-call path. ctx flows from the caller so batch can impose a per-call
// deadline. On failure the returned error message already includes the
// connector's response body when present.
// ResolveCallSession picks the session a connector call belongs to.
//
// The session resolved from the CALL ITSELF wins over any session_id the
// model supplied; the argument is only a fallback for transports that
// carry no session (stdio, a PAT script).
//
// The precedence is an authorization decision, not a convenience. The
// runtime sets the header and the model cannot forge it, while a
// session_id argument is whatever the model typed. Ops that key off the
// session act INSIDE it — sub-agent delegation attaches to that
// session's tree, inherits its identity for tag purposes, and resolves
// roles in its project scope — so trusting the argument would let a
// caller name someone else's conversation and operate in it.
// SessionHeader is the WIRE format for the session a call belongs to.
// Handlers read SessionOf(r) instead — the header is one of its two
// inputs, and the weaker one (see session_context.go).
const SessionHeader = "X-Wick-Session-Id"

// ResolveSessionPreferArg is the other precedence, for tools that MANAGE a
// session rather than act inside one — reading its context, retitling it,
// compacting it. There an explicit session_id is a deliberate target (an
// admin acting on another conversation, already gated by canManageSession),
// so the argument wins and the call's own session only fills the gap.
//
// Keep connector execution on ResolveCallSession: a connector op resolves
// session-scoped credentials and delegation trees, so a model naming the
// wrong session there is a misroute, not a choice.
func ResolveSessionPreferArg(header, argSessionID string) string {
	if a := strings.TrimSpace(argSessionID); a != "" {
		return a
	}
	return strings.TrimSpace(header)
}

// CallSession is ResolveCallSession applied to a live request: the
// session the call itself carries wins, the model's session_id fills the
// gap. Use it everywhere a call needs to know which session it is running
// in — every provider now resolves one (the credential names it), so a
// handler that still reads args["session_id"] alone is silently
// provider-specific.
func CallSession(r *http.Request, args map[string]any) string {
	arg, _ := args["session_id"].(string)
	if r == nil {
		return strings.TrimSpace(arg)
	}
	return ResolveCallSession(SessionOf(r), arg)
}

func ResolveCallSession(header, argSessionID string) string {
	if h := strings.TrimSpace(header); h != "" {
		return h
	}
	return strings.TrimSpace(argSessionID)
}

func executeOne(r *http.Request, svc *connectors.Service, layout agentconfig.Layout, toolID string, rawParams map[string]any, sessionID string, user *entity.User, tagIDs []string) (string, error) {
	return executeOneCtx(r.Context(), r, svc, layout, toolID, rawParams, sessionID, user, tagIDs)
}

func executeOneCtx(ctx context.Context, r *http.Request, svc *connectors.Service, layout agentconfig.Layout, toolID string, rawParams map[string]any, sessionID string, user *entity.User, tagIDs []string) (string, error) {
	return executeOneFrom(ctx, r, svc, layout, toolID, rawParams, sessionID, user, tagIDs, entity.ConnectorRunSourceMCP)
}

// executeOneFrom is executeOneCtx with the run's source named (wick_run_code
// records its calls as code_mode).
func executeOneFrom(ctx context.Context, r *http.Request, svc *connectors.Service, layout agentconfig.Layout, toolID string, rawParams map[string]any, sessionID string, user *entity.User, tagIDs []string, source entity.ConnectorRunSource) (string, error) {
	connectorID, opKey, accountID, err := ParseToolIDFull(toolID)
	if err != nil {
		return "", err
	}
	// Resolve the session FIRST: the instance lookup below is scoped by it,
	// so doing this afterwards left the lookup reading the raw argument.
	// Single calls happened to work (the streaming transport resolves before
	// it gets here) while a BATCH entry without session_id failed with
	// "session_id is required to use the session connector" — the one shape
	// where the caller has no way to know it was supposed to pass one.
	sessionID = ResolveCallSession(SessionOf(r), sessionID)
	// Session-workspace instance: run against the ephemeral instance's own
	// config (no DB row, no tag visibility — the session itself is the
	// authorization scope).
	sessionTarget, isSession, err := SessionInstanceForCaller(ctx, layout, sessionID, connectorID)
	if err != nil {
		return "", err
	}
	// A session the caller may not use is not stamped on the run: it would
	// pick that session owner's connected account and file the run under
	// somebody else's conversation.
	if !SessionTrusted(ctx, sessionID) {
		sessionID = ""
	}
	if !isSession {
		allowed, verr := svc.IsVisibleTo(ctx, connectorID, callerIDFromCtx(ctx), tagIDs, user.IsAdmin())
		if verr != nil || !allowed {
			return "", errors.New(svc.AccessDeniedMessage(ctx, "tool_id", connectorID, callerIDFromCtx(ctx), tagIDs, user.IsAdmin()))
		}
	}
	override, rawParams, err := connectors.OverrideFromParams(rawParams)
	if err != nil {
		return "", err
	}
	input := StringifyArgs(rawParams)
	res, execErr := svc.Execute(ctx, connectors.ExecuteParams{
		ConnectorID:     connectorID,
		OperationKey:    opKey,
		Input:           input,
		RawInput:        rawParams,
		ConfigOverride:  override,
		Source:          source,
		UserID:          user.ID,
		IsAdmin:         user.IsAdmin(),
		TagIDs:          tagIDs,
		IPAddress:       ClientIP(r),
		UserAgent:       r.Header.Get("User-Agent"),
		AccountID:       accountID,
		SessionInstance: sessionTarget,
		SessionID:       sessionID,
	})
	if execErr != nil {
		var ierr *connectors.InputError
		if errors.As(execErr, &ierr) {
			return "", errors.New(inputErrorBody(toolID, ierr))
		}
		body := execErr.Error()
		// Prefer the masked, agent-readable ErrorMessage (e.g. the explicit
		// "cancelled by the user — don't retry" text) over the raw error, and the
		// response body over both when present.
		if res != nil && res.ErrorMessage != "" {
			body = res.ErrorMessage
		}
		if res != nil && res.ResponseJSON != "" {
			body = res.ResponseJSON
		}
		return "", errors.New(body)
	}
	return res.ResponseJSON, nil
}

// ExecuteAs runs one connector op for a caller that has no HTTP request — a
// watch schedule's connector step. It takes the same route as wick_execute:
// session-workspace instance resolution, the instance visibility check for
// the user, then connectors.Service.Execute (per-op gate, agent scope when
// ctx carries one, account ownership, audit). Nothing here widens access:
// the user must be the schedule's real run-as identity, with its own tags.
func ExecuteAs(ctx context.Context, svc *connectors.Service, layout agentconfig.Layout, toolID string, rawParams map[string]any, sessionID string, user *entity.User, tagIDs []string, source entity.ConnectorRunSource) (string, error) {
	if svc == nil || user == nil {
		return "", errors.New("connector execution unavailable: no run-as user")
	}
	connectorID, opKey, accountID, err := ParseToolIDFull(toolID)
	if err != nil {
		return "", err
	}
	// Stamp the principal the way the auth middleware does, so ownership
	// checks that read it from ctx (callerIDFromCtx) see the same user.
	ctx = login.WithUser(ctx, user, tagIDs)
	sessionTarget, isSession, err := SessionInstanceForID(layout, sessionID, connectorID)
	if err != nil {
		return "", err
	}
	if !isSession {
		allowed, verr := svc.IsVisibleTo(ctx, connectorID, user.ID, tagIDs, user.IsAdmin())
		if verr != nil || !allowed {
			return "", errors.New(svc.AccessDeniedMessage(ctx, "tool_id", connectorID, user.ID, tagIDs, user.IsAdmin()))
		}
	}
	override, rawParams, err := connectors.OverrideFromParams(rawParams)
	if err != nil {
		return "", err
	}
	res, execErr := svc.Execute(ctx, connectors.ExecuteParams{
		ConnectorID:     connectorID,
		OperationKey:    opKey,
		Input:           StringifyArgs(rawParams),
		RawInput:        rawParams,
		ConfigOverride:  override,
		Source:          source,
		UserID:          user.ID,
		IsAdmin:         user.IsAdmin(),
		TagIDs:          tagIDs,
		AccountID:       accountID,
		SessionInstance: sessionTarget,
		SessionID:       sessionID,
	})
	if execErr != nil {
		body := execErr.Error()
		if res != nil && res.ErrorMessage != "" {
			body = res.ErrorMessage
		}
		if res != nil && res.ResponseJSON != "" {
			body = res.ResponseJSON
		}
		return "", errors.New(body)
	}
	return res.ResponseJSON, nil
}

// wickExecuteBatch runs many calls in parallel, each with its own optional
// deadline, and returns a per-call result array. A failed or timed-out call
// never stops the others — the response is always partial-tolerant.
func wickExecuteBatch(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, args map[string]any, rawCalls []any, user *entity.User, tagIDs []string) {
	if len(rawCalls) > maxBatchCalls {
		rsp.ToolError(w, req.ID, fmt.Sprintf("batch too large: %d calls (max %d)", len(rawCalls), maxBatchCalls), "")
		return
	}
	calls := make([]batchCall, 0, len(rawCalls))
	for i, rc := range rawCalls {
		m, ok := rc.(map[string]any)
		if !ok {
			rsp.ToolError(w, req.ID, fmt.Sprintf("calls[%d] is not an object", i), "")
			return
		}
		tid, _ := m["tool_id"].(string)
		tid = strings.TrimSpace(tid)
		if tid == "" {
			rsp.ToolError(w, req.ID, fmt.Sprintf("calls[%d].tool_id is required", i), "")
			return
		}
		params, _ := m["params"].(map[string]any)
		sid, _ := m["session_id"].(string)
		calls = append(calls, batchCall{ToolID: tid, Params: params, SessionID: strings.TrimSpace(sid), idx: i})
	}

	// Per-call timeout: caller's value, defaulted and clamped server-side.
	perCallTimeout := defaultBatchTimeout
	if ms := intArg(args, "timeout_ms"); ms > 0 {
		perCallTimeout = time.Duration(ms) * time.Millisecond
		if perCallTimeout > maxBatchTimeout {
			perCallTimeout = maxBatchTimeout
		}
	}

	notes := make([]string, len(calls))
	results := runBatch(r.Context(), calls, perCallTimeout,
		func(ctx context.Context, c batchCall) (string, error) {
			res, note, err := executeTracked(ctx, r, svc, layout, c.ToolID, c.Params, c.SessionID, user, tagIDs)
			notes[c.idx] = note
			return res, err
		})
	for i := range results {
		if i < len(notes) {
			results[i].Tracked = notes[i]
		}
	}

	var okCount, errCount, timeoutCount int
	for _, br := range results {
		switch {
		case br.TimedOut:
			timeoutCount++
			errCount++
		case br.OK:
			okCount++
		default:
			errCount++
		}
	}
	fitBatchResults(results, MaxToolResultBytes)
	payload := map[string]any{
		"results":         results,
		"ok_count":        okCount,
		"error_count":     errCount,
		"timed_out_count": timeoutCount,
	}
	out, err := json.Marshal(payload)
	if err != nil {
		rsp.ToolError(w, req.ID, "failed to encode batch result: "+err.Error(), "")
		return
	}
	// The batch as a whole is NOT an error — partial failures are reported
	// inside the array. Only a malformed request is isError (handled above)
	// and a batch whose combined result is too big to send.
	writeExecuteResult(w, req.ID, rsp, string(out), "")
}

// fitBatchResults drops results, largest first, until the batch fits in
// budget bytes. Each entry keeps ok, error and tool_id, so the caller still
// sees which calls ran (a write that succeeded is not retried by mistake).
func fitBatchResults(results []batchResult, budget int) {
	total := 0
	for _, br := range results {
		total += escapedLen(string(br.Result)) + len(br.Error) + 160
	}
	for total > budget {
		big := -1
		for i, br := range results {
			if len(br.Result) > 0 && (big < 0 || len(br.Result) > len(results[big].Result)) {
				big = i
			}
		}
		if big < 0 {
			return
		}
		total -= escapedLen(string(results[big].Result))
		results[big].Result = nil
		results[big].ResultOmitted = "result left out: the whole batch was too large to send in one message. The call itself ran (see ok); run it alone, or ask for less, to see its result"
	}
}

// runBatch executes calls with a fixed server-side concurrency
// (batchConcurrency) and returns a per-call result slice in input order. Each
// call gets its own per-call deadline (when timeout > 0) and runs through
// exec, which is injected so the orchestration can be tested without a live
// connector service. A failed/timed-out/panicking call never stops the
// others — its outcome is recorded and the batch always completes.
func runBatch(parent context.Context, calls []batchCall, timeout time.Duration, exec func(context.Context, batchCall) (string, error)) []batchResult {
	results := make([]batchResult, len(calls))
	sem := make(chan struct{}, batchConcurrency)
	var wg sync.WaitGroup
	for i := range calls {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, c batchCall) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if rec := recover(); rec != nil {
					results[idx] = batchResult{Index: idx, ToolID: c.ToolID, OK: false, Error: fmt.Sprintf("panic: %v", rec)}
				}
			}()

			callCtx := parent
			var cancel context.CancelFunc
			if timeout > 0 {
				callCtx, cancel = context.WithTimeout(callCtx, timeout)
				defer cancel()
			}
			start := time.Now()
			resJSON, execErr := exec(callCtx, c)
			br := batchResult{Index: idx, ToolID: c.ToolID, DurationMS: time.Since(start).Milliseconds()}
			if execErr != nil {
				br.OK = false
				br.Error = execErr.Error()
				// Distinguish a deadline abort from a normal failure so the
				// caller can retry timed-out calls without re-running ones
				// that failed for a real reason.
				if callCtx.Err() == context.DeadlineExceeded {
					br.TimedOut = true
				}
			} else if msg := OversizedResult(resJSON); msg != "" {
				// The call ran to the end; only its result cannot be sent.
				// Keeping it out of the array keeps the other calls' results.
				br.OK = false
				br.Error = "the call finished but " + msg
			} else {
				br.OK = true
				br.Result = json.RawMessage(resJSON)
				// A call that COMPLETED is not the same as an operation that SUCCEEDED.
				//
				// br.OK used to mean only "the call did not error", so an operation refused by
				// its own connector — a git push blocked by policy — came back as
				// {ok: true, result: {ok: false, …}}. The reader's eye lands on the outer
				// flag and on ok_count, both of which said the batch was clean while the
				// refusal sat nested one level down. Propagating a self-reported failure
				// costs nothing (the detail is still in Result) and makes the summary honest.
				if reason := selfReportedFailure(resJSON); reason != "" {
					br.OK = false
					br.Error = reason
				}
			}
			results[idx] = br
		}(i, calls[i])
	}
	wg.Wait()
	return results
}

// selfReportedFailure returns a short reason when a connector's own response says the
// operation failed, or "" when it did not or cannot be read.
//
// Deliberately narrow. It looks only at a top-level "ok": false — the envelope
// convention connectors already follow — and never infers failure from anything else.
// A response with no "ok" field is not a failure, and neither is a nested one: guessing
// would turn an ordinary payload that happens to contain a false somewhere into a
// reported error, which is worse than the under-reporting it replaces.
//
// The reason is assembled from the fields most likely to explain it, so a caller
// scanning the summary learns WHY without opening the result. A refusal by policy is
// the case that motivated this, and its reason lives under "policy".
func selfReportedFailure(resJSON string) string {
	var env struct {
		OK     *bool `json:"ok"`
		Policy struct {
			Verdict string `json:"verdict"`
			Reason  string `json:"reason"`
		} `json:"policy"`
		Error  string `json:"error"`
		Stderr string `json:"stderr"`
	}
	if err := json.Unmarshal([]byte(resJSON), &env); err != nil {
		return "" // not an object, or not JSON: nothing to conclude
	}
	if env.OK == nil || *env.OK {
		return ""
	}

	switch {
	case env.Policy.Verdict == "deny" && env.Policy.Reason != "":
		return "refused by policy: " + env.Policy.Reason
	case env.Error != "":
		return env.Error
	case strings.TrimSpace(env.Stderr) != "":
		return firstLine(env.Stderr)
	default:
		return "the operation reported ok=false"
	}
}

// firstLine trims a multi-line message down to something that fits in a summary. The
// full text is still in Result.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	const max = 200
	if len(s) > max {
		return s[:max] + "…"
	}
	return s
}

// intArg reads an integer-valued JSON argument (numbers arrive as float64
// over JSON-RPC). Returns 0 when absent or not a number.
func intArg(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

// FormatToolID produces the opaque tool identifier.
func FormatToolID(connectorID, opKey string) string {
	return "conn:" + connectorID + "/" + opKey
}

// FormatToolIDWithAccount produces a tool identifier scoped to a specific
// connected OAuth account. Format: conn:{rowID}/{opKey}@{accountID}
func FormatToolIDWithAccount(connectorID, opKey, accountID string) string {
	return "conn:" + connectorID + "/" + opKey + "@" + accountID
}

// ParseToolID inverts FormatToolID and FormatToolIDWithAccount.
// Returns connectorID, opKey, accountID (empty when no account suffix).
func ParseToolID(id string) (connectorID, opKey string, err error) {
	const prefix = "conn:"
	if !strings.HasPrefix(id, prefix) {
		return "", "", errors.New("tool_id must start with 'conn:'")
	}
	connectorID, rest, ok := strings.Cut(id[len(prefix):], "/")
	if !ok || connectorID == "" || rest == "" {
		return "", "", errors.New("tool_id must be of the form 'conn:{connector_id}/{op_key}'")
	}
	opKey = rest
	return connectorID, opKey, nil
}

// ParseToolIDFull parses tool_id including optional @accountID suffix.
func ParseToolIDFull(id string) (connectorID, opKey, accountID string, err error) {
	connectorID, opKey, err = ParseToolID(id)
	if err != nil {
		return
	}
	// opKey may carry "@{accountID}" suffix.
	if opKey, accountID, _ = strings.Cut(opKey, "@"); opKey == "" {
		err = errors.New("op_key is empty after stripping account suffix")
	}
	return
}

// StringifyArgs flattens JSON params into string map.
func StringifyArgs(args map[string]any) map[string]string {
	out := make(map[string]string, len(args))
	for k, v := range args {
		out[k] = stringifyOne(v)
	}
	return out
}

func stringifyOne(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%g", x)
	default:
		b, _ := json.Marshal(v)
		return string(b)
	}
}

// ClientIP returns the request's resolved client IP.
func ClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first, _, ok := strings.Cut(xff, ","); ok {
			return strings.TrimSpace(first)
		}
		return strings.TrimSpace(xff)
	}
	return r.RemoteAddr
}

// inputErrorBody renders an InputError as the JSON an agent reads: what is
// wrong, the op's full input_schema and a call template, so one retry can
// fix it without a separate wick_get.
func inputErrorBody(toolID string, e *connectors.InputError) string {
	schema := ConfigsToJSONSchema(e.Inputs)
	out := map[string]any{
		"error":        e.Error(),
		"problems":     e.Problems,
		"tool_id":      toolID,
		"input_schema": schema,
		"ts":           TSCall(toolID, e.Inputs),
		"hint":         "Nothing ran. Fix the params against input_schema and call wick_execute again once.",
	}
	if len(e.Unknown) > 0 {
		out["unknown_params"] = e.Unknown
	}
	b, _ := json.Marshal(out)
	return string(b)
}
