package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/agents/askuser"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/session"
	"github.com/yogasw/wick/internal/agents/sessionworkspace"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/entity"
)

const sessionWorkspaceToolName = "wick_session_workspace"

// WickSessionWorkspace handles the wick_session_workspace tool — the
// agent-facing surface for a session's ephemeral connector instances.
//
// A session instance is a throwaway clone of a base connector module
// (e.g. httprest): it has its own id, label, and config, lives in the
// session dir, shows up in wick_list/wick_get/wick_execute only for this
// session, and is purged when the session ends. This lets the agent spin
// up "a connector pointed at staging" or "a second API key" on the fly
// without ever touching the saved connector rows.
//
// The agent NEVER sees config values: it can create blank instances and
// open a fill modal for the user (configure), but the user types the
// values, secrets are master-encrypted server-side, and only the key
// names ever come back. Config always comes from the human.
//
// Actions:
//   - list:      session instances + the base connectors available to add
//   - add:       create an instance from a base connector key, filled from
//     values, or by the user in the fill modal when prompt:true
//   - duplicate: copy an existing session instance (config and all)
//   - configure:  open the fill modal so the user edits an instance's config
//   - set_config: write config values directly (no modal) — for transports
//     with no UI (e.g. Slack) and automations. Secrets should be
//     passed as enc tokens so the plaintext never reaches the agent.
//   - test:       verify setup — base HealthCheck, or run a named operation
//   - remove:     delete a session instance
//
// Instances live only while the session is active: once the session sits idle
// past the grace window they are auto-deleted (config and all) and a tombstone
// is left, surfaced in action=list as `deleted`. There is no manual expiry to
// extend — active work keeps them alive on its own.
func WickSessionWorkspace(
	w http.ResponseWriter,
	r *http.Request,
	req RPCRequest,
	rsp Responder,
	svc *connectors.Service,
	layout agentconfig.Layout,
	asks askuser.Asker,
	askAllowed func(sessionID string) (bool, string),
	args map[string]any,
	user *entity.User,
	tagIDs []string,
) {
	action := strings.TrimSpace(argString(args, "action"))
	// A workspace connector lives INSIDE one session and holds that
	// session's own credentials, so the call's own session wins over any
	// id the model typed — see ResolveCallSession.
	sessionID := ResolveCallSession(SessionOf(r), argString(args, "session_id"))
	if sessionID == "" {
		rsp.ToolError(w, req.ID, "session_id is required (no session on the call)", sessionWorkspaceToolName)
		return
	}
	// The workspace holds that session's own credentials: only a caller
	// who may act in the session (its credential named it, or they own it)
	// may list, configure, test or remove them.
	if !SessionTrusted(r.Context(), sessionID) {
		rsp.ToolError(w, req.ID, "session "+sessionID+" is not yours: the session workspace is only reachable from your own session", sessionWorkspaceToolName)
		return
	}
	// Validate the session id refers to a real session (and reject
	// path-mangling ids — no meta.json → error).
	if _, err := session.Load(layout, sessionID); err != nil {
		rsp.ToolError(w, req.ID, "load session: "+err.Error(), sessionWorkspaceToolName)
		return
	}

	switch action {
	case "list":
		sessionWorkspaceList(w, req, rsp, svc, layout, sessionID, r, tagIDs, user.IsAdmin())
	case "add":
		sessionWorkspaceAdd(w, r, req, rsp, svc, layout, asks, askAllowed, sessionID, args, tagIDs, user.IsAdmin(), user.ID)
	case "duplicate":
		sessionWorkspaceDuplicate(w, req, rsp, svc, layout, sessionID, args)
	case "configure":
		sessionWorkspaceConfigure(w, r, req, rsp, svc, layout, asks, askAllowed, sessionID, args)
	case "set_config":
		sessionWorkspaceSetConfig(w, req, rsp, svc, layout, sessionID, args, user.ID)
	case "test":
		sessionWorkspaceTest(w, r, req, rsp, svc, layout, sessionID, args, user)
	case "set_expiry":
		sessionWorkspaceSetExpiry(w, req, rsp, svc, layout, sessionID, args)
	case "remove":
		sessionWorkspaceRemove(w, req, rsp, layout, sessionID, args)
	default:
		rsp.ToolError(w, req.ID, "action must be one of: list, add, duplicate, configure, set_config, set_expiry, test, remove", sessionWorkspaceToolName)
	}
}

// baseConnector is one connector module the user is allowed to clone into
// a session workspace (see connectors.Service.SessionBases).
type baseConnector struct {
	Key   string `json:"base_key"`
	Label string `json:"label"`
}

// sessionWorkspaceBases returns the base connector keys the caller may
// add as session instances.
func sessionWorkspaceBases(r *http.Request, svc *connectors.Service, tagIDs []string, isAdmin bool) []baseConnector {
	mods := svc.SessionBases(r.Context(), callerIDFromCtx(r.Context()), tagIDs, isAdmin)
	out := make([]baseConnector, 0, len(mods))
	for _, mod := range mods {
		out = append(out, baseConnector{Key: mod.Meta.Key, Label: mod.Meta.Name})
	}
	return out
}

func sessionWorkspaceBaseAllowed(r *http.Request, svc *connectors.Service, tagIDs []string, isAdmin bool, key string) bool {
	for _, b := range sessionWorkspaceBases(r, svc, tagIDs, isAdmin) {
		if b.Key == key {
			return true
		}
	}
	return false
}

// instanceVM is one session instance in the list/add/configure response.
// Config values are NEVER included — only which keys are still missing.
type instanceVM struct {
	ID      string   `json:"id"`
	BaseKey string   `json:"base_key"`
	Label   string   `json:"label"`
	Status  string   `json:"status"` // ready | needs_setup
	Missing []string `json:"missing_keys,omitempty"`
	// Locked lists the config keys only a human may set (session Config
	// tab): set_config / add values refuse them, so the agent knows up
	// front.
	Locked []string `json:"locked_keys,omitempty"`
	// ExpiresAt is the user-set expiry (RFC3339); empty = deleted when the
	// session goes idle.
	ExpiresAt string `json:"expires_at,omitempty"`
	// IdleAfterSec is the custom idle window; 0 = the default one.
	IdleAfterSec int `json:"idle_after_sec,omitempty"`
}

func sessionWorkspaceVM(svc *connectors.Service, in sessionworkspace.Instance) instanceVM {
	vm := instanceVM{ID: in.ID, BaseKey: in.BaseKey, Label: in.Label, Status: "needs_setup", ExpiresAt: in.ExpiresAt, IdleAfterSec: in.IdleAfterSec}
	mod, ok := svc.Module(in.BaseKey)
	if !ok {
		return vm
	}
	// A required field is "missing" only when the instance config is empty
	// AND the base spec ships no default — same rule as sessionConfigStatus,
	// so a defaulted required field never blocks a fresh instance.
	for _, sp := range mod.Configs {
		if sp.SessionLocked && !sp.Hidden {
			vm.Locked = append(vm.Locked, sp.Key)
		}
		if sp.Hidden || !sp.Required {
			continue
		}
		if strings.TrimSpace(in.Config[sp.Key]) == "" && strings.TrimSpace(sp.Value) == "" {
			vm.Missing = append(vm.Missing, sp.Key)
		}
	}
	if len(vm.Missing) == 0 {
		vm.Status = "ready"
	}
	return vm
}

func sessionWorkspaceList(w http.ResponseWriter, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, sessionID string, r *http.Request, tagIDs []string, isAdmin bool) {
	instances, err := sessionworkspace.List(layout, sessionID)
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	vms := make([]instanceVM, 0, len(instances))
	for _, in := range instances {
		vms = append(vms, sessionWorkspaceVM(svc, in))
	}
	out := map[string]any{
		"session_id":      sessionID,
		"instances":       vms,
		"available_bases": sessionWorkspaceBases(r, svc, tagIDs, isAdmin),
	}
	// Surface tombstones so the agent knows a connector it set up earlier was
	// auto-deleted (session went idle) and must be re-created — its config,
	// secrets and all, is gone.
	if tombs, _ := sessionworkspace.Tombstones(layout, sessionID); len(tombs) > 0 {
		out["deleted"] = tombs
	}
	writeWorkspaceResult(w, req, rsp, out)
}

func sessionWorkspaceAdd(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, asks askuser.Asker, askAllowed func(string) (bool, string), sessionID string, args map[string]any, tagIDs []string, isAdmin bool, userID string) {
	baseKey := strings.TrimSpace(argString(args, "base_key"))
	if baseKey == "" {
		rsp.ToolError(w, req.ID, "base_key is required (call action=list to see available_bases)", sessionWorkspaceToolName)
		return
	}
	if !sessionWorkspaceBaseAllowed(r, svc, tagIDs, isAdmin, baseKey) {
		rsp.ToolError(w, req.ID, fmt.Sprintf("connector %q is not available for session instances — enable session config on its custom connector definition, or on a saved instance you can see", baseKey), sessionWorkspaceToolName)
		return
	}
	mod, _ := svc.Module(baseKey)
	specByKey := make(map[string]entity.Config, len(mod.Configs))
	for _, sp := range mod.Configs {
		specByKey[sp.Key] = sp
	}
	var vals map[string]string
	if raw, ok := args["values"].(map[string]any); ok && len(raw) > 0 {
		vals = StringifyArgs(raw)
		for k := range vals {
			if msg := sessionConfigKeyError(specByKey, k); msg != "" {
				rsp.ToolError(w, req.ID, msg, sessionWorkspaceToolName)
				return
			}
		}
	}
	label := strings.TrimSpace(argString(args, "label"))
	if label == "" {
		label = mod.Meta.Name + " (session)"
	}
	expiresAt, idleAfter, err := sessionworkspace.ParseLifetime(time.Now(), argString(args, "expires_in"), argString(args, "idle_after"))
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	inst, err := sessionworkspace.Add(layout, sessionID, sessionworkspace.Instance{
		BaseKey:      baseKey,
		Label:        label,
		CreatedBy:    "ai",
		ExpiresAt:    expiresAt,
		IdleAfterSec: int(idleAfter / time.Second),
	})
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}

	applied := []string{}
	// Values the agent already holds are written straight away: a modal
	// asking the user for config the agent is about to overwrite is only
	// a form to click through.
	if len(vals) > 0 {
		keys, err := storeSessionConfigAs(svc, layout, sessionID, inst.ID, specByKey, vals, userID)
		if err != nil {
			rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
			return
		}
		applied = keys
	}
	// The fill modal opens only when asked for (prompt:true). It blocks
	// this call until the user answers, so popping it by default stalled
	// every add that was followed by set_config, and put a form in front
	// of whoever opened the session meanwhile.
	prompt, _ := args["prompt"].(bool)
	if prompt && len(applied) == 0 {
		if handled, err := slackConfigCard(r, sessionID, inst, args); handled {
			if err != nil {
				rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
				return
			}
			writeWorkspaceResult(w, req, rsp, map[string]any{
				"session_id": sessionID,
				"instance":   sessionWorkspaceVM(svc, inst),
				"status":     "card_posted",
				"note":       "Session instance created and a Fill in card is in the chat thread. Say in one line that it waits for the values and END YOUR TURN: you are woken when someone fills it.",
			})
			return
		}
	}
	if prompt && len(applied) == 0 && asks != nil {
		if ok, _ := askAllowedOK(askAllowed, sessionID); ok {
			applied, _ = openConfigModal(r, svc, layout, asks, sessionID, inst, args)
		}
	}
	reloaded, _, _ := sessionworkspace.Get(layout, sessionID, inst.ID)
	writeWorkspaceResult(w, req, rsp, map[string]any{
		"session_id": sessionID,
		"instance":   sessionWorkspaceVM(svc, reloaded),
		"applied":    applied,
		"note":       "Session instance created. It now appears in wick_list (pass this session_id). If config is still missing, write it with action=set_config when you hold the values, or call action=configure to let the user fill it in a modal.",
	})
}

func sessionWorkspaceDuplicate(w http.ResponseWriter, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, sessionID string, args map[string]any) {
	src := strings.TrimSpace(argString(args, "connector_id"))
	if src == "" {
		rsp.ToolError(w, req.ID, "connector_id is required (the session instance to duplicate)", sessionWorkspaceToolName)
		return
	}
	orig, ok, err := sessionworkspace.Get(layout, sessionID, src)
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	if !ok {
		rsp.ToolError(w, req.ID, fmt.Sprintf("session instance %q not found", src), sessionWorkspaceToolName)
		return
	}
	label := strings.TrimSpace(argString(args, "label"))
	if label == "" {
		label = orig.Label + " (copy)"
	}
	cfg := make(map[string]string, len(orig.Config))
	for k, v := range orig.Config {
		cfg[k] = v
	}
	inst, err := sessionworkspace.Add(layout, sessionID, sessionworkspace.Instance{
		BaseKey:      orig.BaseKey,
		Label:        label,
		Config:       cfg,
		CreatedBy:    "ai",
		ExpiresAt:    orig.ExpiresAt,
		IdleAfterSec: orig.IdleAfterSec,
	})
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	writeWorkspaceResult(w, req, rsp, map[string]any{
		"session_id": sessionID,
		"instance":   sessionWorkspaceVM(svc, inst),
		"note":       "Duplicated. The copy has its own id; edit its config independently via action=configure or the Config tab.",
	})
}

func sessionWorkspaceConfigure(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, asks askuser.Asker, askAllowed func(string) (bool, string), sessionID string, args map[string]any) {
	cid := strings.TrimSpace(argString(args, "connector_id"))
	if cid == "" {
		rsp.ToolError(w, req.ID, "connector_id is required (the session instance to configure)", sessionWorkspaceToolName)
		return
	}
	inst, ok, err := sessionworkspace.Get(layout, sessionID, cid)
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	if !ok {
		rsp.ToolError(w, req.ID, fmt.Sprintf("session instance %q not found", cid), sessionWorkspaceToolName)
		return
	}
	if handled, err := slackConfigCard(r, sessionID, inst, args); handled {
		if err != nil {
			rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
			return
		}
		writeWorkspaceResult(w, req, rsp, map[string]any{
			"session_id": sessionID,
			"instance":   sessionWorkspaceVM(svc, inst),
			"status":     "card_posted",
			"note":       "A Fill in card is in the chat thread. Say in one line that it is waiting for the values and END YOUR TURN: you are woken when someone fills it.",
		})
		return
	}
	if asks == nil {
		rsp.ToolError(w, req.ID, "configure needs the agents UI (modal) which is not available on this transport — ask the user to edit it in the session Config tab instead", sessionWorkspaceToolName)
		return
	}
	if ok, reason := askAllowedOK(askAllowed, sessionID); !ok {
		msg := "configure modal blocked by policy"
		if strings.TrimSpace(reason) != "" {
			msg += " (" + reason + ")"
		}
		msg += " — ask the user to edit the instance in the session Config tab instead."
		rsp.ToolError(w, req.ID, msg, sessionWorkspaceToolName)
		return
	}
	applied, err := openConfigModal(r, svc, layout, asks, sessionID, inst, args)
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	reloaded, _, _ := sessionworkspace.Get(layout, sessionID, cid)
	writeWorkspaceResult(w, req, rsp, map[string]any{
		"session_id": sessionID,
		"instance":   sessionWorkspaceVM(svc, reloaded),
		"applied":    applied,
	})
}

// sessionWorkspaceSetConfig writes config values onto a session instance
// without a modal — the path for UI-less transports (Slack) and
// automations. Values arrive in the `values` arg (a map). Secret fields
// SHOULD be passed as enc tokens (wick_cenc_ / wick_enc_) so the plaintext
// never flows through the agent; a plaintext secret is master-encrypted
// server-side as a fallback. Unknown keys are rejected so a typo can't
// silently no-op.
func sessionWorkspaceSetConfig(w http.ResponseWriter, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, sessionID string, args map[string]any, userID string) {
	cid := strings.TrimSpace(argString(args, "connector_id"))
	if cid == "" {
		rsp.ToolError(w, req.ID, "connector_id is required (the session instance to configure)", sessionWorkspaceToolName)
		return
	}
	rawValues, ok := args["values"].(map[string]any)
	if !ok || len(rawValues) == 0 {
		rsp.ToolError(w, req.ID, "values is required — a map of config key to value (pass secrets as wick_cenc_/wick_enc_ tokens)", sessionWorkspaceToolName)
		return
	}
	inst, ok, err := sessionworkspace.Get(layout, sessionID, cid)
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	if !ok {
		rsp.ToolError(w, req.ID, fmt.Sprintf("session instance %q not found", cid), sessionWorkspaceToolName)
		return
	}
	mod, ok := svc.Module(inst.BaseKey)
	if !ok {
		rsp.ToolError(w, req.ID, fmt.Sprintf("base module %q not registered", inst.BaseKey), sessionWorkspaceToolName)
		return
	}
	specByKey := make(map[string]entity.Config, len(mod.Configs))
	for _, sp := range mod.Configs {
		specByKey[sp.Key] = sp
	}
	// Reject unknown keys up front — a typo shouldn't silently no-op.
	values := StringifyArgs(rawValues)
	for k := range values {
		if msg := sessionConfigKeyError(specByKey, k); msg != "" {
			rsp.ToolError(w, req.ID, msg, sessionWorkspaceToolName)
			return
		}
	}

	applied, err := storeSessionConfigAs(svc, layout, sessionID, inst.ID, specByKey, values, userID)
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	reloaded, _, _ := sessionworkspace.Get(layout, sessionID, cid)
	writeWorkspaceResult(w, req, rsp, map[string]any{
		"session_id": sessionID,
		"instance":   sessionWorkspaceVM(svc, reloaded),
		"applied":    applied,
		"note":       "Config written. Run action=test to confirm setup before relying on it.",
	})
}

func sessionWorkspaceTest(w http.ResponseWriter, r *http.Request, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, sessionID string, args map[string]any, user *entity.User) {
	cid := strings.TrimSpace(argString(args, "connector_id"))
	if cid == "" {
		rsp.ToolError(w, req.ID, "connector_id is required (the session instance to test)", sessionWorkspaceToolName)
		return
	}
	inst, ok, err := sessionworkspace.Get(layout, sessionID, cid)
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	if !ok {
		rsp.ToolError(w, req.ID, fmt.Sprintf("session instance %q not found", cid), sessionWorkspaceToolName)
		return
	}

	// Explicit op test: run a real operation as the probe.
	if opKey := strings.TrimSpace(argString(args, "operation")); opKey != "" {
		rawParams, _ := args["params"].(map[string]any)
		res, execErr := svc.Execute(r.Context(), connectors.ExecuteParams{
			ConnectorID:  inst.ID,
			OperationKey: opKey,
			Input:        StringifyArgs(rawParams),
			Source:       entity.ConnectorRunSourceTest,
			UserID:       user.ID,
			IsAdmin:      user.IsAdmin(),
			IPAddress:    ClientIP(r),
			UserAgent:    r.Header.Get("User-Agent"),
			SessionInstance: &connectors.SessionInstanceTarget{
				BaseKey:   inst.BaseKey,
				Label:     inst.Label,
				Config:    inst.Config,
				LockSeals: inst.LockSeals,
			},
		})
		out := map[string]any{"session_id": sessionID, "connector_id": cid, "operation": opKey}
		if execErr != nil {
			out["ok"] = false
			out["error"] = maskedExecError(res, execErr)
		} else {
			out["ok"] = true
			out["response"] = json.RawMessage(res.ResponseJSON)
		}
		writeWorkspaceResult(w, req, rsp, out)
		return
	}

	// Default: base module HealthCheck.
	report, err := svc.HealthCheckSessionInstance(r.Context(), inst.BaseKey, inst.ID, inst.Config, inst.LockSeals, user.ID)
	if err != nil {
		if err == connectors.ErrNoHealthCheck {
			writeWorkspaceResult(w, req, rsp, map[string]any{
				"session_id":   sessionID,
				"connector_id": cid,
				"ok":           false,
				"note":         "This connector has no health check. Pass an operation (+ params) to run a real call as the test instead.",
			})
			return
		}
		writeWorkspaceResult(w, req, rsp, map[string]any{
			"session_id": sessionID, "connector_id": cid, "ok": false, "error": err.Error(),
		})
		return
	}
	allOK := true
	for _, h := range report {
		if !h.OK {
			allOK = false
			break
		}
	}
	writeWorkspaceResult(w, req, rsp, map[string]any{
		"session_id": sessionID, "connector_id": cid, "ok": allOK, "report": report,
	})
}

func sessionWorkspaceSetExpiry(w http.ResponseWriter, req RPCRequest, rsp Responder, svc *connectors.Service, layout agentconfig.Layout, sessionID string, args map[string]any) {
	cid := strings.TrimSpace(argString(args, "connector_id"))
	if cid == "" {
		rsp.ToolError(w, req.ID, "connector_id is required (the session instance to set the expiry on)", sessionWorkspaceToolName)
		return
	}
	expiresAt, idleAfter, err := sessionworkspace.ParseLifetime(time.Now(), argString(args, "expires_in"), argString(args, "idle_after"))
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	if err := sessionworkspace.SetLifetime(layout, sessionID, cid, expiresAt, idleAfter); err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	inst, _, _ := sessionworkspace.Get(layout, sessionID, cid)
	writeWorkspaceResult(w, req, rsp, map[string]any{
		"session_id": sessionID,
		"instance":   sessionWorkspaceVM(svc, inst),
	})
}

func sessionWorkspaceRemove(w http.ResponseWriter, req RPCRequest, rsp Responder, layout agentconfig.Layout, sessionID string, args map[string]any) {
	cid := strings.TrimSpace(argString(args, "connector_id"))
	if cid == "" {
		rsp.ToolError(w, req.ID, "connector_id is required (the session instance to remove)", sessionWorkspaceToolName)
		return
	}
	removed, err := sessionworkspace.Remove(layout, sessionID, cid)
	if err != nil {
		rsp.ToolError(w, req.ID, err.Error(), sessionWorkspaceToolName)
		return
	}
	writeWorkspaceResult(w, req, rsp, map[string]any{
		"session_id": sessionID, "connector_id": cid, "removed": removed,
	})
}

// openConfigModal builds a fill form from the base module's config schema
// (prefilled with non-secret current values), shows it to the user, then
// master-encrypts any secret the user typed and stores it on the
// instance. Returns the keys actually applied. The agent never sees the
// values — only the key names flow back.
// configFieldsFor is the fill form of a session instance: one field per
// config key the user may edit (keys narrows it, empty = all), plus the
// specs the answers are validated against.
func configFieldsFor(svc *connectors.Service, inst sessionworkspace.Instance, keys []string) ([]askuser.Field, map[string]entity.Config, error) {
	mod, ok := svc.Module(inst.BaseKey)
	if !ok {
		return nil, nil, fmt.Errorf("base module %q not registered", inst.BaseKey)
	}
	wanted := map[string]bool{}
	for _, k := range keys {
		if strings.TrimSpace(k) != "" {
			wanted[strings.TrimSpace(k)] = true
		}
	}

	specByKey := make(map[string]entity.Config, len(mod.Configs))
	fields := make([]askuser.Field, 0, len(mod.Configs))
	for _, sp := range mod.Configs {
		if sp.Hidden || sp.SessionLocked {
			continue
		}
		if len(wanted) > 0 && !wanted[sp.Key] {
			continue
		}
		specByKey[sp.Key] = sp
		f := askuser.Field{
			Key:      sp.Key,
			Label:    sp.Key,
			Help:     sp.Description,
			Required: false, // empty = keep current
		}
		switch {
		case sp.IsSecret:
			f.Type = "secret"
			f.Placeholder = "Leave empty to keep current"
		case sp.Type == "dropdown" && sp.Options != "":
			f.Type = "dropdown"
			for _, o := range strings.Split(sp.Options, "|") {
				f.Options = append(f.Options, askuser.Option{Label: o, Value: o})
			}
			f.Value = workspaceOverrideOr(inst.Config, sp.Key, sp.Value)
		default:
			f.Type = "text"
			f.Value = workspaceOverrideOr(inst.Config, sp.Key, sp.Value)
		}
		fields = append(fields, f)
	}
	if len(fields) == 0 {
		return nil, nil, fmt.Errorf("no config fields to fill for this connector")
	}
	return fields, specByKey, nil
}

// keysArg reads the optional `keys` list of a configure call.
func keysArg(args map[string]any) []string {
	var out []string
	if rawKeys, ok := args["keys"].([]any); ok {
		for _, k := range rawKeys {
			if s, ok := k.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

// SessionConfigForm is configFieldsFor for other surfaces (the Slack fill
// modal): the instance label and its fields.
func SessionConfigForm(svc *connectors.Service, layout agentconfig.Layout, sessionID, instID string, keys []string) (string, []askuser.Field, error) {
	inst, ok, err := sessionworkspace.Get(layout, sessionID, instID)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", nil, fmt.Errorf("session connector %q is gone from the session", instID)
	}
	fields, _, err := configFieldsFor(svc, inst, keys)
	return inst.Label, fields, err
}

// StoreSessionConfigFromUser saves values a person typed into a fill form
// on another surface (Slack). Same validation and encryption as the modal.
func StoreSessionConfigFromUser(svc *connectors.Service, layout agentconfig.Layout, sessionID, instID string, values map[string]string) ([]string, error) {
	inst, ok, err := sessionworkspace.Get(layout, sessionID, instID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("session connector %q is gone from the session", instID)
	}
	_, specByKey, err := configFieldsFor(svc, inst, nil)
	if err != nil {
		return nil, err
	}
	return storeSessionConfig(svc, layout, sessionID, instID, specByKey, values)
}

// SlackConfigCard posts a "Fill in" card in the session's chat thread when
// the session lives in one (wired at boot). handled=false = not a chat
// session, the web modal applies.
var SlackConfigCard func(ctx context.Context, sessionID, instID, label, reason string, keys []string) (handled bool, err error)

func openConfigModal(r *http.Request, svc *connectors.Service, layout agentconfig.Layout, asks askuser.Asker, sessionID string, inst sessionworkspace.Instance, args map[string]any) ([]string, error) {
	fields, specByKey, err := configFieldsFor(svc, inst, keysArg(args))
	if err != nil {
		return nil, err
	}

	question := strings.TrimSpace(argString(args, "reason"))
	if question == "" {
		question = "Configure this session connector"
	}
	question = inst.Label + " — " + question

	done := make(chan struct{})
	if r != nil {
		ctx := r.Context()
		go func() {
			<-ctx.Done()
			close(done)
		}()
	}
	ans, err := asks.Ask(askuser.Question{
		SessionID: sessionID,
		Question:  question,
		Fields:    fields,
		Timeout:   4 * time.Minute,
	}, done)
	if err != nil {
		return nil, err
	}
	if len(ans.Values) == 0 {
		return []string{}, nil
	}
	return storeSessionConfig(svc, layout, sessionID, inst.ID, specByKey, ans.Values)
}

// storeSessionConfig validates the supplied values against the base
// module's config specs and persists them on the session instance,
// returning the keys actually written (sorted). Shared by the modal path
// (openConfigModal) and the modal-less action=set_config path.
//
// Value handling per key:
//   - unknown key (not in the base specs) → skipped.
//   - empty value → skipped ("leave as-is", same rule as the UI Save).
//   - secret field, value already an enc token (wick_cenc_ master OR
//     wick_enc_ per-user) → stored verbatim. This is the automation path:
//     the caller relays an already-encrypted token, so the plaintext never
//     passes through the agent.
//   - secret field, plaintext value → master-encrypted before it touches
//     disk (errors if encryption is disabled on this server).
//   - non-secret field → stored verbatim.
func storeSessionConfig(svc *connectors.Service, layout agentconfig.Layout, sessionID, instID string, specByKey map[string]entity.Config, values map[string]string) ([]string, error) {
	return storeSessionConfigAs(svc, layout, sessionID, instID, specByKey, values, "")
}

// storeSessionConfigAs is storeSessionConfig for a known caller. A
// per-user wick_enc_ token the caller relays is opened with the caller's
// key and stored as a master (wick_cenc_) token instead: the instance is
// shared by the session, and an approved call runs as the approver,
// whose key could never open a token made for someone else.
func storeSessionConfigAs(svc *connectors.Service, layout agentconfig.Layout, sessionID, instID string, specByKey map[string]entity.Config, values map[string]string, userID string) ([]string, error) {
	toStore := make(map[string]string, len(values))
	for k, v := range values {
		sp, ok := specByKey[k]
		if !ok || v == "" || sp.SessionLocked {
			continue
		}
		if strings.ContainsRune(v, 0) {
			return nil, fmt.Errorf("config %q: value must not contain a NUL byte", k)
		}
		if userID != "" && enc.IsToken(v) && !enc.IsMasterToken(v) {
			if e := svc.Enc(); e != nil && !e.Disabled() {
				plain, err := e.DecryptValue(v, userID)
				if err != nil {
					return nil, fmt.Errorf("config %q: this wick_enc_ token does not open with your key (was it made for another user?): %w", k, err)
				}
				if v, err = e.EncryptMaster(plain); err != nil {
					return nil, fmt.Errorf("config %q: encrypt: %w", k, err)
				}
			}
		}
		if sp.IsSecret && !enc.IsMasterToken(v) && !enc.IsToken(v) {
			e := svc.Enc()
			if e == nil || e.Disabled() {
				return nil, fmt.Errorf("config %q is secret but encryption is disabled on this server — cannot store it safely", k)
			}
			tok, err := e.EncryptMaster(v)
			if err != nil {
				return nil, fmt.Errorf("encrypt secret: %w", err)
			}
			v = tok
		}
		toStore[k] = v
	}
	if len(toStore) == 0 {
		return []string{}, nil
	}
	if err := sessionworkspace.SetConfig(layout, sessionID, instID, toStore); err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(toStore))
	for k := range toStore {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// sessionConfigKeyError explains why k may not be written on a session
// instance — an unknown key (a typo shouldn't silently no-op) or one the
// admin locked against session overrides — or returns "" when it may.
func sessionConfigKeyError(specByKey map[string]entity.Config, k string) string {
	sp, known := specByKey[k]
	switch {
	case !known:
		return "unknown config key: " + k
	case sp.SessionLocked:
		return fmt.Sprintf("config key %q is locked for the agent: only a human can change it, in the session Config tab", k)
	}
	return ""
}

func askAllowedOK(askAllowed func(string) (bool, string), sessionID string) (bool, string) {
	if askAllowed == nil {
		return true, ""
	}
	return askAllowed(sessionID)
}

func argString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func workspaceOverrideOr(cfg map[string]string, key, fallback string) string {
	if v, ok := cfg[key]; ok {
		return v
	}
	return fallback
}

func writeWorkspaceResult(w http.ResponseWriter, req RPCRequest, rsp Responder, out map[string]any) {
	b, _ := json.Marshal(out)
	rsp.WriteResult(w, req.ID, ToolCallResult{
		Content: []ToolContent{{Type: "text", Text: string(b)}},
	})
}

// maskedExecError is the error text to show for a failed Execute: the
// masked ErrorMessage when the run produced one, never the raw error, which
// can still carry a value the op asked to mask.
func maskedExecError(res *connectors.ExecuteResult, execErr error) string {
	if res != nil && res.ErrorMessage != "" {
		return res.ErrorMessage
	}
	return execErr.Error()
}

// slackConfigCard hands a fill request to the chat thread when the session
// lives in one.
func slackConfigCard(r *http.Request, sessionID string, inst sessionworkspace.Instance, args map[string]any) (bool, error) {
	if SlackConfigCard == nil {
		return false, nil
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	return SlackConfigCard(ctx, sessionID, inst.ID, inst.Label, strings.TrimSpace(argString(args, "reason")), keysArg(args))
}
