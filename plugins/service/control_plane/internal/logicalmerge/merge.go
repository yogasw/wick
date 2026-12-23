// Package logicalmerge plans a causal, non-destructive logical replica merge.
// It handles authenticated opaque record revisions, never SQL rows or secrets.
// Storage, signature verification, source capture and applying a plan are
// intentionally external trust boundaries. This is not an enabled sync runtime.
package logicalmerge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
)

var (
	ErrInvalid = errors.New("invalid logical revision")
	ErrDenied  = errors.New("logical revision not authorized")
	ErrParent  = errors.New("missing or invalid causal parent")
	ErrFork    = errors.New("actor revision fork")
	ErrLimit   = errors.New("logical merge budget exceeded")
	ErrStale   = errors.New("conflict heads changed")
)

const maxEvents = 4096
const maxParents = 64

// Key is a stable workspace-scoped ID assigned by a reviewed dataset adapter.
// IDs must not be inferred from local SQL primary keys or display names.
type Key struct {
	Dataset string `json:"dataset"`
	ID      string `json:"id"`
}

// Revision is an immutable signed-message body. BlobSHA identifies one
// canonical encrypted content object shared by authorized replicas. A delete
// has no blob. Each recipient gets a separately authorized key envelope;
// recipient-specific ciphertext must not change the common revision ID.
// An import adapter must verify this exact blob, grant and recipient envelope.
// Actor is an enrolled device identity; Seq is per (record, actor), persisted
// with the local change. Parents are exact earlier revision IDs, sorted.
type Revision struct {
	Workspace string   `json:"workspace"`
	Key       Key      `json:"key"`
	Actor     string   `json:"actor"`
	Seq       uint64   `json:"seq"`
	Epoch     uint64   `json:"epoch"`
	Parents   []string `json:"parents"`
	Deleted   bool     `json:"deleted"`
	BlobSHA   string   `json:"blob_sha"`
}

type Event struct {
	ID       string
	Revision Revision
}

// Verify must authenticate the exact event digest, sender, workspace, current
// policy/epoch, and dataset/record authority. It must reject unauthorized
// permission expansion, device-local data and revoked credentials. A no-op
// callback is suitable only for synthetic tests.
type Verify func(Event) bool

type State struct {
	workspace string
	events    map[string]Event
}

type Record struct {
	Key      Key
	Heads    []Event
	Conflict bool
}

type Result struct {
	State   State
	Records []Record
}

func validID(s string) bool {
	if len(s) < 1 || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}
func digest(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
func keyValid(k Key) bool {
	switch k.Dataset {
	case "connector", "connector-account", "connector-setting", "shared-setting":
		return validID(k.ID)
	default:
		return false
	}
}
func RevisionID(r Revision) (string, error) {
	if !validID(r.Workspace) || !keyValid(r.Key) || !validID(r.Actor) || r.Seq == 0 || r.Epoch == 0 || len(r.Parents) > maxParents || (r.Deleted && r.BlobSHA != "") || (!r.Deleted && !digest(r.BlobSHA)) {
		return "", ErrInvalid
	}
	for i, p := range r.Parents {
		if !digest(p) || (i > 0 && r.Parents[i-1] >= p) {
			return "", ErrInvalid
		}
	}
	// Normalize empty parent lists to prevent multiple IDs for the same event.
	if len(r.Parents) == 0 {
		r.Parents = nil
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return "", ErrInvalid
	}
	d := sha256.Sum256(append([]byte("wick/logical-revision/v1\x00"), raw...))
	return hex.EncodeToString(d[:]), nil
}
func New(workspace string) (State, error) {
	if !validID(workspace) {
		return State{}, ErrInvalid
	}
	return State{workspace: workspace, events: map[string]Event{}}, nil
}
func copyEvent(e Event) Event {
	e.Revision.Parents = append([]string(nil), e.Revision.Parents...)
	return e
}

// Events returns the immutable event history, suitable for an authenticated
// durable ledger. No pruning of tombstones or ancestry is implemented.
func (s State) Events() []Event {
	out := make([]Event, 0, len(s.events))
	for _, e := range s.events {
		out = append(out, copyEvent(e))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

type actorKey struct {
	key   Key
	actor string
	seq   uint64
}

// Merge verifies every newly supplied revision (even replay), accepts batches
// in any order and commits nothing on an error. Reconstructing State after
// restart requires replaying the full authenticated ledger into New.
func Merge(s State, incoming []Event, verify Verify) (Result, error) {
	if s.events == nil || verify == nil || !validID(s.workspace) {
		return Result{}, ErrDenied
	}
	if len(incoming) > maxEvents || len(s.events) > maxEvents {
		return Result{}, ErrLimit
	}
	all := make(map[string]Event, len(s.events)+len(incoming))
	byActor := make(map[actorKey]string)
	for id, e := range s.events {
		all[id] = copyEvent(e)
		r := e.Revision
		byActor[actorKey{r.Key, r.Actor, r.Seq}] = id
	}
	pending := map[string]Event{}
	for _, e := range incoming {
		r := e.Revision
		id, err := RevisionID(r)
		if err != nil || id != e.ID || r.Workspace != s.workspace {
			return Result{}, ErrInvalid
		}
		// Pass a separate copy so callback cannot mutate the accepted event.
		if !verify(copyEvent(e)) {
			return Result{}, ErrDenied
		}
		if _, ok := all[id]; ok {
			continue
		}
		if _, ok := pending[id]; ok {
			continue
		}
		ak := actorKey{r.Key, r.Actor, r.Seq}
		if prev, ok := byActor[ak]; ok && prev != id {
			return Result{}, ErrFork
		}
		byActor[ak] = id
		pending[id] = copyEvent(e)
	}
	if len(all)+len(pending) > maxEvents {
		return Result{}, ErrLimit
	}
	// Every event depends on the immediately previous actor revision, through
	// causal parent ancestry. This prevents a signed actor from skipping or
	// forking its own history. All parents must be from the same stable record.
	for len(pending) > 0 {
		progressed := false
		for id, e := range pending {
			r := e.Revision
			ready := true
			for _, p := range r.Parents {
				if pe, ok := all[p]; !ok {
					ready = false
					break
				} else if pe.Revision.Key != r.Key || pe.Revision.Epoch > r.Epoch {
					return Result{}, ErrParent
				}
			}
			if !ready {
				continue
			}
			if r.Seq > 1 {
				prev, ok := byActor[actorKey{r.Key, r.Actor, r.Seq - 1}]
				if !ok {
					return Result{}, ErrParent
				}
				if _, ok = all[prev]; !ok {
					continue
				}
				if !ancestor(all, r.Parents, prev) {
					return Result{}, ErrFork
				}
			}
			// Do not accept a revision lower than or equal to an own ancestor's seq.
			if r.Seq == 1 {
				for _, p := range r.Parents {
					if containsActor(all, []string{p}, r.Actor) {
						return Result{}, ErrFork
					}
				}
			}
			all[id] = e
			delete(pending, id)
			progressed = true
		}
		if !progressed {
			return Result{}, ErrParent
		}
	}
	next := State{workspace: s.workspace, events: all}
	return Result{State: next, Records: records(next)}, nil
}
func traverse(all map[string]Event, roots []string, match func(Event) bool) bool {
	todo := append([]string(nil), roots...)
	seen := map[string]bool{}
	for len(todo) > 0 {
		id := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[id] {
			continue
		}
		seen[id] = true
		e, ok := all[id]
		if !ok {
			continue
		}
		if match(e) {
			return true
		}
		todo = append(todo, e.Revision.Parents...)
	}
	return false
}
func ancestor(all map[string]Event, roots []string, id string) bool {
	return traverse(all, roots, func(e Event) bool { return e.ID == id })
}
func containsActor(all map[string]Event, roots []string, actor string) bool {
	return traverse(all, roots, func(e Event) bool { return e.Revision.Actor == actor })
}
func records(s State) []Record {
	hidden := map[string]bool{}
	for _, e := range s.events {
		for _, p := range e.Revision.Parents {
			hidden[p] = true
		}
	}
	keys := map[Key][]Event{}
	for id, e := range s.events {
		if !hidden[id] {
			keys[e.Revision.Key] = append(keys[e.Revision.Key], copyEvent(e))
		}
	}
	out := make([]Record, 0, len(keys))
	for k, heads := range keys {
		sort.Slice(heads, func(i, j int) bool { return heads[i].ID < heads[j].ID })
		out = append(out, Record{Key: k, Heads: heads, Conflict: len(heads) > 1})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key.Dataset != out[j].Key.Dataset {
			return out[i].Key.Dataset < out[j].Key.Dataset
		}
		return out[i].Key.ID < out[j].Key.ID
	})
	return out
}

// Resolve prepares a new revision only against the exact currently known
// siblings. The caller must sign it, authenticate authorization and append
// it transactionally with a compare-and-set on the same heads. A resolution
// arriving from another replica may still conflict with an unseen edit.
func Resolve(s State, key Key, actor string, epoch uint64, expected []string, deleted bool, blobSHA string) (Event, error) {
	var heads []string
	for _, rec := range records(s) {
		if rec.Key == key {
			for _, e := range rec.Heads {
				heads = append(heads, e.ID)
			}
			break
		}
	}
	if len(heads) < 2 || len(heads) != len(expected) {
		return Event{}, ErrStale
	}
	for i := range heads {
		if heads[i] != expected[i] {
			return Event{}, ErrStale
		}
	}
	var seq uint64
	for _, e := range s.events {
		r := e.Revision
		if r.Key == key && r.Actor == actor && r.Seq > seq {
			seq = r.Seq
		}
	}
	if seq == ^uint64(0) {
		return Event{}, ErrLimit
	}
	r := Revision{Workspace: s.workspace, Key: key, Actor: actor, Seq: seq + 1, Epoch: epoch, Parents: heads, Deleted: deleted, BlobSHA: blobSHA}
	id, err := RevisionID(r)
	return Event{ID: id, Revision: r}, err
}
