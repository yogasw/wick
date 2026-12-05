package skinsweb

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/pkg/skins"
	"github.com/yogasw/wick/internal/skinstate"
)

func stateSetup(t *testing.T) *http.ServeMux {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&entity.SkinState{}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	(&Handler{Store: skins.NewStore(t.TempDir(), nil), State: skinstate.NewStore(db)}).Register(mux)
	return mux
}

type stateResp struct {
	Rev  int64          `json:"rev"`
	Data map[string]any `json:"data"`
}

func decodeState(t *testing.T, body string) stateResp {
	t.Helper()
	var r stateResp
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return r
}

func TestStateGetPutAndConflict(t *testing.T) {
	mux := stateSetup(t)
	const url = "/api/skins/state/office"

	if rec := do(mux, nil, "GET", url, ""); rec.Code != 401 {
		t.Fatalf("guest GET: %d", rec.Code)
	}
	if rec := do(mux, nil, "PUT", url, `{"data":{}}`); rec.Code != 401 {
		t.Fatalf("guest PUT: %d", rec.Code)
	}
	rec := do(mux, alice, "GET", url, "")
	if r := decodeState(t, rec.Body.String()); rec.Code != 200 || r.Rev != 0 || r.Data == nil || len(r.Data) != 0 {
		t.Fatalf("empty GET: %d %s", rec.Code, rec.Body)
	}

	rec = do(mux, alice, "PUT", url, `{"baseRev":0,"data":{"windows":[1,2]},"client":"tab-a"}`)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"rev":1}` {
		t.Fatalf("first PUT: %d %s", rec.Code, rec.Body)
	}
	rec = do(mux, alice, "PUT", url, `{"baseRev":1,"data":{"windows":[3]}}`)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"rev":2}` {
		t.Fatalf("second PUT: %d %s", rec.Code, rec.Body)
	}
	// Stale base: 409 with the stored state, nothing overwritten.
	rec = do(mux, alice, "PUT", url, `{"baseRev":1,"data":{"windows":[99]}}`)
	r := decodeState(t, rec.Body.String())
	if rec.Code != 409 || r.Rev != 2 || r.Data["windows"] == nil {
		t.Fatalf("stale PUT: %d %s", rec.Code, rec.Body)
	}
	rec = do(mux, alice, "GET", url, "")
	if got := decodeState(t, rec.Body.String()); got.Rev != 2 || len(got.Data["windows"].([]any)) != 1 {
		t.Fatalf("GET after conflict: %s", rec.Body)
	}
	// No baseRev overwrites.
	if rec := do(mux, alice, "PUT", url, `{"data":{"windows":[]}}`); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"rev":3}` {
		t.Fatalf("unconditional PUT: %d %s", rec.Code, rec.Body)
	}
}

func TestStateIsPerUser(t *testing.T) {
	mux := stateSetup(t)
	const url = "/api/skins/state/office"
	do(mux, alice, "PUT", url, `{"data":{"secret":"a"}}`)
	rec := do(mux, bob, "GET", url, "")
	if r := decodeState(t, rec.Body.String()); r.Rev != 0 || len(r.Data) != 0 || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("bob reads alice's state: %s", rec.Body)
	}
	if rec := do(mux, bob, "PUT", url, `{"baseRev":0,"data":{"secret":"b"}}`); rec.Code != 200 {
		t.Fatalf("bob's own first write: %d %s", rec.Code, rec.Body)
	}
	rec = do(mux, alice, "GET", url, "")
	if r := decodeState(t, rec.Body.String()); r.Data["secret"] != "a" {
		t.Fatalf("alice overwritten: %s", rec.Body)
	}
}

func TestStateValidation(t *testing.T) {
	mux := stateSetup(t)
	const url = "/api/skins/state/office"
	for name, body := range map[string]string{
		"array":    `{"data":[1]}`,
		"string":   `{"data":"x"}`,
		"null":     `{"data":null}`,
		"missing":  `{}`,
		"not json": `nope`,
		"negative": `{"baseRev":-1,"data":{}}`,
	} {
		if rec := do(mux, alice, "PUT", url, body); rec.Code != 400 {
			t.Errorf("%s: got %d %s, want 400", name, rec.Code, rec.Body)
		}
	}
	for _, key := range []string{"Bad", "-x", "a_b", strings.Repeat("a", 41)} {
		if rec := do(mux, alice, "GET", "/api/skins/state/"+key, ""); rec.Code != 400 {
			t.Errorf("key %q: got %d, want 400", key, rec.Code)
		}
	}
	// A form post must not be able to write.
	req := httptest.NewRequest("PUT", url, strings.NewReader(`{"data":{}}`))
	req.Header.Set("Content-Type", "text/plain")
	req = req.WithContext(login.WithUser(context.Background(), alice, nil))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 415 {
		t.Errorf("text/plain: got %d, want 415", rec.Code)
	}
}

func TestStateSizeLimit(t *testing.T) {
	mux := stateSetup(t)
	const url = "/api/skins/state/office"
	over := `{"data":{"blob":"` + strings.Repeat("x", MaxStateBody) + `"}}`
	if rec := do(mux, alice, "PUT", url, over); rec.Code != 413 {
		t.Fatalf("oversize: got %d, want 413", rec.Code)
	}
	if rec := do(mux, alice, "GET", url, ""); decodeState(t, rec.Body.String()).Rev != 0 {
		t.Fatal("oversize write was stored")
	}
	under := `{"data":{"blob":"` + strings.Repeat("x", MaxStateBody-1024) + `"}}`
	if rec := do(mux, alice, "PUT", url, under); rec.Code != 200 {
		t.Fatalf("just under the limit: got %d", rec.Code)
	}
}

// sseClient opens the stream as user u against a real server and returns the
// parsed events plus a stop func.
func sseClient(t *testing.T, srvURL string, u *entity.User) (<-chan stateResp, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srvURL+"/api/skins/state/office/stream", nil)
	req.Header.Set("X-Test-User", u.ID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		cancel()
		t.Fatalf("content-type %q", ct)
	}
	out := make(chan stateResp, 16)
	go func() {
		defer close(out)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var r stateResp
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &r) == nil {
				out <- r
			}
		}
	}()
	return out, func() { cancel(); resp.Body.Close() }
}

func next(t *testing.T, ch <-chan stateResp) stateResp {
	t.Helper()
	select {
	case r, ok := <-ch:
		if !ok {
			t.Fatal("stream closed")
		}
		return r
	case <-time.After(3 * time.Second):
		t.Fatal("no SSE event")
		return stateResp{}
	}
}

func TestStateStream(t *testing.T) {
	mux := stateSetup(t)
	users := map[string]*entity.User{alice.ID: alice, bob.ID: bob}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := users[r.Header.Get("X-Test-User")]; u != nil {
			r = r.WithContext(login.WithUser(r.Context(), u, nil))
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	// Guests get no stream.
	if resp, err := http.Get(srv.URL + "/api/skins/state/office/stream"); err != nil || resp.StatusCode != 401 {
		t.Fatalf("guest stream: %v %v", resp, err)
	}

	do(mux, alice, "PUT", "/api/skins/state/office", `{"data":{"n":1}}`)
	a1, stop1 := sseClient(t, srv.URL, alice)
	defer stop1()
	a2, stop2 := sseClient(t, srv.URL, alice)
	defer stop2()
	b, stopB := sseClient(t, srv.URL, bob)
	defer stopB()

	// First event is the current state (bob has none).
	for _, ch := range []<-chan stateResp{a1, a2} {
		if r := next(t, ch); r.Rev != 1 || r.Data["n"] != float64(1) {
			t.Fatalf("initial event: %+v", r)
		}
	}
	if r := next(t, b); r.Rev != 0 || len(r.Data) != 0 {
		t.Fatalf("bob's initial event: %+v", r)
	}

	// A write from one device reaches the other tab of the same user ...
	if rec := do(mux, alice, "PUT", "/api/skins/state/office", `{"baseRev":1,"data":{"n":2},"client":"dev-1"}`); rec.Code != 200 {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body)
	}
	for _, ch := range []<-chan stateResp{a1, a2} {
		if r := next(t, ch); r.Rev != 2 || r.Data["n"] != float64(2) {
			t.Fatalf("change event: %+v", r)
		}
	}
	// ... and never reaches another user.
	select {
	case r := <-b:
		t.Fatalf("bob received alice's change: %+v", r)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestStateStreamCarriesClientAndHeartbeat(t *testing.T) {
	prev := stateHeartbeat
	stateHeartbeat = 20 * time.Millisecond
	defer func() { stateHeartbeat = prev }()

	mux := stateSetup(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(login.WithUser(r.Context(), alice, nil)))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/skins/state/office/stream", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	waitFor := func(substr string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case l := <-lines:
				if strings.Contains(l, substr) {
					return
				}
			case <-deadline:
				t.Fatalf("never saw %q", substr)
			}
		}
	}
	waitFor(`"rev":0`)
	waitFor(": keepalive")
	do(mux, alice, "PUT", "/api/skins/state/office", `{"data":{},"client":"dev-7"}`)
	waitFor(`"client":"dev-7"`)
}
