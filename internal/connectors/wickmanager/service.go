package wickmanager

import (
	"context"
	"errors"
	"fmt"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"strings"
	"time"

	"github.com/yogasw/wick/internal/agents/promptguard"
	"github.com/yogasw/wick/internal/configs"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/manager"
	"github.com/yogasw/wick/internal/processctl"
	"github.com/yogasw/wick/internal/userconfig"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/tool"
)

// Deps bundles every wick-internal service the handlers need. Filled
// by app.RegisterWickManagerConnector at boot — handlers capture this
// via closure (Opsi C) so no globals are introduced.
type Deps struct {
	Configs    *configs.Service
	Connectors *connectors.Service
	Jobs       *manager.Service
	Login      *login.Service
	// Tools is the resolved set of tool.Tool entries known to this
	// process, populated alongside the manager.Handler in api/server.go.
	// Used by tool_list to enumerate visible tools.
	Tools []tool.Tool
	// ToolsFn, when set, is read on every tool_* op instead of Tools, so a
	// tool plugin loaded or unloaded while wick runs is seen immediately.
	ToolsFn func() []tool.Tool
	// AppName is the per-binary basename used to resolve userconfig
	// paths (~/.<appName>/config.json). Filled from app.BuildAppName.
	AppName string
	// Prompts is the operator-prompt history and approval service behind
	// the prompt_* ops. Nil (stdio mode) = those ops answer unavailable.
	Prompts *promptguard.Service
	// AgentOf names the Team agent ("@handle") a session belongs to, ""
	// for none. Optional; only labels who proposed a prompt change.
	AgentOf func(sessionID string) string
	// Usage returns the People & usage page behind the usage_* ops. A
	// func because the admin handler is built after this connector is
	// registered; nil, or a nil result, answers unavailable.
	Usage func() UsageSource
	// People returns the Users / Tags / sign-up manage API behind the
	// user_*, tag_* and signup_* ops. A func for the same reason as Usage.
	People func() PeopleSource
	// Marketplace shares the catalog and installer used by Admin → Plugins.
	Marketplace func() MarketplaceSource
	// AlertDoors lists the chat doors (instance keys) a user is linked on,
	// shown by user_alerts_get. Optional.
	AlertDoors func(ctx context.Context, userID string) []string
	// Sessions is the agents layout the session_* ops read conversations
	// from. Zero (stdio mode) = those ops answer unavailable.
	Sessions agentconfig.Layout
	// LiveHandover reuses the admin Software Update snapshot; nil in stdio mode.
	LiveHandover func() map[string]any
	ForceSwap    func(expectedVersion string) (map[string]any, error)
	// DeleteOwnerTag removes the "owner:{connectorID}" tag and its
	// associations when an instance is deleted. A func because the tags
	// service is built after this connector registers; nil skips cleanup.
	DeleteOwnerTag func(ctx context.Context, connectorID string) error
}

type handlers struct {
	deps Deps
}

func newHandlers(deps Deps) *handlers { return &handlers{deps: deps} }

// describeConnector combines the module's built-in description with the
// admin-written per-instance description (entity.Connector.Description). The
// instance text is appended so the agent reads both the generic "what it does"
// and the local "when to use this one / team notes". Empty instance text →
// just the base description.
func describeConnector(base, instance string) string {
	instance = strings.TrimSpace(instance)
	if instance == "" {
		return base
	}
	if strings.TrimSpace(base) == "" {
		return instance
	}
	return base + "\n\n" + instance
}

// ── masking helpers ──────────────────────────────────────────────────

// maskedConfigValue returns the value to surface to the LLM. Secret
// rows hide plaintext behind "***"; pre-encrypted wick_enc_ tokens
// pass through unchanged so the LLM can re-emit them in subsequent
// calls.
func maskedConfigValue(row entity.Config) string {
	if !row.IsSecret {
		return row.Value
	}
	if row.Value == "" {
		return ""
	}
	if strings.HasPrefix(row.Value, "wick_enc_") || strings.HasPrefix(row.Value, "wick_cenc_") {
		return row.Value
	}
	return "***"
}

func configRowOut(row entity.Config) map[string]any {
	return map[string]any{
		"key":            row.Key,
		"type":           row.Type,
		"description":    row.Description,
		"options":        row.Options,
		"is_secret":      row.IsSecret,
		"is_set":         row.Value != "",
		"is_locked":      row.Locked,
		"required":       row.Required,
		"can_regenerate": row.CanRegenerate,
		"value":          maskedConfigValue(row),
	}
}

func configRowsOut(rows []entity.Config) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, configRowOut(r))
	}
	return out
}

// ── app_* ────────────────────────────────────────────────────────────

func (h *handlers) appList(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "app_list", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	return configRowsOut(h.deps.Configs.List()), nil
}

func (h *handlers) appGetConfig(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	args := map[string]string{"key": c.Input("key")}
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "app_get_config", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	row, ok := h.findAppRow(c.Input("key"))
	if !ok {
		err = fmt.Errorf("unknown app config key %q", c.Input("key"))
		return nil, err
	}
	return configRowOut(row), nil
}

func (h *handlers) appSetConfig(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	value := c.Input("value")
	args := map[string]string{"key": key, "value": maskValueForLog(value)}
	user, err := requireAdmin(ctx)
	var before, after map[string]any
	defer func() { logOpDiff(user, "app_set_config", args, before, after, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	row, ok := h.findAppRow(key)
	if !ok {
		err = fmt.Errorf("unknown app config key %q", key)
		return nil, err
	}
	if row.Locked {
		err = errLockedRow
		return nil, err
	}
	if row.Required && strings.TrimSpace(value) == "" && !row.IsSecret {
		err = errRequiredEmpty
		return nil, err
	}
	before = configRowOut(row)
	if err = h.deps.Configs.Set(ctx, key, value); err != nil {
		return nil, err
	}
	if newRow, ok := h.findAppRow(key); ok {
		after = configRowOut(newRow)
	}
	return map[string]any{"ok": true, "key": key, "before": before, "after": after}, nil
}

func (h *handlers) appRegenerateConfig(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	args := map[string]string{"key": key}
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "app_regenerate_config", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	row, ok := h.findAppRow(key)
	if !ok {
		err = fmt.Errorf("unknown app config key %q", key)
		return nil, err
	}
	if !row.CanRegenerate {
		err = errCannotRegenerate
		return nil, err
	}
	if err = h.deps.Configs.Regenerate(ctx, key); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "key": key, "regenerated_at": time.Now().UTC()}, nil
}

func (h *handlers) findAppRow(key string) (entity.Config, bool) {
	for _, r := range h.deps.Configs.List() {
		if r.Key == key {
			return r, true
		}
	}
	return entity.Config{}, false
}

// ── job_* ────────────────────────────────────────────────────────────

func (h *handlers) jobList(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireUser(ctx)
	defer func() { logOp(user, "job_list", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	rows, err := h.deps.Jobs.ListJobs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, j := range rows {
		if !h.canAccessJob(ctx, user, j.Key) {
			continue
		}
		hasCfg := len(h.deps.Configs.ListOwned(j.Key)) > 0
		out = append(out, map[string]any{
			"key":         j.Key,
			"name":        j.Name,
			"description": j.Description,
			"icon":        j.Icon,
			"schedule":    j.Schedule,
			"enabled":     j.Enabled,
			"last_status": string(j.LastStatus),
			"last_run_at": j.LastRunAt,
			"total_runs":  j.TotalRuns,
			"max_runs":    j.MaxRuns,
			"has_config":  hasCfg,
		})
	}
	return out, nil
}

func (h *handlers) jobGet(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	args := map[string]string{"key": key}
	user, err := requireUser(ctx)
	defer func() { logOp(user, "job_get", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if !h.canAccessJob(ctx, user, key) {
		err = errAccessDenied
		return nil, err
	}
	j, gerr := h.deps.Jobs.GetJob(ctx, key)
	if gerr != nil {
		err = gerr
		return nil, err
	}
	cfgs := h.deps.Configs.ListOwned(j.Key)
	return map[string]any{
		"meta": map[string]any{
			"key":         j.Key,
			"name":        j.Name,
			"description": j.Description,
			"icon":        j.Icon,
			"schedule":    j.Schedule,
			"enabled":     j.Enabled,
			"last_status": string(j.LastStatus),
			"last_run_at": j.LastRunAt,
			"total_runs":  j.TotalRuns,
			"max_runs":    j.MaxRuns,
		},
		"configs": configRowsOut(cfgs),
	}, nil
}

func (h *handlers) jobSetConfig(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	configKey := c.Input("config_key")
	value := c.Input("value")
	args := map[string]string{"key": key, "config_key": configKey, "value": maskValueForLog(value)}
	user, err := requireUser(ctx)
	var before, after map[string]any
	defer func() {
		logOpDiff(user, "job_set_config", args, before, after, err, time.Since(start))
	}()
	if err != nil {
		return nil, err
	}
	if !h.canAccessJob(ctx, user, key) {
		err = errAccessDenied
		return nil, err
	}
	row, ok := h.findOwnedRow(key, configKey)
	if !ok {
		err = fmt.Errorf("unknown config %s/%s", key, configKey)
		return nil, err
	}
	if row.Locked {
		err = errLockedRow
		return nil, err
	}
	if row.Required && strings.TrimSpace(value) == "" && !row.IsSecret {
		err = errRequiredEmpty
		return nil, err
	}
	before = configRowOut(row)
	if err = h.deps.Configs.SetOwned(ctx, key, configKey, value); err != nil {
		return nil, err
	}
	if newRow, ok := h.findOwnedRow(key, configKey); ok {
		after = configRowOut(newRow)
	}
	return map[string]any{"ok": true, "key": key, "config_key": configKey, "before": before, "after": after}, nil
}

func (h *handlers) jobSetSchedule(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	schedule := c.Input("schedule")
	enabled := c.InputBool("enabled")
	maxRuns := c.InputInt("max_runs")
	args := map[string]any{"key": key, "schedule": schedule, "enabled": enabled, "max_runs": maxRuns}
	user, err := requireUser(ctx)
	defer func() { logOp(user, "job_set_schedule", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if !h.canAccessJob(ctx, user, key) {
		err = errAccessDenied
		return nil, err
	}
	if err = h.deps.Jobs.UpdateSchedule(ctx, key, schedule, enabled, maxRuns, 0); err != nil {
		return nil, err
	}
	return map[string]any{
		"ok": true, "key": key, "schedule": schedule, "enabled": enabled, "max_runs": maxRuns,
	}, nil
}

func (h *handlers) jobRunNow(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	args := map[string]string{"key": key}
	user, err := requireUser(ctx)
	defer func() { logOp(user, "job_run_now", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if !h.canAccessJob(ctx, user, key) {
		err = errAccessDenied
		return nil, err
	}
	runID, rerr := h.deps.Jobs.RunManual(ctx, key, user.ID)
	if rerr != nil {
		err = rerr
		return nil, err
	}
	return map[string]any{
		"run_id":     runID,
		"status":     "started",
		"started_at": time.Now().UTC(),
	}, nil
}

func (h *handlers) jobGetRun(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	runID := c.Input("run_id")
	args := map[string]string{"run_id": runID}
	user, err := requireUser(ctx)
	defer func() { logOp(user, "job_get_run", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	run, rerr := h.deps.Jobs.GetRun(ctx, runID)
	if rerr != nil {
		err = rerr
		return nil, err
	}
	jobKey, jkErr := h.jobKeyForRun(ctx, run)
	if jkErr != nil {
		err = jkErr
		return nil, err
	}
	if !h.canAccessJob(ctx, user, jobKey) {
		err = errAccessDenied
		return nil, err
	}
	return map[string]any{
		"id":           run.ID,
		"job_key":      jobKey,
		"status":       string(run.Status),
		"result":       run.Result,
		"triggered_by": string(run.TriggeredBy),
		"started_at":   run.StartedAt,
		"ended_at":     run.EndedAt,
	}, nil
}

func (h *handlers) jobListRuns(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	limit := c.InputInt("limit")
	if limit <= 0 {
		limit = 20
	}
	args := map[string]any{"key": key, "limit": limit}
	user, err := requireUser(ctx)
	defer func() { logOp(user, "job_list_runs", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if !h.canAccessJob(ctx, user, key) {
		err = errAccessDenied
		return nil, err
	}
	runs, lerr := h.deps.Jobs.ListRuns(ctx, key, limit)
	if lerr != nil {
		err = lerr
		return nil, err
	}
	out := make([]map[string]any, 0, len(runs))
	for _, r := range runs {
		var dur int64
		if r.EndedAt != nil {
			dur = r.EndedAt.Sub(r.StartedAt).Milliseconds()
		}
		out = append(out, map[string]any{
			"id":           r.ID,
			"status":       string(r.Status),
			"triggered_by": string(r.TriggeredBy),
			"started_at":   r.StartedAt,
			"ended_at":     r.EndedAt,
			"duration_ms":  dur,
		})
	}
	return out, nil
}

func (h *handlers) jobKeyForRun(ctx context.Context, run *entity.JobRun) (string, error) {
	jobs, err := h.deps.Jobs.ListJobs(ctx)
	if err != nil {
		return "", err
	}
	for _, j := range jobs {
		if j.ID == run.JobID {
			return j.Key, nil
		}
	}
	return "", errors.New("parent job not found")
}

// canAccessJob mirrors login.Middleware.RequireJobAccess.
func (h *handlers) canAccessJob(ctx context.Context, user *entity.User, key string) bool {
	if user == nil {
		return false
	}
	return h.deps.Login.CanAccessTool(ctx, user, "/jobs/"+key, entity.VisibilityPrivate)
}

// ── tool_* ───────────────────────────────────────────────────────────

func (h *handlers) toolList(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireUser(ctx)
	defer func() { logOp(user, "tool_list", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	all := h.tools()
	out := make([]map[string]any, 0, len(all))
	for _, t := range all {
		// Tool-category items only — jobs/connectors enumerate elsewhere.
		if t.Category == "job" || t.Category == "connector" {
			continue
		}
		if !h.deps.Login.CanAccessTool(ctx, user, t.Path, t.DefaultVisibility) {
			continue
		}
		hasCfg := len(h.deps.Configs.ListOwned(t.Key)) > 0
		out = append(out, map[string]any{
			"key":         t.Key,
			"name":        t.Name,
			"description": t.Description,
			"icon":        t.Icon,
			"category":    t.Category,
			"has_config":  hasCfg,
		})
	}
	return out, nil
}

func (h *handlers) toolGet(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	args := map[string]string{"key": key}
	user, err := requireUser(ctx)
	defer func() { logOp(user, "tool_get", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	t, ok := h.findTool(key)
	if !ok {
		err = fmt.Errorf("unknown tool %q", key)
		return nil, err
	}
	if !h.deps.Login.CanAccessTool(ctx, user, t.Path, t.DefaultVisibility) {
		err = errAccessDenied
		return nil, err
	}
	cfgs := h.deps.Configs.ListOwned(t.Key)
	return map[string]any{
		"meta": map[string]any{
			"key":         t.Key,
			"name":        t.Name,
			"description": t.Description,
			"icon":        t.Icon,
			"category":    t.Category,
		},
		"configs": configRowsOut(cfgs),
	}, nil
}

func (h *handlers) toolSetConfig(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	key := c.Input("key")
	configKey := c.Input("config_key")
	value := c.Input("value")
	args := map[string]string{"key": key, "config_key": configKey, "value": maskValueForLog(value)}
	user, err := requireUser(ctx)
	var before, after map[string]any
	defer func() {
		logOpDiff(user, "tool_set_config", args, before, after, err, time.Since(start))
	}()
	if err != nil {
		return nil, err
	}
	// The operator prompts change only through prompt_set, which waits
	// for an admin's click; this door would skip it.
	if key == promptguard.ConfigOwner && promptguard.Managed(configKey) {
		err = errManagedPrompt
		return nil, err
	}
	t, ok := h.findTool(key)
	if !ok {
		err = fmt.Errorf("unknown tool %q", key)
		return nil, err
	}
	if !h.deps.Login.CanAccessTool(ctx, user, t.Path, t.DefaultVisibility) {
		err = errAccessDenied
		return nil, err
	}
	row, ok := h.findOwnedRow(key, configKey)
	if !ok {
		err = fmt.Errorf("unknown config %s/%s", key, configKey)
		return nil, err
	}
	if row.Locked {
		err = errLockedRow
		return nil, err
	}
	if row.Required && strings.TrimSpace(value) == "" && !row.IsSecret {
		err = errRequiredEmpty
		return nil, err
	}
	before = configRowOut(row)
	if err = h.deps.Configs.SetOwned(ctx, key, configKey, value); err != nil {
		return nil, err
	}
	if newRow, ok := h.findOwnedRow(key, configKey); ok {
		after = configRowOut(newRow)
	}
	return map[string]any{"ok": true, "key": key, "config_key": configKey, "before": before, "after": after}, nil
}

func (h *handlers) tools() []tool.Tool {
	if h.deps.ToolsFn != nil {
		return h.deps.ToolsFn()
	}
	return h.deps.Tools
}

func (h *handlers) findTool(key string) (tool.Tool, bool) {
	for _, t := range h.tools() {
		if t.Key == key {
			return t, true
		}
	}
	return tool.Tool{}, false
}

func (h *handlers) findOwnedRow(owner, key string) (entity.Config, bool) {
	for _, r := range h.deps.Configs.ListOwned(owner) {
		if r.Key == key {
			return r, true
		}
	}
	return entity.Config{}, false
}

// ── connector_* ──────────────────────────────────────────────────────

func (h *handlers) connectorList(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireUser(ctx)
	defer func() { logOp(user, "connector_list", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	tagIDs := login.GetUserTagIDs(ctx)
	rows, err := h.deps.Connectors.ListVisibleTo(ctx, user.ID, tagIDs, user.IsAdmin())
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		mod, ok := h.deps.Connectors.Module(row.Key)
		if !ok {
			continue
		}
		states, _ := h.deps.Connectors.OperationStates(ctx, row.ID, row.Key)
		count := 0
		for _, op := range mod.AllOps() {
			if states[op.Key] {
				count++
			}
		}
		hasCfg := len(mod.Configs) > 0
		out = append(out, map[string]any{
			"id":          row.ID,
			"key":         row.Key,
			"label":       row.Label,
			"description": describeConnector(mod.Meta.Description, row.Description),
			"icon":        mod.Meta.Icon,
			"status":      h.deps.Connectors.Status(row),
			"total_tools": count,
			"disabled":    row.Disabled,
			"has_config":  hasCfg,
		})
	}
	return out, nil
}

func (h *handlers) connectorGet(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	id := c.Input("id")
	args := map[string]string{"id": id}
	user, err := requireUser(ctx)
	defer func() { logOp(user, "connector_get", args, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	tagIDs := login.GetUserTagIDs(ctx)
	allowed, err := h.deps.Connectors.IsVisibleTo(ctx, id, user.ID, tagIDs, user.IsAdmin())
	if err != nil {
		return nil, err
	}
	if !allowed {
		err = errAccessDenied
		return nil, err
	}
	row, gerr := h.deps.Connectors.Get(ctx, id)
	if gerr != nil {
		err = gerr
		return nil, err
	}
	mod, ok := h.deps.Connectors.Module(row.Key)
	if !ok {
		err = fmt.Errorf("connector module %q not registered", row.Key)
		return nil, err
	}
	cfgs := h.deps.Connectors.RowConfigs(*row)
	modOps := mod.AllOps()
	ops := make([]map[string]any, 0, len(modOps))
	states, _ := h.deps.Connectors.OperationStates(ctx, row.ID, row.Key)
	for _, op := range modOps {
		ops = append(ops, map[string]any{
			"key":         op.Key,
			"name":        op.Name,
			"description": op.Description,
			"destructive": op.Destructive,
			"enabled":     states[op.Key],
		})
	}
	return map[string]any{
		"meta": map[string]any{
			"id":          row.ID,
			"key":         row.Key,
			"label":       row.Label,
			"description": describeConnector(mod.Meta.Description, row.Description),
			"icon":        mod.Meta.Icon,
			"disabled":    row.Disabled,
			"status":      h.deps.Connectors.Status(*row),
			"fixed":       mod.Meta.Fixed,
		},
		"configs":    configRowsOut(cfgs),
		"operations": ops,
	}, nil
}

func (h *handlers) connectorSetConfig(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	id := c.Input("id")
	configKey := c.Input("config_key")
	value := c.Input("value")
	args := map[string]string{"id": id, "config_key": configKey, "value": maskValueForLog(value)}
	user, err := requireUser(ctx)
	var before, after map[string]any
	defer func() {
		logOpDiff(user, "connector_set_config", args, before, after, err, time.Since(start))
	}()
	if err != nil {
		return nil, err
	}
	tagIDs := login.GetUserTagIDs(ctx)
	allowed, aerr := h.deps.Connectors.IsManageableBy(ctx, id, user.ID, tagIDs, user.IsAdmin())
	if aerr != nil {
		err = aerr
		return nil, err
	}
	if !allowed {
		err = errAccessDenied
		return nil, err
	}
	row, gerr := h.deps.Connectors.Get(ctx, id)
	if gerr != nil {
		err = gerr
		return nil, err
	}
	rows := h.deps.Connectors.RowConfigs(*row)
	var target entity.Config
	found := false
	for _, r := range rows {
		if r.Key == configKey {
			target = r
			found = true
			break
		}
	}
	if !found {
		err = fmt.Errorf("unknown config %s/%s", id, configKey)
		return nil, err
	}
	if target.Locked {
		err = errLockedRow
		return nil, err
	}
	if target.Required && strings.TrimSpace(value) == "" && !target.IsSecret {
		err = errRequiredEmpty
		return nil, err
	}
	before = configRowOut(target)
	stored := h.deps.Connectors.LoadConfigs(*row)
	stored[configKey] = value
	if err = h.deps.Connectors.Update(ctx, row.ID, row.Label, stored, row.Disabled); err != nil {
		return nil, err
	}
	for _, r := range h.deps.Connectors.RowConfigs(*row) {
		if r.Key == configKey {
			after = configRowOut(r)
			break
		}
	}
	return map[string]any{"ok": true, "id": id, "config_key": configKey, "before": before, "after": after}, nil
}

// connectorClearConfig empties one stored config value. connector_set_config
// with "" keeps a stored secret, so this is the explicit way to remove one.
// Same gate as connectorSetConfig; locked and required rows are refused.
func (h *handlers) connectorClearConfig(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	id := c.Input("id")
	configKey := c.Input("config_key")
	args := map[string]string{"id": id, "config_key": configKey}
	user, err := requireUser(ctx)
	var before, after map[string]any
	defer func() {
		logOpDiff(user, "connector_clear_config", args, before, after, err, time.Since(start))
	}()
	if err != nil {
		return nil, err
	}
	tagIDs := login.GetUserTagIDs(ctx)
	allowed, aerr := h.deps.Connectors.IsManageableBy(ctx, id, user.ID, tagIDs, user.IsAdmin())
	if aerr != nil {
		err = aerr
		return nil, err
	}
	if !allowed {
		err = errAccessDenied
		return nil, err
	}
	row, gerr := h.deps.Connectors.Get(ctx, id)
	if gerr != nil {
		err = gerr
		return nil, err
	}
	var target entity.Config
	found := false
	for _, r := range h.deps.Connectors.RowConfigs(*row) {
		if r.Key == configKey {
			target = r
			found = true
			break
		}
	}
	if !found {
		err = fmt.Errorf("unknown config %s/%s", id, configKey)
		return nil, err
	}
	if target.Locked {
		err = errLockedRow
		return nil, err
	}
	if target.Required {
		err = errRequiredClear
		return nil, err
	}
	before = configRowOut(target)
	if err = h.deps.Connectors.ClearConfig(ctx, row.ID, configKey); err != nil {
		return nil, err
	}
	for _, r := range h.deps.Connectors.RowConfigs(*row) {
		if r.Key == configKey {
			after = configRowOut(r)
			break
		}
	}
	return map[string]any{"ok": true, "id": id, "config_key": configKey, "before": before, "after": after}, nil
}

// connectorUpdate changes the gear-menu settings of one instance: label,
// per-instance description and the row-level off switch. Same gate as
// connector_set_config.
func (h *handlers) connectorUpdate(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	id := c.Input("id")
	args := map[string]string{"id": id, "label": c.Input("label"), "disabled": c.Input("disabled"), "clear_description": c.Input("clear_description")}
	user, err := requireUser(ctx)
	var before, after map[string]any
	defer func() {
		logOpDiff(user, "connector_update", args, before, after, err, time.Since(start))
	}()
	if err != nil {
		return nil, err
	}
	allowed, aerr := h.deps.Connectors.IsManageableBy(ctx, id, user.ID, login.GetUserTagIDs(ctx), user.IsAdmin())
	if aerr != nil {
		err = aerr
		return nil, err
	}
	if !allowed {
		err = errAccessDenied
		return nil, err
	}
	row, gerr := h.deps.Connectors.Get(ctx, id)
	if gerr != nil {
		err = gerr
		return nil, err
	}
	snap := func(r *entity.Connector) map[string]any {
		return map[string]any{"label": r.Label, "description": r.Description, "disabled": r.Disabled}
	}
	before = snap(row)
	label := strings.TrimSpace(c.Input("label"))
	disabled := strings.TrimSpace(c.Input("disabled"))
	if disabled != "" && disabled != "true" && disabled != "false" {
		err = fmt.Errorf("disabled must be true, false or empty")
		return nil, err
	}
	if label != "" || disabled != "" {
		newLabel := row.Label
		if label != "" {
			newLabel = label
		}
		newDisabled := row.Disabled
		if disabled != "" {
			newDisabled = disabled == "true"
		}
		stored := h.deps.Connectors.LoadConfigs(*row)
		if err = h.deps.Connectors.Update(ctx, row.ID, newLabel, stored, newDisabled); err != nil {
			return nil, err
		}
	}
	switch {
	case strings.TrimSpace(c.Input("clear_description")) == "true":
		err = h.deps.Connectors.SetDescription(ctx, row.ID, "")
	case strings.TrimSpace(c.Input("description")) != "":
		err = h.deps.Connectors.SetDescription(ctx, row.ID, strings.TrimSpace(c.Input("description")))
	}
	if err != nil {
		return nil, err
	}
	fresh, gerr := h.deps.Connectors.Get(ctx, id)
	if gerr != nil {
		err = gerr
		return nil, err
	}
	after = snap(fresh)
	return map[string]any{"ok": true, "id": id, "before": before, "after": after}, nil
}

// connectorDelete hard-deletes one instance, as the gear menu's Delete
// does: row + configs + operation switches, then the owner tag. Run history
// is kept. Same gate as connector_set_config.
func (h *handlers) connectorDelete(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	id := c.Input("id")
	args := map[string]string{"id": id}
	user, err := requireUser(ctx)
	var before map[string]any
	defer func() {
		logOpDiff(user, "connector_delete", args, before, nil, err, time.Since(start))
	}()
	if err != nil {
		return nil, err
	}
	allowed, aerr := h.deps.Connectors.IsManageableBy(ctx, id, user.ID, login.GetUserTagIDs(ctx), user.IsAdmin())
	if aerr != nil {
		err = aerr
		return nil, err
	}
	if !allowed {
		err = errAccessDenied
		return nil, err
	}
	row, gerr := h.deps.Connectors.Get(ctx, id)
	if gerr != nil {
		err = gerr
		return nil, err
	}
	before = map[string]any{"key": row.Key, "label": row.Label}
	if err = h.deps.Connectors.Delete(ctx, row.ID); err != nil {
		return nil, err
	}
	if h.deps.DeleteOwnerTag != nil {
		// Best effort, like the UI: the row is already gone.
		_ = h.deps.DeleteOwnerTag(ctx, row.ID)
	}
	return map[string]any{"ok": true, "id": id, "key": row.Key, "label": row.Label}, nil
}

// ── system_* ─────────────────────────────────────────────────────────

func (h *handlers) systemStatus(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "system_status", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if err = requireTray(); err != nil {
		return nil, err
	}
	return map[string]any{
		"server_running": processctl.IsServerRunning(),
		"server_port":    processctl.ServerPort(),
		"worker_running": processctl.IsWorkerRunning(),
		"run_mode":       runMode(),
	}, nil
}

func (h *handlers) systemServerStart(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "system_server_start", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if err = requireTray(); err != nil {
		return nil, err
	}
	if err = processctl.StartServer(); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "port": processctl.ServerPort()}, nil
}

func (h *handlers) systemServerStop(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "system_server_stop", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if err = requireTray(); err != nil {
		return nil, err
	}
	if err = processctl.StopServer(); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (h *handlers) systemWorkerStart(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "system_worker_start", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if err = requireTray(); err != nil {
		return nil, err
	}
	if err = processctl.StartWorker(); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (h *handlers) systemWorkerStop(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "system_worker_stop", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if err = requireTray(); err != nil {
		return nil, err
	}
	if err = processctl.StopWorker(); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (h *handlers) systemPrefsGet(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	user, err := requireAdmin(ctx)
	defer func() { logOp(user, "system_prefs_get", nil, err, time.Since(start)) }()
	if err != nil {
		return nil, err
	}
	if err = requireTray(); err != nil {
		return nil, err
	}
	cfg, lerr := userconfig.Load(h.deps.AppName)
	if lerr != nil {
		err = lerr
		return nil, err
	}
	return cfg, nil
}

func (h *handlers) systemPrefsSet(c *connector.Ctx) (any, error) {
	start := time.Now()
	ctx := c.Context()
	args := collectPrefsInput(c)
	user, err := requireAdmin(ctx)
	var before, after userconfig.Config
	defer func() {
		logOpDiff(user, "system_prefs_set", args, before, after, err, time.Since(start))
	}()
	if err != nil {
		return nil, err
	}
	if err = requireTray(); err != nil {
		return nil, err
	}
	cfg, lerr := userconfig.Load(h.deps.AppName)
	if lerr != nil {
		err = lerr
		return nil, err
	}
	before = cfg
	applyPrefsPatch(&cfg, c)
	if err = userconfig.Save(h.deps.AppName, cfg); err != nil {
		return nil, err
	}
	after = cfg
	return cfg, nil
}

// applyPrefsPatch merges only fields present in the LLM input. Empty
// strings on the input map are treated as "field not present" — wick
// reflects pointer fields to make this cheap, but Ctx.Input flattens
// to strings, so we read with explicit per-key has-value checks.
func applyPrefsPatch(cfg *userconfig.Config, c *connector.Ctx) {
	if v := c.Input("auto_start_app"); v != "" {
		cfg.AutoStartApp = c.InputBool("auto_start_app")
	}
	if v := c.Input("auto_start_server"); v != "" {
		cfg.AutoStartServer = c.InputBool("auto_start_server")
	}
	if v := c.Input("auto_start_worker"); v != "" {
		cfg.AutoStartWorker = c.InputBool("auto_start_worker")
	}
	if v := c.Input("auto_update"); v != "" {
		cfg.AutoUpdate = c.InputBool("auto_update")
	}
	if v := c.Input("port"); v != "" {
		cfg.Port = c.InputInt("port")
	}
	if v := c.Input("log_retention_days"); v != "" {
		cfg.LogRetentionDays = c.InputInt("log_retention_days")
	}
	if v := c.Input("database_path"); v != "" {
		cfg.DatabasePath = v
	}
}

func collectPrefsInput(c *connector.Ctx) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"auto_start_app", "auto_start_server", "auto_start_worker", "auto_update", "port", "log_retention_days", "database_path"} {
		if v := c.Input(k); v != "" {
			out[k] = v
		}
	}
	return out
}

func runMode() string {
	if processctl.IsManaged() {
		return "tray"
	}
	return "headless"
}

// maskValueForLog hides secrets from the audit log. Distinguishing
// secret rows here requires a key lookup the caller has already done;
// pass through wick_enc_ tokens (already opaque) and replace anything
// else with a fixed sentinel so the LLM-supplied plaintext never
// reaches mcp.log.
func maskValueForLog(v string) string {
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, "wick_enc_") || strings.HasPrefix(v, "wick_cenc_") {
		return v
	}
	return "***"
}
