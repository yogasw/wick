package team

import (
	"reflect"
	"testing"
)

func TestMergeGrants(t *testing.T) {
	base := []ConnectorGrant{
		{ConnectorID: "c-a", Level: LevelAll},
		{ConnectorID: "c-b", Level: LevelPick, Ops: []string{"read_x"}, Accounts: []string{"acct-1"}, Lend: true},
		{ConnectorID: "c-c", Level: LevelRead},
	}
	add := []ConnectorGrant{
		{ConnectorID: "c-b", Level: LevelPick, Ops: []string{"search_y", "read_x"}, Accounts: []string{"acct-1"}},
		{ConnectorID: "c-c", Level: LevelOff},
		{ConnectorID: "c-d", Level: LevelRead},
	}
	got := MergeGrants(base, add)
	if len(got) != 4 {
		t.Fatalf("len = %d: %+v", len(got), got)
	}
	if got[0].ConnectorID != "c-a" || got[0].Level != LevelAll {
		t.Errorf("untouched row changed: %+v", got[0])
	}
	b := got[1]
	if !reflect.DeepEqual(b.Ops, []string{"read_x", "search_y"}) || !reflect.DeepEqual(b.Accounts, []string{"acct-1"}) || !b.Lend {
		t.Errorf("pick merge = %+v", b)
	}
	if got[2].Level != LevelOff {
		t.Errorf("non-pick row must be replaced: %+v", got[2])
	}
	if got[3].ConnectorID != "c-d" {
		t.Errorf("new row not appended: %+v", got[3])
	}
	if len(base[1].Ops) != 1 {
		t.Error("base must not be mutated")
	}
}

func TestMergeGrantsAllAccountsWins(t *testing.T) {
	base := []ConnectorGrant{{ConnectorID: "c-b", Level: LevelPick, Ops: []string{"x"}, Accounts: []string{}}}
	add := []ConnectorGrant{{ConnectorID: "c-b", Level: LevelPick, Ops: []string{"y"}, Accounts: []string{"acct-1"}}}
	got := MergeGrants(base, add)
	if len(got[0].Accounts) != 0 {
		t.Errorf("empty accounts (every account) must win: %+v", got[0])
	}
}
