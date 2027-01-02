package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/accesstoken"
	"github.com/yogasw/wick/internal/entity"
)

func testChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestRealtimeOwnershipReplayAndLimits(t *testing.T) {
	h := NewHandler(nil).WithAppURL(func() string { return "https://wick.test" })
	rt := h.EnableRealtime(nil, func() bool { return true }, nil)
	b := binding{"u", "pat", "t1"}
	now := time.Now()
	rt.now = func() time.Time { return now }
	verifier := randomHandle()
	open := func() (string, string) {
		out, err := rt.issue(b, testChallenge(verifier))
		if err != nil {
			t.Fatal(err)
		}
		return out["session"].(string), out["ticket"].(string)
	}
	sid, ticket := open()
	if _, err := rt.inspect(binding{"u", "pat", "t2"}, sid, true); err == nil {
		t.Fatal("other credential revoked lease")
	}
	if rt.claim(sid, ticket, randomHandle()) != "" {
		t.Fatal("ticket alone granted access")
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if rt.claim(sid, ticket, verifier) != "" {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("got %d claims", wins.Load())
	}
	for range 3 {
		open()
	}
	if _, err := rt.issue(b, testChallenge(verifier)); err == nil {
		t.Fatal("session cap ignored")
	}
	now = now.Add(idleLife)
	if _, err := rt.inspect(b, sid, false); err == nil {
		t.Fatal("idle session survived")
	}
	sid, ticket = open()
	now = now.Add(ticketLife)
	if rt.claim(sid, ticket, verifier) != "" {
		t.Fatal("expired ticket accepted")
	}
	sid, _ = open()
	if _, err := rt.inspect(b, sid, true); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.inspect(b, sid, false); err == nil {
		t.Fatal("closed ticket survived")
	}
}

func TestRealtimeOriginalCredential(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	if err := db.Create(&entity.User{ID: "u", Name: "Owner", Email: "rt@example.test"}).Error; err != nil {
		t.Fatal(err)
	}
	tokens := accesstoken.NewServiceFromDB(db)
	issued, err := tokens.Issue(ctx, "u", "client")
	if err != nil {
		t.Fatal(err)
	}
	auth := NewAuthMiddleware(tokens, approvedUsers{}, nil, "")
	h := NewHandler(nil).WithAppURL(func() string { return "https://wick.test" })
	enabled := true
	rt := h.EnableRealtime(auth, func() bool { return enabled }, nil)
	verifier := randomHandle()
	open := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wick_realtime","arguments":{"action":"open","challenge":"%s"}}}`, testChallenge(verifier))
	direct := func() string {
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(open))
		req.Header.Set("Authorization", "Bearer "+issued.Token)
		w := httptest.NewRecorder()
		auth.Wrap(h).ServeHTTP(w, req)
		return w.Body.String()
	}
	enabled = false
	if !strings.Contains(direct(), `"isError":true`) {
		t.Fatal("service not installed")
	}
	enabled = true
	var response struct {
		Result struct{ Content []struct{ Text string } }
	}
	raw := direct()
	if strings.Contains(raw, issued.Token) || strings.Contains(raw, issued.Row.ID) || json.Unmarshal([]byte(raw), &response) != nil || len(response.Result.Content) != 1 {
		t.Fatal("invalid ticket response")
	}
	var info struct{ Session, Ticket string }
	if json.Unmarshal([]byte(response.Result.Content[0].Text), &info) != nil || info.Ticket == "" {
		t.Fatal("missing ticket")
	}
	handle := ""
	callback := func(action, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/x/-/api/realtime", strings.NewReader(body))
		req.Header.Set("Realtime-Session", info.Session)
		req.Header.Set("Realtime-Handle", handle)
		req.Header.Set("Realtime-Action", action)
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, req)
		return w
	}
	proof := fmt.Sprintf(`{"ticket":"%s","verifier":"%s"}`, info.Ticket, verifier)
	claim := callback("claim", proof)
	handle = claim.Header().Get("Realtime-Handle")
	if handle == "" || claim.Code != 204 {
		t.Fatal("failed claim")
	}
	if callback("claim", proof).Code != 401 {
		t.Fatal("replay")
	}
	if w := callback("forward", open); !strings.Contains(w.Body.String(), `"isError":true`) {
		t.Fatal("socket minted another ticket")
	}
	me := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"wick_me","arguments":{}}}`
	if w := callback("forward", me); !strings.Contains(w.Body.String(), `\"user_id\":\"u\"`) {
		t.Fatalf("wrong identity %s", w.Body.String())
	}
	if err := tokens.Revoke(ctx, issued.Row.ID, "u"); err != nil {
		t.Fatal(err)
	}
	if callback("forward", me).Code != 401 || len(rt.leases) != 0 {
		t.Fatal("revoked access survived")
	}
}

type realtimeUserResolver struct {
	approvedUsers
	user entity.User
}

func (r realtimeUserResolver) GetUserByID(context.Context, string) (*entity.User, error) {
	return &r.user, nil
}

func TestRealtimeUserContext(t *testing.T) {
	for _, tc := range []struct {
		user entity.User
		want string
	}{
		{entity.User{ID: "owner", Approved: true}, ""},
		{entity.User{ID: "owner"}, "insufficient_scope"},
		{entity.User{ID: "other", Approved: true}, "invalid_token"},
	} {
		auth := NewAuthMiddleware(nil, realtimeUserResolver{user: tc.user}, nil, "")
		ctx, rejection := auth.userContext(t.Context(), "owner")
		if rejection != tc.want {
			t.Fatalf("got %q, want %q", rejection, tc.want)
		}
		if ctx.Value(bindingKey{}) != nil {
			t.Fatal("loading a user must not grant ticket issuance")
		}
	}
}
