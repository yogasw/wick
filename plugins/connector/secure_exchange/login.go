package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var receiptID = regexp.MustCompile("^[0-9a-f]{64}$")

type login struct {
	wick, callback, clientID string
	client                   *http.Client
	cookies                  cryptor
}

type state struct {
	ID, Verifier, Nonce, User string
	Until                     int64
}

func newLogin(dir, site, wick string) (*login, error) {
	// Sessions and pending logins are deliberately invalidated on restart.
	c, err := newCipher(random())
	if err != nil {
		return nil, err
	}
	a := &login{wick: wick, callback: site + base + "/callback", cookies: c, client: &http.Client{
		Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	hash := sha256.Sum256([]byte(wick + " " + a.callback))
	path := filepath.Join(dir, "oauth-"+base64.RawURLEncoding.EncodeToString(hash[:]))
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		a.clientID = string(b)
		return a, nil
	}
	body, _ := json.Marshal(map[string]any{"client_name": "Secure Exchange", "redirect_uris": []string{a.callback}})
	var result struct {
		ID string `json:"client_id"`
	}
	if !a.post(context.Background(), "/oauth/register", "application/json", string(body), "", &result) || result.ID == "" {
		return nil, errors.New("cannot register Secure Exchange with Wick OAuth")
	}
	a.clientID = result.ID
	return a, os.WriteFile(path, []byte(result.ID), 0600)
}

func (a *login) post(ctx context.Context, path, kind, body, token string, out any) bool {
	req, err := http.NewRequestWithContext(ctx, "POST", a.wick+path, strings.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", kind)
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode/100 == 2 && json.NewDecoder(io.LimitReader(resp.Body, 128<<10)).Decode(out) == nil
}

func (a *login) identity(ctx context.Context, token string) string {
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"wick_me","arguments":{}}}`
	var rpc struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	if !a.post(ctx, "/mcp", "application/json", body, token, &rpc) || rpc.Result.IsError || len(rpc.Result.Content) != 1 {
		return ""
	}
	var u struct {
		ID                      string `json:"user_id"`
		Authenticated, Approved bool
		System                  bool `json:"is_system"`
	}
	if json.Unmarshal([]byte(rpc.Result.Content[0].Text), &u) != nil || !u.Authenticated || !u.Approved || u.System {
		return ""
	}
	return u.ID
}

const pending = "__Host-exchange-login"
const signedIn = "__Host-exchange-user"

func (a *login) cookie(w http.ResponseWriter, name string, s state, seconds int) bool {
	s.Until = time.Now().Unix() + int64(seconds)
	raw, _ := json.Marshal(s)
	value, err := a.cookies.EncryptMaster(string(raw))
	if err != nil {
		return false
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: seconds})
	return true
}

func (a *login) read(r *http.Request, name string) state {
	cookie, err := r.Cookie(name)
	if err != nil {
		return state{}
	}
	data, err := a.cookies.DecryptMaster(cookie.Value)
	var s state
	if err != nil || json.Unmarshal([]byte(data), &s) != nil || time.Now().Unix() >= s.Until {
		return state{}
	}
	return s
}

func (a *login) session(r *http.Request) string { return a.read(r, signedIn).User }

func (a *login) register(m *http.ServeMux) {
	m.HandleFunc("GET /exchange/login.js", func(w http.ResponseWriter, r *http.Request) {
		private(w)
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(`const id=location.hash.slice(1);location.replace("/exchange/login?id="+(/^[a-f0-9]{64}$/.test(id)?id:""));`))
	})
	m.HandleFunc("GET /exchange/login", a.begin)
	m.HandleFunc("GET /exchange/callback", a.finish)
}

func (a *login) begin(w http.ResponseWriter, r *http.Request) {
	private(w)
	s := state{Nonce: random(), Verifier: random()}
	if id := r.URL.Query().Get("id"); receiptID.MatchString(id) {
		s.ID = id
	}
	if !a.cookie(w, pending, s, 300) {
		w.WriteHeader(500)
		return
	}
	challenge := sha256.Sum256([]byte(s.Verifier))
	q := url.Values{"client_id": {a.clientID}, "response_type": {"code"}, "scope": {"mcp"}, "state": {s.Nonce},
		"redirect_uri": {a.callback}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"}}
	http.Redirect(w, r, a.wick+"/oauth/authorize?"+q.Encode(), 303)
}

func (a *login) finish(w http.ResponseWriter, r *http.Request) {
	private(w)
	s := a.read(r, pending)
	a.cookie(w, pending, state{}, -1)
	q := r.URL.Query()
	if !matches(q.Get("state"), s.Nonce) || q.Get("code") == "" {
		w.WriteHeader(403)
		return
	}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {a.clientID}, "redirect_uri": {a.callback},
		"code": {q.Get("code")}, "code_verifier": {s.Verifier}}
	var pair struct {
		Access string `json:"access_token"`
	}
	if !a.post(r.Context(), "/oauth/token", "application/x-www-form-urlencoded", form.Encode(), "", &pair) || pair.Access == "" {
		w.WriteHeader(403)
		return
	}
	uid := a.identity(r.Context(), pair.Access)
	if uid == "" || !a.cookie(w, signedIn, state{User: uid}, 900) {
		w.WriteHeader(403)
		return
	}
	http.Redirect(w, r, base+"/#"+s.ID, 303)
}
