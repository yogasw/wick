package logicalmerge

import (
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const ws = "test-workspace"

func makeEv(t *testing.T, k Key, actor string, seq uint64, deleted bool, blob string, parents ...string) Event {
	t.Helper()
	sort.Strings(parents)
	r := Revision{Workspace: ws, Key: k, Actor: actor, Seq: seq, Epoch: 1, Deleted: deleted, BlobSHA: blob, Parents: parents}
	id, err := RevisionID(r)
	if err != nil {
		t.Fatal(err)
	}
	return Event{ID: id, Revision: r}
}
func allow(Event) bool { return true }
func run(t *testing.T, s State, in ...Event) Result {
	t.Helper()
	r, err := Merge(s, in, allow)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func empty(t *testing.T) State {
	t.Helper()
	s, e := New(ws)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func sha(c string) string { return strings.Repeat(c, 64) }

func TestTwoExistingNodesUnionAndConvergence(t *testing.T) {
	k := Key{Dataset: "connector", ID: "kilo-connector"}
	m := Key{Dataset: "connector", ID: "termux-connector"}
	settings := Key{Dataset: "shared-setting", ID: "display-theme"}
	a := makeEv(t, k, "kilo", 1, false, sha("a"))
	b := makeEv(t, m, "termux", 1, false, sha("b"))
	c := makeEv(t, settings, "kilo", 1, false, sha("c"))
	d := makeEv(t, settings, "termux", 1, false, sha("d"))
	left := run(t, empty(t), a, c)
	right := run(t, empty(t), b, d)
	lr := run(t, left.State, right.State.Events()...)
	rl := run(t, right.State, left.State.Events()...)
	if !reflect.DeepEqual(lr.Records, rl.Records) || len(lr.Records) != 3 || lr.Records[0].Conflict || lr.Records[1].Conflict || !lr.Records[2].Conflict {
		t.Fatalf("not a deterministic union: %+v %+v", lr.Records, rl.Records)
	}
	if got := run(t, lr.State, b, a, c, d); !reflect.DeepEqual(got.Records, lr.Records) {
		t.Fatal("replay changed state")
	}
	// Conflict is explicitly resolved from the exact siblings; both nodes
	// converge regardless of delivery order, then a later delete propagates.
	heads := lr.Records[2].Heads
	expected := []string{heads[0].ID, heads[1].ID}
	e, err := Resolve(lr.State, settings, "kilo", 1, expected, false, sha("e"))
	if err != nil {
		t.Fatal(err)
	}
	newer := makeEv(t, settings, "kilo", 3, true, "", e.ID)
	ldone := run(t, lr.State, newer, e)
	rdone := run(t, rl.State, e, newer)
	if !reflect.DeepEqual(ldone.Records, rdone.Records) || len(ldone.Records[2].Heads) != 1 || !ldone.Records[2].Heads[0].Revision.Deleted || ldone.Records[2].Conflict {
		t.Fatal("delete failed to converge")
	}
	replay := run(t, empty(t), ldone.State.Events()...)
	if !reflect.DeepEqual(replay.Records, ldone.Records) {
		t.Fatal("durable ledger replay differs")
	}
}
func TestConcurrentDeleteAndEditPreservesBoth(t *testing.T) {
	k := Key{Dataset: "connector-account", ID: "portable-credential-lineage"}
	a := makeEv(t, k, "kilo", 1, false, sha("a"))
	b := makeEv(t, k, "kilo", 2, true, "", a.ID)
	c := makeEv(t, k, "termux", 1, false, sha("c"), a.ID)
	r := run(t, empty(t), c, b, a)
	if len(r.Records) != 1 || !r.Records[0].Conflict || len(r.Records[0].Heads) != 2 {
		t.Fatal("delete/edit lost")
	}
	if _, e := Resolve(r.State, k, "kilo", 1, []string{b.ID}, true, ""); !errors.Is(e, ErrStale) {
		t.Fatal("stale resolution accepted")
	}
	// A third unseen edit concurrent with conflict resolution must not be lost.
	e, err := Resolve(r.State, k, "kilo", 1, []string{r.Records[0].Heads[0].ID, r.Records[0].Heads[1].ID}, true, "")
	if err != nil {
		t.Fatal(err)
	}
	d := makeEv(t, k, "termux", 2, false, sha("d"), c.ID)
	end := run(t, r.State, e, d)
	if !end.Records[0].Conflict || len(end.Records[0].Heads) != 2 {
		t.Fatal("unseen edit lost")
	}
}
func TestRejectInvalidCausalAndUnauthorizedBatchAtomically(t *testing.T) {
	k := Key{Dataset: "connector", ID: "same-id"}
	a := makeEv(t, k, "kilo", 1, false, sha("a"))
	r := run(t, empty(t), a)
	valid := makeEv(t, k, "kilo", 2, false, sha("b"), a.ID)
	wrongActorFork := makeEv(t, k, "kilo", 2, false, sha("c"), a.ID)
	missing := makeEv(t, k, "termux", 1, false, sha("f"), sha("0"))
	skip := makeEv(t, k, "kilo", 3, false, sha("f"), a.ID)
	noAncestor := makeEv(t, k, "kilo", 2, false, sha("f"))
	other := makeEv(t, Key{Dataset: "connector", ID: "different-id"}, "termux", 1, false, sha("f"), a.ID)
	tampered := valid
	tampered.Revision.BlobSHA = sha("c")
	tests := []struct {
		name string
		in   []Event
		v    Verify
		want error
	}{{"fork", []Event{valid, wrongActorFork}, allow, ErrFork}, {"missing", []Event{valid, missing}, allow, ErrParent}, {"skip", []Event{skip}, allow, ErrParent}, {"own missing ancestry", []Event{noAncestor}, allow, ErrFork}, {"wrong record parent", []Event{other}, allow, ErrParent}, {"tamper", []Event{tampered}, allow, ErrInvalid}, {"revoked", []Event{valid}, func(Event) bool { return false }, ErrDenied}, {"no verifier", []Event{valid}, nil, ErrDenied}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Merge(r.State, tc.in, tc.v); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if len(r.State.Events()) != 1 {
				t.Fatal("invalid batch mutated state")
			}
		})
	}
	for _, dataset := range []string{"users", "wick_pq_binding", "configs", "device-identity", "file-path", "connector_runs"} {
		v := a.Revision
		v.Key.Dataset = dataset
		if _, err := RevisionID(v); !errors.Is(err, ErrInvalid) {
			t.Fatal("unsafe dataset accepted")
		}
	}
}
func TestStateCannotBeMutatedViaReturnedEventsOrVerifier(t *testing.T) {
	k := Key{Dataset: "connector", ID: "example"}
	a := makeEv(t, k, "kilo", 1, false, sha("a"))
	b := makeEv(t, k, "kilo", 2, false, sha("b"), a.ID)
	r, err := Merge(empty(t), []Event{a, b}, func(e Event) bool {
		if len(e.Revision.Parents) > 0 {
			e.Revision.Parents[0] = sha("d")
		}
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Records[0].Heads[0].Revision.Parents[0] = sha("d")
	b.Revision.Parents[0] = sha("e")
	if replay := run(t, empty(t), r.State.Events()...); replay.Records[0].Heads[0].Revision.Parents[0] != a.ID {
		t.Fatal("mutable state")
	}
}
