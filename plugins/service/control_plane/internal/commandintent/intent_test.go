package commandintent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

type fixture struct {
	key    *ecdsa.PrivateKey
	cfg    Config
	at     time.Time
	action Action
	path   string
	ctx    context.Context
}

func fresh(t *testing.T) fixture {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1_765_000_000, 0)
	cfg := Config{Owner: Owner{Account: "owner-account", Subject: "owner-subject"}, Workspace: "lab",
		Origin: "https://approval.example.test", RPID: "approval.example.test",
		CredentialID: []byte("synthetic-credential-id"), UserHandle: []byte("fixture-user-handle"), PublicKey: &key.PublicKey}
	return fixture{key: key, cfg: cfg, at: at, path: filepath.Join(t.TempDir(), "authority.sqlite"), ctx: context.Background(),
		action: Action{Workspace: "lab", Node: "node-a", ID: "220577ed-d239-4f6e-b3ac-6e6a7aae10c2",
			Kind: "connector.configure", Connector: "synthetic", Revision: "rev1", Order: 12,
			IssuedAt: at.UnixMilli(), ExpiresAt: at.Add(120 * time.Second).UnixMilli()}}
}

func (f *fixture) open(t *testing.T) (*Authority, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite", f.path+"?_pragma=synchronous(FULL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	a, err := Open(f.ctx, db, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	a.now = func() time.Time { return f.at }
	return a, db
}

func (f *fixture) issue(t *testing.T, a *Authority, action Action) Challenge {
	t.Helper()
	c, err := a.Issue(f.ctx, f.cfg.Owner, action)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fixture) proof(t *testing.T, challenge Challenge, count uint32) Assertion {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"type": "webauthn.get", "origin": f.cfg.Origin, "challenge": challenge.Value, "crossOrigin": false})
	auth := make([]byte, authDataSize)
	h := sha256.Sum256([]byte(f.cfg.RPID))
	copy(auth, h[:])
	auth[32] = requiredFlags
	binary.BigEndian.PutUint32(auth[33:], count)
	p := Assertion{CredentialID: f.cfg.CredentialID, UserHandle: f.cfg.UserHandle, ClientData: data, AuthenticatorData: auth}
	return signFixture(t, f.key, p)
}

func signFixture(t *testing.T, key *ecdsa.PrivateKey, p Assertion) Assertion {
	t.Helper()
	client := sha256.Sum256(p.ClientData)
	wire := append(append([]byte(nil), p.AuthenticatorData...), client[:]...)
	digest := sha256.Sum256(wire)
	signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	p.Signature = signature
	return p
}

func TestClaimPersistsAndScopeCannotChangeAfterIssue(t *testing.T) {
	f := fresh(t)
	a, db := f.open(t)
	c := f.issue(t, a, f.action)
	equivalent := f.issue(t, a, f.action)
	p := f.proof(t, c, 1)
	for _, changed := range []func(*Action){
		func(a *Action) { a.Workspace = "other" }, func(a *Action) { a.Node = "node-b" },
		func(a *Action) { a.ID = "220577ed-d239-4f6e-b3ac-6e6a7aae10c3" },
		func(a *Action) { a.Kind = "connector.add" }, func(a *Action) { a.Connector = "other" },
		func(a *Action) { a.Revision = "rev2" }, func(a *Action) { a.Order++ },
		func(a *Action) { a.IssuedAt++ }, func(a *Action) { a.ExpiresAt-- },
	} {
		copy := f.action
		changed(&copy)
		if _, err := a.Consume(f.ctx, f.cfg.Owner, copy, c.ID, p); !errors.Is(err, ErrDenied) {
			t.Fatalf("changed action was approved: %+v, %v", copy, err)
		}
	}
	for _, owner := range []Owner{{Account: "different", Subject: f.cfg.Owner.Subject}, {Account: f.cfg.Owner.Account, Subject: "different"}} {
		if _, err := a.Consume(f.ctx, owner, f.action, c.ID, p); !errors.Is(err, ErrDenied) {
			t.Fatalf("changed owner was approved: %v", err)
		}
	}
	if _, err := a.Consume(f.ctx, f.cfg.Owner, f.action, equivalent.ID, p); !errors.Is(err, ErrDenied) {
		t.Fatalf("challenge ID substitution: %v", err)
	}
	claim, err := a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, p)
	if err != nil || claim.ID != c.ID || claim.Owner != f.cfg.Owner || len(claim.ActionDigest) != 64 {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	var challengeHash, actionHash []byte
	value, _ := rawURL.DecodeString(c.Value)
	wantChallenge := sha256.Sum256(value)
	if err := db.QueryRow(`SELECT challenge_hash,action_hash FROM wick_cp_intents WHERE id=?`, c.ID).Scan(&challengeHash, &actionHash); err != nil ||
		string(challengeHash) != string(wantChallenge[:]) || hex.EncodeToString(actionHash) != claim.ActionDigest {
		t.Fatal("unexpected durable intent digest", err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	a, _ = f.open(t)
	for _, tc := range []struct {
		c Challenge
		p Assertion
	}{{c, p}, {equivalent, f.proof(t, equivalent, 2)}} {
		if _, err := a.Consume(f.ctx, f.cfg.Owner, f.action, tc.c.ID, tc.p); !errors.Is(err, ErrDenied) {
			t.Fatalf("claim re-used after restart: %v", err)
		}
	}
}

func TestStrictAssertionDeniesWrongRPOriginCredentialAndMalleableInputs(t *testing.T) {
	f := fresh(t)
	a, _ := f.open(t)
	c := f.issue(t, a, f.action)
	for _, tc := range []struct {
		name string
		edit func(*Assertion)
	}{
		{"origin", func(p *Assertion) {
			p.ClientData = []byte(strings.ReplaceAll(string(p.ClientData), f.cfg.Origin, "https://foreign.example.test"))
		}},
		{"rp", func(p *Assertion) { p.AuthenticatorData[0] ^= 0x01 }},
		{"uv", func(p *Assertion) { p.AuthenticatorData[32] = 0x01 }},
		{"up", func(p *Assertion) { p.AuthenticatorData[32] = 0x04 }},
		{"synced", func(p *Assertion) { p.AuthenticatorData[32] |= 0x08 }},
		{"extension", func(p *Assertion) { p.AuthenticatorData[32] |= 0x80 }},
		{"credential", func(p *Assertion) { p.CredentialID = append([]byte("x"), p.CredentialID[1:]...) }},
		{"user-handle", func(p *Assertion) { p.UserHandle = nil }},
		{"wrong-type", func(p *Assertion) {
			p.ClientData = []byte(strings.ReplaceAll(string(p.ClientData), "webauthn.get", "webauthn.create"))
		}},
		{"cross-origin", func(p *Assertion) { p.ClientData = []byte(strings.ReplaceAll(string(p.ClientData), "false", "true")) }},
		{"null-cross-origin", func(p *Assertion) { p.ClientData = []byte(strings.ReplaceAll(string(p.ClientData), "false", "null")) }},
		{"duplicate", func(p *Assertion) {
			p.ClientData = []byte(strings.Replace(string(p.ClientData), "{", "{\"origin\":\"https://foreign.test\",", 1))
		}},
		{"trailing", func(p *Assertion) { p.ClientData = append(p.ClientData, []byte(" {}")...) }},
		{"large", func(p *Assertion) { p.ClientData = append(p.ClientData, []byte(strings.Repeat(" ", maxClientData))...) }},
		{"challenge-padding", func(p *Assertion) {
			p.ClientData = []byte(strings.ReplaceAll(string(p.ClientData), c.Value, c.Value+"="))
		}},
		{"oversized-auth", func(p *Assertion) { p.AuthenticatorData = append(p.AuthenticatorData, 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := f.proof(t, c, 1)
			tc.edit(&p)
			p = signFixture(t, f.key, p) // Deliberately valid crypto over wrong semantics.
			if _, err := a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, p); !errors.Is(err, ErrDenied) {
				t.Fatalf("assertion accepted: %v", err)
			}
		})
	}
	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p := signFixture(t, other, f.proof(t, c, 1))
	if _, err = a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, p); !errors.Is(err, ErrDenied) {
		t.Fatalf("unregistered key: %v", err)
	}
	p = f.proof(t, c, 1)
	p.Signature = append(p.Signature, 0)
	if _, err = a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, p); !errors.Is(err, ErrDenied) {
		t.Fatalf("non-DER signature: %v", err)
	}
	if _, err = a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, f.proof(t, c, 1)); err != nil {
		t.Fatalf("denials burned genuine challenge: %v", err)
	}
}

func TestConcurrentOneUseCounterAndExpiry(t *testing.T) {
	f := fresh(t)
	a, db := f.open(t)
	c := f.issue(t, a, f.action)
	p := f.proof(t, c, 7)
	const participants = 8
	var wg sync.WaitGroup
	errs := make(chan error, participants)
	for range participants {
		wg.Go(func() { _, err := a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, p); errs <- err })
	}
	wg.Wait()
	close(errs)
	wins := 0
	for err := range errs {
		if err == nil {
			wins++
		} else if !errors.Is(err, ErrDenied) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("wanted one successful claim, got %d", wins)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	a, _ = f.open(t)
	next := f.action
	next.ID = "220577ed-d239-4f6e-b3ac-6e6a7aae10c3"
	next.Order++
	c = f.issue(t, a, next)
	for _, count := range []uint32{0, 6, 7} {
		if _, err := a.Consume(f.ctx, f.cfg.Owner, next, c.ID, f.proof(t, c, count)); !errors.Is(err, ErrDenied) {
			t.Fatalf("counter reset/regression accepted: %v", err)
		}
	}
	if _, err := a.Consume(f.ctx, f.cfg.Owner, next, c.ID, f.proof(t, c, 8)); err != nil {
		t.Fatal(err)
	}
	next.ID = "220577ed-d239-4f6e-b3ac-6e6a7aae10c4"
	c = f.issue(t, a, next)
	f.at = time.UnixMilli(c.ExpiresAt)
	if _, err := a.Consume(f.ctx, f.cfg.Owner, next, c.ID, f.proof(t, c, 9)); !errors.Is(err, ErrDenied) {
		t.Fatalf("expired proof accepted: %v", err)
	}
}

func TestAuthorityPinAndDurabilityAndBoundedChallenges(t *testing.T) {
	f := fresh(t)
	a, db := f.open(t)
	moved := f.cfg
	moved.Owner.Subject = "replacement"
	if _, err := Open(f.ctx, db, moved); !errors.Is(err, ErrDenied) {
		t.Fatalf("replacing authority config reused replay store: %v", err)
	}
	mem, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	if _, err = Open(f.ctx, mem, f.cfg); err == nil {
		t.Fatal("in-memory claim state must fail")
	}
	for range maxPending {
		_ = f.issue(t, a, f.action)
	}
	if _, err = a.Issue(f.ctx, f.cfg.Owner, f.action); !errors.Is(err, ErrDenied) {
		t.Fatalf("unbounded challenges: %v", err)
	}
	f.at = f.at.Add(challengeTTL)
	// A fresh challenge after pruning succeeds. This fixture's authenticator
	// advertises an unsupported/zero counter; the one-use fences still apply.
	c := f.issue(t, a, f.action)
	if _, err = a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, f.proof(t, c, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, f.proof(t, c, 0)); !errors.Is(err, ErrDenied) {
		t.Fatalf("zero-counter replay: %v", err)
	}
}

func TestConsumedIntentStaysSpentAfterChallengeExpiry(t *testing.T) {
	f := fresh(t)
	a, db := f.open(t)
	c := f.issue(t, a, f.action)
	if _, err := a.Consume(f.ctx, f.cfg.Owner, f.action, c.ID, f.proof(t, c, 1)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	f.at = f.at.Add(challengeTTL + time.Second)
	if f.at.UnixMilli() >= f.action.ExpiresAt {
		t.Fatal("test did not isolate command lifetime from challenge lifetime")
	}
	a, _ = f.open(t)
	if _, err := a.Issue(f.ctx, f.cfg.Owner, f.action); !errors.Is(err, ErrDenied) {
		t.Fatalf("same signed action could be approved again after short TTL: %v", err)
	}
	next := f.action
	next.ID = "220577ed-d239-4f6e-b3ac-6e6a7aae10c3"
	next.Order++
	f.issue(t, a, next)
	f.at = f.at.Add(-time.Second)
	next.ID = "220577ed-d239-4f6e-b3ac-6e6a7aae10c4"
	next.Order++
	if _, err := a.Issue(f.ctx, f.cfg.Owner, next); !errors.Is(err, ErrDenied) {
		t.Fatalf("accepted clock rollback: %v", err)
	}
}
