package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	wf "github.com/yogasw/wick/internal/agents/workflow"
	wfcanvas "github.com/yogasw/wick/internal/agents/workflow/canvas"
	"github.com/yogasw/wick/internal/agents/workflow/integration"
	wfmcp "github.com/yogasw/wick/internal/agents/workflow/mcp"
	"github.com/yogasw/wick/internal/agents/workflow/wftest"
	"github.com/yogasw/wick/pkg/connector"
)

// WorkflowOwnership records the human a workflow belongs to, so a workflow
// an agent creates on someone's behalf is reachable by that person instead
// of only by admins. Implemented by the API layer over the owner:<id> tag;
// nil when unwired (tests, file-store installs), which just skips the step.
type WorkflowOwnership interface {
	RegisterOwner(ctx context.Context, userID, workflowID string)
}

var workflowOwnership WorkflowOwnership

// SetWorkflowOwnership wires the owner recorder. Called once at boot.
func SetWorkflowOwnership(o WorkflowOwnership) { workflowOwnership = o }

// WorkflowSharing shares a workflow with people: each holder of its
// owner:<id> tag sees and edits it. Implemented by the agents API layer
// (one implementation with the workflow list's Share dialog); every call is
// checked against the caller. nil when unwired, and the ops say so.
type WorkflowSharing interface {
	List(ctx context.Context, callerID, workflowID string) (any, error)
	Add(ctx context.Context, callerID, workflowID, email string) (any, error)
	Remove(ctx context.Context, callerID, workflowID, who string) (any, error)
}

var workflowSharing WorkflowSharing

// SetWorkflowSharing wires the sharing implementation. Called once at boot.
func SetWorkflowSharing(s WorkflowSharing) { workflowSharing = s }

func sharingReady() error {
	if workflowSharing == nil {
		return fmt.Errorf("workflow sharing is not available on this install")
	}
	return nil
}

func (h *handlers) shares(c *connector.Ctx) (any, error) {
	if err := sharingReady(); err != nil {
		return nil, err
	}
	return workflowSharing.List(c.Context(), strings.TrimSpace(c.CallerUserID()), c.Input("id"))
}

func (h *handlers) share(c *connector.Ctx) (any, error) {
	if err := sharingReady(); err != nil {
		return nil, err
	}
	return workflowSharing.Add(c.Context(), strings.TrimSpace(c.CallerUserID()), c.Input("id"), c.Input("email"))
}

func (h *handlers) unshare(c *connector.Ctx) (any, error) {
	if err := sharingReady(); err != nil {
		return nil, err
	}
	return workflowSharing.Remove(c.Context(), strings.TrimSpace(c.CallerUserID()), c.Input("id"), c.Input("user"))
}

// ── Tier 1: introspection ──────────────────────────────────────────────

func (h *handlers) workspace(c *connector.Ctx) (any, error) {
	return h.ops.Workspace(), nil
}

func (h *handlers) nodeTypes(c *connector.Ctx) (any, error) {
	return h.ops.NodeTypes(), nil
}

func (h *handlers) triggerTypes(c *connector.Ctx) (any, error) {
	return h.ops.TriggerTypes(), nil
}

func (h *handlers) channels(c *connector.Ctx) (any, error) {
	return h.ops.ChannelsList(), nil
}

func (h *handlers) nodeDetail(c *connector.Ctx) (any, error) {
	return h.ops.NodeDetail(c.Input("node_type"))
}

func (h *handlers) integration(c *connector.Ctx) (any, error) {
	rawActions := h.ops.IntegrationActions()
	actions := make([]map[string]any, len(rawActions))
	for i, a := range rawActions {
		actions[i] = map[string]any{
			"channel":       a.Channel,
			"action":        a.Action,
			"name":          a.Name,
			"description":   a.Description,
			"destructive":   a.Destructive,
			"input_schema":  integration.StructSchema(a.InputType),
			"output_schema": integration.StructSchema(a.OutputType),
		}
	}

	rawEvents := h.ops.IntegrationEvents()
	events := make([]map[string]any, len(rawEvents))
	for i, e := range rawEvents {
		ev := map[string]any{
			"channel":     e.Channel,
			"event":       e.Event,
			"name":        e.Name,
			"description": e.Description,
		}
		if e.MatchSchema != nil {
			ev["match_schema"] = e.MatchSchema
		}
		events[i] = ev
	}

	return map[string]any{
		"events":  events,
		"actions": actions,
	}, nil
}

func (h *handlers) connectors(c *connector.Ctx) (any, error) {
	return h.ops.ConnectorsList(), nil
}

func (h *handlers) skills(c *connector.Ctx) (any, error) {
	provider := c.Input("provider")
	return h.ops.SkillsList(ctxFrom(c), provider)
}

func (h *handlers) providers(c *connector.Ctx) (any, error) {
	return h.ops.ProvidersList(), nil
}

func (h *handlers) list(c *connector.Ctx) (any, error) {
	filter := strings.ToLower(c.Input("filter"))
	summaries, err := h.ops.List()
	if err != nil {
		return nil, err
	}
	if filter == "" {
		return summaries, nil
	}
	out := make([]wfmcp.Summary, 0)
	for _, s := range summaries {
		if strings.Contains(strings.ToLower(s.Name), filter) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (h *handlers) get(c *connector.Ctx) (any, error) {
	w, err := h.ops.Get(c.Input("id"))
	if err != nil {
		return nil, err
	}
	for i, tr := range w.Triggers {
		w.Triggers[i].Match = normalizeMatch(tr.Match)
	}
	return w, nil
}

// normalizeMatch expands picker JSON strings to native slices so MCP
// responses always show human-readable format and AI writes it back correctly.
func normalizeMatch(m map[string]any) map[string]any {
	if len(m) == 0 {
		return m
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		s, ok := v.(string)
		if !ok {
			out[k] = v
			continue
		}
		s2 := strings.TrimSpace(s)
		if strings.HasPrefix(s2, "[") {
			var arr []map[string]any
			if err := json.Unmarshal([]byte(s2), &arr); err == nil {
				out[k] = arr
				continue
			}
		}
		out[k] = v
	}
	return out
}

func (h *handlers) checkName(c *connector.Ctx) (any, error) {
	conflict, err := h.ops.Service.FindByName(c.Input("name"), c.Input("except_id"))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"available":   conflict == "",
		"conflict_id": conflict,
	}, nil
}

// ── Tier 2: write ──────────────────────────────────────────────────────

func (h *handlers) create(c *connector.Ctx) (any, error) {
	caller := strings.TrimSpace(c.CallerUserID())
	in := wfmcp.CreateInput{
		Name:      c.Input("name"),
		Template:  c.Input("template"),
		CreatedBy: caller,
	}
	w, err := h.ops.Create(in)
	if err != nil {
		return nil, err
	}
	// The human behind the session owns what the agent just made for them.
	// Skipped for an ownerless/system caller, which leaves the workflow
	// admin-only rather than owned by a synthetic account.
	if caller != "" && workflowOwnership != nil {
		workflowOwnership.RegisterOwner(c.Context(), caller, w.ID)
	}
	// Auto-publish + enable on create — user explicitly opted in by
	// calling create. Apply top-down canvas so the editor renders the
	// scaffold readably without manual dragging. Subsequent edits land
	// in draft and need an explicit workflow_publish to go live.
	w = topDownLayout(w)
	w.Enabled = true
	if err := h.ops.Service.Update(w.ID, w); err != nil {
		return nil, fmt.Errorf("auto-publish: %w", err)
	}
	if h.ops.Reload != nil {
		if err := h.ops.Reload(w.ID); err != nil {
			return nil, fmt.Errorf("create ok, reload failed: %w", err)
		}
	}
	return map[string]any{
		"id":        w.ID,
		"name":      w.Name,
		"enabled":   true,
		"published": true,
	}, nil
}

func (h *handlers) deleteWorkflow(c *connector.Ctx) (any, error) {
	if err := h.ops.Delete(c.Input("id")); err != nil {
		return nil, err
	}
	return ok("workflow deleted"), nil
}

func (h *handlers) addNode(c *connector.Ctx) (any, error) {
	var node wf.Node
	if err := parseJSON(c.Input("node"), &node); err != nil {
		return nil, fmt.Errorf("node: %w", err)
	}
	// ID is hidden UUID — caller pass Label only, server mint ID.
	// Backward compat: explicit ID still accepted (legacy AI prompts).
	if node.ID == "" {
		node.ID = uuid.NewString()
	}
	wf, err := h.ops.AddNode(c.Input("id"), node)
	if err != nil {
		return nil, err
	}
	return withArgModesWarnings(h, c.Input("id"), wf), nil
}

func (h *handlers) updateNode(c *connector.Ctx) (any, error) {
	var patch map[string]any
	if err := parseJSON(c.Input("patch"), &patch); err != nil {
		return nil, fmt.Errorf("patch: %w", err)
	}
	wf, err := h.ops.UpdateNode(c.Input("id"), c.Input("node_id"), patch)
	if err != nil {
		return nil, err
	}
	return withArgModesWarnings(h, c.Input("id"), wf), nil
}

// withArgModesWarnings wraps a workflow response with any arg_modes
// warnings from the current draft — e.g. expression="fixed" but value
// contains {{...}}, which means the template will NOT render at runtime.
func withArgModesWarnings(h *handlers, id string, w any) any {
	vr := h.ops.ValidateRich(id)
	if len(vr.Warnings) == 0 {
		return w
	}
	msgs := make([]string, 0, len(vr.Warnings))
	for _, warn := range vr.Warnings {
		msgs = append(msgs, warn.Path+": "+warn.Message)
	}
	return map[string]any{
		"workflow": w,
		"warnings": msgs,
		"_hint":    "⚠ Some nodes have arg_modes=fixed but contain {{...}} — these templates will NOT render at runtime. Set arg_modes to expression or remove {{}} if you want static text.",
	}
}

func (h *handlers) deleteNode(c *connector.Ctx) (any, error) {
	return h.ops.DeleteNode(c.Input("id"), c.Input("node_id"))
}

func (h *handlers) connect(c *connector.Ctx) (any, error) {
	return h.ops.Connect(c.Input("id"), c.Input("from_id"), c.Input("to_id"), c.Input("case_label"))
}

func (h *handlers) disconnect(c *connector.Ctx) (any, error) {
	return h.ops.Disconnect(c.Input("id"), c.Input("from_id"), c.Input("to_id"))
}

func (h *handlers) moveNode(c *connector.Ctx) (any, error) {
	return h.ops.MoveNode(c.Input("id"), c.Input("node_id"), c.InputInt("x"), c.InputInt("y"))
}

func (h *handlers) moveNodes(c *connector.Ctx) (any, error) {
	var moves []wfcanvas.NodeMove
	if err := parseJSON(c.Input("moves"), &moves); err != nil {
		return nil, fmt.Errorf("moves: %w", err)
	}
	return h.ops.MoveNodes(c.Input("id"), moves)
}

// apply runs a whole edit batch and answers with counts and warnings only.
// Echoing the full workflow (as the single-step ops do) is what made a
// ten-step edit cost ten copies of it; the caller already knows what it
// sent, and workflow_canvas_view / workflow_get are there when it needs more.
func (h *handlers) apply(c *connector.Ctx) (any, error) {
	var ops []wfcanvas.EditOp
	if err := parseJSON(c.Input("ops"), &ops); err != nil {
		return nil, fmt.Errorf("ops: %w", err)
	}
	minted, err := prepareApplyOps(ops)
	if err != nil {
		return nil, err
	}
	w, err := h.ops.Apply(c.Input("id"), ops)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"ok":       true,
		"applied":  len(ops),
		"nodes":    len(w.Graph.Nodes),
		"edges":    len(w.Graph.Edges),
		"triggers": len(w.Triggers),
		"draft":    true,
	}
	if len(minted) > 0 {
		out["minted"] = minted
	}
	if vr := h.ops.ValidateRich(c.Input("id")); len(vr.Warnings) > 0 {
		msgs := make([]string, 0, len(vr.Warnings))
		for _, warn := range vr.Warnings {
			msgs = append(msgs, warn.Path+": "+warn.Message)
		}
		out["warnings"] = msgs
	}
	return out, nil
}

// mintedID tells the caller which id an id-less add_node step received;
// without it the new node could not be referenced by any later call.
type mintedID struct {
	OpIndex int    `json:"op_index"` // position of the add_node step in the ops array
	Label   string `json:"label,omitempty"`
	ID      string `json:"id"`
}

// prepareApplyOps checks a batch before it reaches the canvas and mints ids
// for id-less add_node steps, the same contract as workflow_add_node.
//
// delete_node is refused here: workflow_delete_node is a destructive op an
// admin can leave switched off, and a non-destructive batch op that could
// delete anyway would make that gate meaningless.
func prepareApplyOps(ops []wfcanvas.EditOp) ([]mintedID, error) {
	var minted []mintedID
	for i := range ops {
		switch ops[i].Op {
		case "delete_node":
			return nil, fmt.Errorf("ops[%d] delete_node: not allowed in a batch — deleting is destructive, use workflow_delete_node", i)
		case "add_node":
			if n := ops[i].Node; n != nil && n.ID == "" {
				n.ID = uuid.NewString()
				minted = append(minted, mintedID{OpIndex: i, Label: n.Label, ID: n.ID})
			}
		}
	}
	return minted, nil
}

func (h *handlers) autoLayout(c *connector.Ctx) (any, error) {
	var nodeIDs []string
	if s := strings.TrimSpace(c.Input("node_ids")); s != "" {
		if err := parseJSON(s, &nodeIDs); err != nil {
			return nil, fmt.Errorf("node_ids: %w", err)
		}
	}
	return h.ops.AutoLayout(c.Input("id"), nodeIDs)
}

func (h *handlers) canvasView(c *connector.Ctx) (any, error) {
	return h.ops.CanvasView(c.Input("id"))
}

func (h *handlers) setTriggers(c *connector.Ctx) (any, error) {
	var triggers []wf.Trigger
	if err := parseJSON(c.Input("triggers"), &triggers); err != nil {
		return nil, fmt.Errorf("triggers: %w", err)
	}
	return h.ops.SetTriggers(c.Input("id"), triggers)
}

func (h *handlers) toggle(c *connector.Ctx) (any, error) {
	enabled := c.Input("enabled") == "true"
	return h.ops.Toggle(c.Input("id"), enabled)
}

func (h *handlers) publish(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	enable := c.Input("enable") != "false" // default true
	// Attribute the publish to the caller so version history names a human.
	w, err := h.ops.Service.Publish(id, strings.TrimSpace(c.CallerUserID()))
	if err != nil {
		return nil, err
	}
	if enable && !w.Enabled {
		if _, err := h.ops.Toggle(id, true); err != nil {
			return nil, fmt.Errorf("publish ok, enable failed: %w", err)
		}
		w.Enabled = true
	}
	if h.ops.Reload != nil {
		if err := h.ops.Reload(id); err != nil {
			return nil, fmt.Errorf("publish ok, reload failed: %w", err)
		}
	}
	return map[string]any{
		"ok":      true,
		"id":      w.ID,
		"enabled": w.Enabled,
		"message": "Draft promoted to published.",
	}, nil
}

func (h *handlers) discardDraft(c *connector.Ctx) (any, error) {
	if err := h.ops.Service.DiscardDraft(c.Input("id")); err != nil {
		return nil, err
	}
	return ok("draft discarded"), nil
}

func (h *handlers) hasDraft(c *connector.Ctx) (any, error) {
	return map[string]any{"has_draft": h.ops.Service.HasDraft(c.Input("id"))}, nil
}

// ── Tier 3: action ─────────────────────────────────────────────────────

func (h *handlers) validate(c *connector.Ctx) (any, error) {
	return h.ops.ValidateRich(c.Input("id")), nil
}

func (h *handlers) templateTest(c *connector.Ctx) (any, error) {
	in := wfmcp.TemplateTestInput{
		Template:    c.Input("template"),
		Context:     c.Input("context"),
		SampleEvent: c.Input("sample_event"),
	}
	return h.ops.TemplateTest(in)
}

func (h *handlers) pickerResolve(c *connector.Ctx) (any, error) {
	in := wfmcp.PickerResolveInput{
		Source: c.Input("source"),
		Query:  c.Input("query"),
		Limit:  c.InputInt("limit"),
	}
	return h.ops.PickerResolve(ctxFrom(c), in)
}

func (h *handlers) describe(c *connector.Ctx) (any, error) {
	return h.ops.Describe(c.Input("id"))
}

func (h *handlers) watch(c *connector.Ctx) (any, error) {
	in := wfmcp.WatchInput{
		WorkflowID:  c.Input("workflow_id"),
		TriggerID:   c.Input("trigger_id"),
		NodeID:      c.Input("node_id"),
		Status:      c.Input("status"),
		Since:       c.Input("since"),
		Limit:       c.InputInt("limit"),
		WaitSeconds: c.InputInt("wait_seconds"),
		Expect:      c.InputInt("expect"),
		StopOnFirst: c.InputBool("stop_on_first"),
	}
	return h.ops.Watch(ctxFrom(c), in)
}

func (h *handlers) simulate(c *connector.Ctx) (any, error) {
	var evt wf.Event
	if err := parseJSON(c.Input("event"), &evt); err != nil {
		return nil, fmt.Errorf("event: %w", err)
	}
	return h.ops.Simulate(ctxFrom(c), c.Input("id"), evt)
}

func (h *handlers) runTests(c *connector.Ctx) (any, error) {
	if h.runner == nil {
		return nil, fmt.Errorf("test runner not configured — wire wftest.Runner via workflow.ModuleWithRunner")
	}
	id := c.Input("id")
	filter := c.Input("filter")

	results, cov, err := h.runner.RunAllWithCoverage(ctxFrom(c), id)
	if err != nil {
		return nil, err
	}

	type caseRow struct {
		Name       string   `json:"name"`
		Pass       bool     `json:"pass"`
		Failures   []string `json:"failures,omitempty"`
		DurationMs int64    `json:"duration_ms"`
	}
	rows := make([]caseRow, 0, len(results))
	for _, r := range results {
		if filter != "" && !matchesFilter(r.Name, filter) {
			continue
		}
		rows = append(rows, caseRow{
			Name:       r.Name,
			Pass:       r.Pass,
			Failures:   r.Failures,
			DurationMs: r.Duration.Milliseconds(),
		})
	}

	passCount := 0
	for _, r := range rows {
		if r.Pass {
			passCount++
		}
	}

	return map[string]any{
		"cases": rows,
		"total": len(rows),
		"pass":  passCount,
		"fail":  len(rows) - passCount,
		"coverage": map[string]any{
			"total_nodes":    cov.TotalNodes,
			"hit_nodes":      cov.HitCount(),
			"percent":        cov.Percent(),
			"untested_nodes": cov.Untested,
		},
	}, nil
}

func (h *handlers) testCoverage(c *connector.Ctx) (any, error) {
	if h.runner == nil {
		return nil, fmt.Errorf("test runner not configured")
	}
	_, cov, err := h.runner.RunAllWithCoverage(ctxFrom(c), c.Input("id"))
	if err != nil {
		return nil, err
	}
	hitList := make([]string, 0, len(cov.HitNodes))
	for id := range cov.HitNodes {
		hitList = append(hitList, id)
	}
	return map[string]any{
		"total_nodes":    cov.TotalNodes,
		"hit_nodes":      hitList,
		"untested_nodes": cov.Untested,
		"percent":        cov.Percent(),
	}, nil
}

func (h *handlers) recordTest(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	runID := c.Input("run_id")

	state, err := h.ops.StateStore.Load(id, runID)
	if err != nil {
		return nil, fmt.Errorf("load run %s: %w", runID, err)
	}

	// Shape matches wftest.Case so wftest.Runner.LoadCases can parse it.
	// Assertions cover path + final status; expected_output snapshots the
	// final per-node outputs as a regression check.
	assertions := []map[string]any{
		{"subject": "status", "operator": "==", "value": state.Status},
	}
	if len(state.Completed) > 0 {
		assertions = append(assertions, map[string]any{
			"subject": "path", "operator": "path_taken", "value": state.Completed,
		})
	}
	fixture := map[string]any{
		"name":            "auto-" + runID[:min(8, len(runID))],
		"input":           map[string]any{"Event": state.Event},
		"expected_output": state.Outputs,
		"assertions":      assertions,
	}
	data, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		return nil, err
	}
	name := "auto-" + runID[:min(8, len(runID))]
	if err := h.ops.SaveTest(id, name, data); err != nil {
		return nil, fmt.Errorf("save fixture: %w", err)
	}
	return map[string]any{"name": name, "fixture": string(data)}, nil
}

func (h *handlers) captureFixture(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	runID := c.Input("run_id")
	nodeID := c.Input("node_id")

	state, err := h.ops.StateStore.Load(id, runID)
	if err != nil {
		return nil, fmt.Errorf("load run: %w", err)
	}
	output, exists := state.Outputs[nodeID]
	if !exists {
		return nil, fmt.Errorf("node %q not found in run outputs (available: %v)", nodeID, outputKeys(state.Outputs))
	}
	// Single wftest.Case asserting the named node's output equals the
	// captured snapshot. Whole workflow runs but assertion targets one node.
	fixture := map[string]any{
		"name":  "node-" + nodeID + "-" + runID[:min(8, len(runID))],
		"input": map[string]any{"Event": state.Event},
		"expected_output": map[string]any{
			nodeID: output,
		},
	}
	data, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		return nil, err
	}
	name := "node-" + nodeID
	if err := h.ops.SaveTest(id, name, data); err != nil {
		return nil, fmt.Errorf("save fixture: %w", err)
	}
	return map[string]any{"name": name, "fixture": string(data)}, nil
}

func (h *handlers) runNow(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	var evt wf.Event
	rawEvt := strings.TrimSpace(c.Input("event"))
	if rawEvt != "" {
		if err := parseJSON(rawEvt, &evt); err != nil {
			return nil, fmt.Errorf("event: %w", err)
		}
	} else {
		evt = wf.Event{Type: string(wf.TriggerManual)}
	}
	if err := h.ops.RunNow(ctxFrom(c), id, evt); err != nil {
		return nil, err
	}
	return ok("run enqueued"), nil
}

func (h *handlers) getRuns(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	limit := c.InputInt("limit")
	if limit <= 0 {
		limit = 20
	}
	summaries, _, err := h.ops.GetRunSummaries(id, 0, limit)
	if err != nil {
		return nil, err
	}
	return summaries, nil
}

func (h *handlers) getRun(c *connector.Ctx) (any, error) {
	state, err := h.ops.StateStore.Load(c.Input("id"), c.Input("run_id"))
	if err != nil {
		return nil, err
	}
	return state, nil
}

func (h *handlers) getRunEvents(c *connector.Ctx) (any, error) {
	const tailCap = 200
	events, total, err := h.ops.StateStore.ListEventsTail(c.Input("id"), c.Input("run_id"), tailCap)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"events":    events,
		"total":     total,
		"truncated": total > len(events),
	}, nil
}

func (h *handlers) copyRunToEditor(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	runID := c.Input("run_id")

	state, err := h.ops.StateStore.Load(id, runID)
	if err != nil {
		return nil, fmt.Errorf("run not found: %w", err)
	}
	w, err := h.ops.Service.Load(id)
	if err != nil {
		return nil, fmt.Errorf("load workflow: %w", err)
	}
	hadDraft := h.ops.Service.HasDraft(id)
	if err := h.ops.Service.SaveDraft(id, w); err != nil {
		return nil, fmt.Errorf("save draft: %w", err)
	}
	// Caller fetches the run's per-node outputs separately via
	// workflow_get_run + passes them as node_outputs to workflow_exec_node
	// when they want Execute Step to prefill from real data.
	return map[string]any{
		"ok":        true,
		"id":        id,
		"run_id":    runID,
		"had_draft": hadDraft,
		"outputs":   state.Outputs,
		"message":   "Workflow loaded as draft. Outputs returned for prefilling Execute Step. Ask user before publishing.",
	}, nil
}

func (h *handlers) replayRun(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	runID := c.Input("run_id")
	state, err := h.ops.StateStore.Load(id, runID)
	if err != nil {
		return nil, fmt.Errorf("load run: %w", err)
	}
	if err := h.ops.RunNow(ctxFrom(c), id, state.Event); err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":       true,
		"replayed": runID,
		"message":  "Replay enqueued with the original trigger event. Use workflow_get_runs to find the new run ID.",
	}, nil
}

func (h *handlers) listTestCases(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	names, err := h.ops.ListTests(id)
	if err != nil {
		return nil, err
	}
	type row struct {
		Name           string `json:"name"`
		AssertionCount int    `json:"assertion_count"`
	}
	rows := []row{}
	for _, name := range names {
		data, err := h.ops.GetTest(id, name)
		if err != nil {
			rows = append(rows, row{Name: name})
			continue
		}
		var tc wftest.Case
		_ = json.Unmarshal(data, &tc)
		rows = append(rows, row{Name: name, AssertionCount: len(tc.Assertions)})
	}
	return rows, nil
}

func (h *handlers) saveTestCase(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	name := strings.TrimSpace(c.Input("name"))
	if name == "" {
		return nil, fmt.Errorf("name is required")
	}
	for _, ch := range name {
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_') {
			return nil, fmt.Errorf("name must be id-safe (a-z, 0-9, dash, underscore)")
		}
	}
	var in wftest.Input
	if err := parseJSON(c.Input("input"), &in); err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	var assertions []wftest.Assertion
	if raw := strings.TrimSpace(c.Input("assertions")); raw != "" {
		if err := parseJSON(raw, &assertions); err != nil {
			return nil, fmt.Errorf("assertions: %w", err)
		}
	}
	tc := wftest.Case{Name: name, Input: in, Assertions: assertions}
	data, err := json.MarshalIndent(tc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := h.ops.SaveTest(id, name, data); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "name": name}, nil
}

func (h *handlers) deleteTestCase(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	name := c.Input("name")
	if err := h.ops.DeleteTest(id, name); err != nil {
		return nil, err
	}
	return ok("test case deleted"), nil
}

func (h *handlers) getRunLog(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	runID := c.Input("run_id")
	state, err := h.ops.StateStore.Load(id, runID)
	if err != nil {
		return nil, fmt.Errorf("load state: %w", err)
	}
	events, _ := h.ops.StateStore.ListEvents(id, runID)

	// Compute per-node durations from start/complete pairs in events.jsonl.
	type nodeTiming struct {
		Node       string `json:"node"`
		Status     string `json:"status"`
		DurationMs int64  `json:"duration_ms"`
		Error      string `json:"error,omitempty"`
	}
	starts := map[string]time.Time{}
	timings := []nodeTiming{}
	for _, ev := range events {
		switch ev.Event {
		case wf.EventNodeStarted:
			starts[ev.Node] = ev.TS
		case wf.EventNodeCompleted, wf.EventNodeFailed:
			start, ok := starts[ev.Node]
			var dur int64
			if ok {
				dur = ev.TS.Sub(start).Milliseconds()
			}
			status := "success"
			errMsg := ""
			if ev.Event == wf.EventNodeFailed {
				status = "failed"
				if ev.Data != nil {
					if m, ok2 := ev.Data["error"].(string); ok2 {
						errMsg = m
					}
				}
			}
			timings = append(timings, nodeTiming{
				Node: ev.Node, Status: status, DurationMs: dur, Error: errMsg,
			})
		}
	}

	totalDur := int64(0)
	if state.EndedAt != nil {
		totalDur = state.EndedAt.Sub(state.StartedAt).Milliseconds()
	}

	resp := map[string]any{
		"run_id":        runID,
		"workflow_id":   id,
		"status":        state.Status,
		"started_at":    state.StartedAt,
		"ended_at":      state.EndedAt,
		"duration_ms":   totalDur,
		"entry":         state.Entry,
		"completed":     state.Completed,
		"failed":        state.Failed,
		"skipped":       state.Skipped,
		"error":         state.Error,
		"node_timings":  timings,
		"events_count":  len(events),
		"trigger_event": state.Event,
	}

	// Diagnose flag → classify error + propose fix. Cheap when the run
	// succeeded (we only return Status + PathTaken) and bounded
	// regardless of error class (rule table is finite).
	if c.InputBool("diagnose") {
		w, err := h.ops.Service.Load(id)
		if err == nil {
			diag := h.ops.Diagnose(ctxFrom(c), w, state)
			resp["diagnosis"] = diag
		}
	}
	return resp, nil
}

func (h *handlers) requestReview(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	// Disable the workflow so it needs admin approval before going live.
	if _, err := h.ops.Toggle(id, false); err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":      true,
		"message": "Workflow disabled and submitted for review. Admin must enable it after inspection.",
		"url":     "/tools/agents/workflows/edit/" + id,
	}, nil
}

// ── helpers ────────────────────────────────────────────────────────────

// runner is injected separately from ops so tests can wire it independently.
// Set via ModuleWithRunner.
func (h *handlers) withRunner(r *wftest.Runner) {
	h.runner = r
}

func matchesFilter(name, filter string) bool {
	filter = strings.ToLower(filter)
	name = strings.ToLower(name)
	if strings.HasPrefix(filter, "node:") {
		return strings.Contains(name, strings.TrimPrefix(filter, "node:"))
	}
	if strings.HasPrefix(filter, "integration:") {
		return strings.Contains(name, "integration")
	}
	return strings.Contains(name, filter)
}

func buildNodeMocks(outputs map[string]any) []map[string]any {
	mocks := make([]map[string]any, 0, len(outputs))
	for nodeID, out := range outputs {
		mocks = append(mocks, map[string]any{
			"node":     nodeID,
			"response": out,
		})
	}
	return mocks
}

func outputKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ── Lock / Guard / Versions / Execute step ───────────────────────────

func (h *handlers) lock(c *connector.Ctx) (any, error) {
	id := c.Input("id")
	locked := c.InputBool("locked")
	if err := h.ops.SetLock(id, locked); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "locked": locked}, nil
}

func (h *handlers) guardReport(c *connector.Ctx) (any, error) {
	report, err := h.ops.GuardReport(ctxFrom(c), c.Input("id"))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":           report.OK,
		"violations":   report.Violations,
		"content_hash": report.ContentHash,
	}, nil
}

func (h *handlers) versions(c *connector.Ctx) (any, error) {
	rows, err := h.ops.Versions(c.Input("id"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"versions": rows}, nil
}

func (h *handlers) versionDetail(c *connector.Ctx) (any, error) {
	vid := c.InputInt("version_id")
	if vid <= 0 {
		return nil, fmt.Errorf("version_id is required")
	}
	row, err := h.ops.VersionDetail(uint(vid))
	if err != nil {
		return nil, err
	}
	if row.WorkflowID != c.Input("id") {
		return nil, fmt.Errorf("version %d does not belong to workflow %q", vid, c.Input("id"))
	}
	return row, nil
}

func (h *handlers) restoreVersion(c *connector.Ctx) (any, error) {
	vid := c.InputInt("version_id")
	if vid <= 0 {
		return nil, fmt.Errorf("version_id is required")
	}
	newID, err := h.ops.RestoreVersion(c.Input("id"), uint(vid), "")
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"ok":               true,
		"draft_version_id": newID,
		"message":          "Snapshot copied to draft. Call workflow_publish to make it live.",
	}, nil
}

func (h *handlers) diffVersions(c *connector.Ctx) (any, error) {
	from := c.InputInt("from")
	to := c.InputInt("to")
	if from <= 0 || to <= 0 {
		return nil, fmt.Errorf("from and to version_ids are required")
	}
	diff, err := h.ops.DiffVersions(c.Input("id"), uint(from), uint(to))
	if err != nil {
		return nil, err
	}
	return diff, nil
}

func (h *handlers) execNode(c *connector.Ctx) (any, error) {
	var node wf.Node
	if err := parseJSON(c.Input("node"), &node); err != nil {
		return nil, fmt.Errorf("invalid node JSON: %w", err)
	}
	body := wfmcp.ExecNodeInput{
		Node:     node,
		ParentID: c.Input("parent_id"),
	}
	if raw := c.Input("input"); strings.TrimSpace(raw) != "" {
		if err := parseJSON(raw, &body.Input); err != nil {
			return nil, fmt.Errorf("invalid input JSON: %w", err)
		}
	}
	if raw := c.Input("event"); strings.TrimSpace(raw) != "" {
		if err := parseJSON(raw, &body.Event); err != nil {
			return nil, fmt.Errorf("invalid event JSON: %w", err)
		}
	}
	if raw := c.Input("node_outputs"); strings.TrimSpace(raw) != "" {
		if err := parseJSON(raw, &body.NodeOutputs); err != nil {
			return nil, fmt.Errorf("invalid node_outputs JSON: %w", err)
		}
	}
	return h.ops.ExecNode(ctxFrom(c), c.Input("id"), body)
}

// ── Env ────────────────────────────────────────────────────────────────

func (h *handlers) envGet(c *connector.Ctx) (any, error) {
	return h.ops.EnvGet(c.Input("id"))
}

func (h *handlers) envSet(c *connector.Ctx) (any, error) {
	var values map[string]string
	if err := parseJSON(c.Input("values"), &values); err != nil {
		return nil, fmt.Errorf("values: %w", err)
	}
	if err := h.ops.EnvSet(c.Input("id"), values); err != nil {
		return nil, err
	}
	return ok("env values updated"), nil
}

func (h *handlers) envDelete(c *connector.Ctx) (any, error) {
	raw := c.Input("keys")
	var keys []string
	for _, k := range strings.Split(raw, ",") {
		k = strings.TrimSpace(k)
		if k != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("keys: at least one key required")
	}
	if err := h.ops.EnvDelete(c.Input("id"), keys); err != nil {
		return nil, err
	}
	return ok(fmt.Sprintf("deleted %d key(s)", len(keys))), nil
}
