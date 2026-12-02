package accessreq

import (
	"context"
	"strings"
	"testing"
)

func TestFillValueComesFromApproverOnly(t *testing.T) {
	e := newEnv(t)
	a := act("c-apps", "update_setting", map[string]any{"name": "token", "value": "agent-guess"})
	a.Fill = []string{"value"}
	v := e.create(t, a)
	it := v.Items[0]
	if len(it.Fill) != 1 || it.Fill[0] != "value" {
		t.Fatalf("fill = %v", it.Fill)
	}
	if strings.Contains(it.ParamsJSON, "agent-guess") {
		t.Fatalf("agent-supplied fill value kept: %s", it.ParamsJSON)
	}
	for _, m := range it.Modes {
		if m != ModeOnce {
			t.Fatalf("modes = %v, want once only", it.Modes)
		}
	}

	// Approving without the value is refused and nothing runs.
	_, res, err := e.svc.Decide(context.Background(), v.ID, "owner-a", []Decision{{ItemID: it.ID, Mode: ModeOnce}})
	if err != nil || len(res) != 1 || res[0].OK || res[0].Code != ReasonNeedsValues {
		t.Fatalf("decide without values: %v %+v", err, res)
	}
	if len(e.cat.runs) != 0 {
		t.Fatalf("ran without values: %+v", e.cat.runs)
	}

	// With the value it runs with it, and the value is not stored.
	out, res, err := e.svc.Decide(context.Background(), v.ID, "owner-a", []Decision{{ItemID: it.ID, Mode: ModeOnce, Values: map[string]string{"value": " s3cret-typed ", "other": "ignored"}}})
	if err != nil || !res[0].OK {
		t.Fatalf("decide with values: %v %+v", err, res)
	}
	if len(e.cat.runs) != 1 || e.cat.runs[0].params["value"] != "s3cret-typed" || e.cat.runs[0].params["name"] != "token" {
		t.Fatalf("runs = %+v", e.cat.runs)
	}
	if _, has := e.cat.runs[0].params["other"]; has {
		t.Fatal("a value outside fill reached the action")
	}
	if strings.Contains(out.Items[0].ParamsJSON, "s3cret") {
		t.Fatalf("typed value stored: %s", out.Items[0].ParamsJSON)
	}
	if _, left := e.svc.filled.Load(it.ID); left {
		t.Fatal("typed value kept in memory after the run")
	}
}

func TestFillRejectsBadNames(t *testing.T) {
	for _, bad := range [][]string{{"a b"}, {"x,y"}, {"a", "b", "c", "d", "e", "f"}} {
		if _, err := cleanFill(bad); err == nil {
			t.Errorf("cleanFill(%v): want error", bad)
		}
	}
	got, err := cleanFill([]string{" token ", "token", ""})
	if err != nil || len(got) != 1 || got[0] != "token" {
		t.Fatalf("cleanFill dedupe = %v %v", got, err)
	}
}
