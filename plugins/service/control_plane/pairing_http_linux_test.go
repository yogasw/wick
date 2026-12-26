//go:build linux && !android

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func TestPairingHTTPProofAndRestart(t *testing.T) {
	t.Run("legacy fingerprint-bound", func(t *testing.T) { testPairingHTTPProofAndRestart(t, false, false) })
	t.Run("Gate-first invitation", func(t *testing.T) { testPairingHTTPProofAndRestart(t, true, false) })
}

func TestPairingCLIHiddenTokenAndRestart(t *testing.T) { testPairingHTTPProofAndRestart(t, true, true) }

func testPairingHTTPProofAndRestart(t *testing.T, invitation, terminal bool) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	encode := base64.RawURLEncoding.EncodeToString
	ticket := encode(bytes.Repeat([]byte{7}, 32))
	bearer := encode(bytes.Repeat([]byte{8}, 32))
	const workspace = "owner-workspace"
	const version = "1.21.0"
	const id = "node-a"
	cfg := map[string]string{cfgPairVersion: version}
	var key *ecdsa.PublicKey
	fp := ""
	beats := 0
	enrolls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/enroll":
			enrolls++
			var in struct {
				Ticket, Platform, Fingerprint, Proof string
				PublicKey                            struct{ X, Y string }
			}
			if json.Unmarshal(raw, &in) != nil || in.Ticket != ticket || in.Platform != "linux" {
				t.Error("unexpected enrollment")
				w.WriteHeader(400)
				return
			}
			x, _ := base64.RawURLEncoding.DecodeString(in.PublicKey.X)
			y, _ := base64.RawURLEncoding.DecodeString(in.PublicKey.Y)
			key = &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
			fp, _ = nodeclient.Fingerprint(key)
			proof, _ := json.Marshal([]string{"wick-control-plane:enroll:v1", workspace, ticket, fp, "linux"})
			if fp != in.Fingerprint || !verifyNodeFixtureProof(key, proof, in.Proof) {
				t.Error("enrollment proof failed")
				w.WriteHeader(401)
				return
			}
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"workspace": workspace, "token": bearer, "node": nodeclient.Node{ID: id, Platform: "linux", Fingerprint: fp}})
		case "/v1/nodes/" + id + "/heartbeat":
			beats++
			seq := strconv.Itoa(beats)
			bh, th := sha256.Sum256(raw), sha256.Sum256([]byte(bearer))
			proof, _ := json.Marshal([]string{"wick-control-plane:node-request:v1", workspace, id, "POST", r.URL.Path, seq, encode(th[:]), encode(bh[:])})
			if r.Header.Get("Authorization") != "Bearer "+bearer || r.Header.Get("X-Wick-Sequence") != seq || key == nil || !verifyNodeFixtureProof(key, proof, r.Header.Get("X-Wick-Device-Proof")) {
				t.Error("heartbeat proof failed")
				w.WriteHeader(401)
				return
			}
			seen := int64(200)
			v := version
			_ = json.NewEncoder(w).Encode(map[string]any{"node": nodeclient.Node{ID: id, Platform: "linux", Fingerprint: fp, LastSeen: &seen, Version: &v}})
		default:
			t.Error("unexpected call")
			w.WriteHeader(403)
		}
	}))
	defer srv.Close()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	c := newPairingController(func(k string) string { return cfg[k] }, roots)
	if invitation {
		delete(cfg, cfgPairVersion)
		c.hostVersion = func(context.Context) string { return version }
	}
	request := func(method, path, role, origin string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		r.Header.Set("X-Wick-User-Role", role)
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("X-Forwarded-Host", "wick.example.com")
		r.Header.Set("X-Wick-Base", "/x/control_plane")
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		c.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), ticket) || strings.Contains(w.Body.String(), bearer) {
			t.Fatal("secret in HTTP response")
		}
		if w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("cache allowed")
		}
		return w
	}
	check := func(w *httptest.ResponseRecorder, code int, contains string) {
		t.Helper()
		if w.Code != code || !strings.Contains(w.Body.String(), contains) {
			t.Fatalf("expected %d and %q, got %d", code, contains, w.Code)
		}
	}
	const origin = "https://wick.example.com"
	prepare := url.Values{"origin": {srv.URL}, "workspace": {workspace}, "exclude": {"yes"}}
	check(request("GET", "/pairing", "user", "", nil), 403, "Admin")
	check(request("POST", "/pairing/prepare", "user", origin, prepare), 403, "Admin")
	check(request("POST", "/pairing/prepare", "admin", "https://evil.example", prepare), 403, "same-origin")
	check(request("GET", "/pairing", "admin", "", nil), 200, "Pairing token")
	if terminal {
		raw, _ := json.Marshal(gatePairingToken{Origin: srv.URL, Workspace: workspace, Ticket: ticket, ExpiresAt: time.Now().Add(5 * time.Minute).UnixMilli()})
		invite := pairingTokenPrefix + encode(raw)
		var output bytes.Buffer
		reads := 0
		read := func() ([]byte, error) { reads++; return []byte(invite), nil }
		ctx := context.Background()
		args := []string{"-version", version}
		if err := runGatePairingCLI(ctx, args, &output, read, roots); err == nil || reads != 0 || enrolls != 0 || !c.inspect(ctx).Fresh {
			t.Fatal("fresh state prepared without explicit exclusions")
		}
		if err := runGatePairingCLI(ctx, append(args, "-confirm-exclusions", invite), &output, read, roots); err == nil || reads != 0 {
			t.Fatal("token accepted in argv")
		}
		if err := runGatePairingCLI(ctx, append(args, "-confirm-exclusions"), &output, func() ([]byte, error) { return []byte("expired or invalid"), nil }, roots); err == nil || !c.inspect(ctx).Fresh {
			t.Fatal("invalid token prepared identity")
		}
		if err := runGatePairingCLI(ctx, append(args, "-confirm-exclusions"), &output, read, roots); err != nil {
			t.Fatal(err)
		}
		if reads != 1 || enrolls != 1 || beats != 1 || !strings.Contains(output.String(), "Pairing and heartbeat verified") || strings.Contains(output.String(), invite) || strings.Contains(output.String(), ticket) || strings.Contains(output.String(), bearer) {
			t.Fatal("pairing token leaked or heartbeat not verified")
		}
		if err := runGatePairingCLI(ctx, append(args, "-confirm-exclusions"), &output, read, roots); err == nil || reads != 1 || enrolls != 1 {
			t.Fatal("re-pair accepted")
		}
	} else if invitation {
		raw, _ := json.Marshal(gatePairingToken{Origin: srv.URL, Workspace: workspace, Ticket: ticket, ExpiresAt: time.Now().Add(5 * time.Minute).UnixMilli()})
		invite := pairingTokenPrefix + encode(raw)
		check(request("POST", "/pairing/connect", "admin", "https://evil.example", url.Values{"ticket": {invite}, "exclude": {"yes"}}), 403, "same-origin")
		check(request("POST", "/pairing/connect", "admin", origin, url.Values{"ticket": {"invalid"}, "exclude": {"yes"}}), 400, "Invalid or expired")
		check(request("POST", "/pairing/connect", "admin", origin, url.Values{"ticket": {invite}}), 409, "storage exclusions")
		if !c.inspect(context.Background()).Fresh || enrolls != 0 {
			t.Fatal("invalid invitation mutated local state")
		}
		w := request("POST", "/pairing/connect", "admin", origin, url.Values{"ticket": {invite}, "exclude": {"yes"}})
		check(w, 200, "Device paired and heartbeat verified")
		if strings.Contains(w.Body.String(), invite) || enrolls != 1 || beats != 1 {
			t.Fatal("invitation was exposed or heartbeat missing")
		}
		check(request("POST", "/pairing/connect", "admin", origin, url.Values{"ticket": {invite}}), 409, "unavailable")
	} else {
		check(request("POST", "/pairing/prepare", "admin", origin, prepare), 200, "Device prepared")
		s := c.inspect(context.Background())
		if !s.Prepared || s.Enrolled || s.Fingerprint == "" {
			t.Fatal("missing prepared identity")
		}
		check(request("POST", "/pairing/prepare", "admin", origin, prepare), 409, "cannot be prepared")
		check(request("POST", "/pairing/enroll", "admin", "https://evil.example", url.Values{"ticket": {ticket}}), 403, "same-origin")
		check(request("POST", "/pairing/enroll", "admin", origin, url.Values{"ticket": {ticket}}), 200, "Enrollment stored")
		if enrolls != 1 || fp != s.Fingerprint {
			t.Fatal("wrong enrollment")
		}
		check(request("POST", "/pairing/enroll", "admin", origin, url.Values{"ticket": {ticket}}), 409, "unavailable")
		check(request("POST", "/pairing/heartbeat", "admin", origin, nil), 200, "Heartbeat verified")
	}
	// Reload service/controller, not the protected files; replay counter remains durable.
	c = newPairingController(func(k string) string { return cfg[k] }, roots)
	if invitation {
		c.hostVersion = func(context.Context) string { return version }
	}
	check(request("GET", "/pairing", "admin", "", nil), 200, "No heartbeat verified")
	check(request("POST", "/pairing/heartbeat", "admin", origin, nil), 200, "Heartbeat verified")
	if beats != 2 || enrolls != 1 {
		t.Fatal("unexpected remote requests")
	}
	s := c.inspect(context.Background())
	if !s.Enrolled || s.NodeID != id || s.Fingerprint != fp {
		t.Fatal("restart changed identity")
	}
	for _, f := range []string{s.Credential, filepath.Join(s.State, deviceFile), filepath.Join(s.State, sessionFile), filepath.Join(s.State, attemptFile)} {
		st, e := os.Stat(f)
		if e != nil || st.Mode().Perm()&0077 != 0 {
			t.Fatal("insecure file")
		}
		raw, e := os.ReadFile(f)
		if e != nil || bytes.Contains(raw, []byte(ticket)) || bytes.Contains(raw, []byte(bearer)) {
			t.Fatal("secret persisted in plaintext")
		}
	}
	if e := os.Remove(filepath.Join(s.State, sequenceFile)); e != nil {
		t.Fatal(e)
	}
	check(request("POST", "/pairing/heartbeat", "admin", origin, nil), 409, "unavailable")
	if !absent(filepath.Join(s.State, sequenceFile)) {
		t.Fatal("lost counter recreated")
	}
}
func TestPairingDefaultProvisionRejectsSymlinkAndPartialState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	c := newPairingController(func(string) string { return "" }, nil)
	s := c.inspect(context.Background())
	target := t.TempDir()
	if e := os.Symlink(target, filepath.Join(home, ".local")); e != nil {
		t.Fatal(e)
	}
	if e := provisionPairPaths(s.State, s.Credential); e == nil {
		t.Fatal("symlink accepted")
	}
	if e := os.Remove(filepath.Join(home, ".local")); e != nil {
		t.Fatal(e)
	}
	if e := os.MkdirAll(filepath.Dir(s.Credential), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(s.Credential, bytes.Repeat([]byte{1}, 32), 0600); e != nil {
		t.Fatal(e)
	}
	if e := provisionPairPaths(s.State, s.Credential); e == nil {
		t.Fatal("partial existing state replaced")
	}
	if !absent(s.State) {
		t.Fatal("created state despite existing credential")
	}
}

func TestNativePairingPageDataAndFormPolicy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c := newPairingController(func(string) string { return "" }, nil)
	r := httptest.NewRequest("GET", "https://wick.example.com/pairing", nil)
	r.Header.Set(wickplugin.HeaderUserRole, "admin")
	r.Header.Set(wickplugin.HeaderAdminPageView, "1")
	w := httptest.NewRecorder()
	c.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Content-Type") != wickplugin.AdminPageContentType || w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatal(w.Code, w.Header(), w.Body.String())
	}
	var doc wickplugin.AdminPageView
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Sections) != 2 || doc.Sections[0].Form == nil || doc.Sections[0].Form.Action != "/pairing/connect" || doc.Sections[0].Form.Fields[0].Name != "ticket" || doc.Sections[0].Form.Fields[1].Name != "exclude" {
		t.Fatalf("unexpected doc: %+v", doc)
	}
	if strings.Contains(w.Body.String(), "<html") {
		t.Fatal("standalone HTML in native response")
	}
	r = httptest.NewRequest("POST", "https://wick.example.com/pairing/prepare", strings.NewReader(""))
	r.Header.Set(wickplugin.HeaderUserRole, "admin")
	r.Header.Set(wickplugin.HeaderAdminPageView, "1")
	r.Header.Set("Origin", "null")
	w = httptest.NewRecorder()
	c.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("null-origin request allowed", w.Code)
	}
}

func TestGatePairingTokenValidation(t *testing.T) {
	now := time.Now()
	good := gatePairingToken{Origin: "https://devices.example.test", Workspace: "exact-Workspace", Ticket: base64.RawURLEncoding.EncodeToString(make([]byte, 32)), ExpiresAt: now.Add(5 * time.Minute).UnixMilli()}
	makeToken := func(v gatePairingToken) string {
		raw, _ := json.Marshal(v)
		return pairingTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	}
	actual, err := parseGatePairingToken(makeToken(good), now)
	if err != nil || actual != good {
		t.Fatal("valid invitation rejected", err)
	}
	for _, origin := range []string{"http://devices.example.test", "https://user@devices.example.test", "https://devices.example.test/path", "https://devices.example.test?x=y", "https://devices.example.test#x"} {
		bad := good
		bad.Origin = origin
		if _, err := parseGatePairingToken(makeToken(bad), now); err == nil {
			t.Fatal("accepted invalid origin")
		}
	}
	for _, expires := range []int64{now.UnixMilli(), now.Add(time.Hour).UnixMilli()} {
		bad := good
		bad.ExpiresAt = expires
		if _, err := parseGatePairingToken(makeToken(bad), now); err == nil {
			t.Fatal("accepted invalid expiry")
		}
	}
}

func TestR2PairingStatusNeverInfersBackupReadiness(t *testing.T) {
	for _, state := range []pairingStatus{{Fresh: true}, {Enrolled: true}, {Enrolled: true, HeartbeatReady: true, LastHeartbeat: "verified"}} {
		section := r2PairingSection(state)
		if section.Status != "Setup required" || len(section.Details) != 2 || section.Form != nil {
			t.Fatal("pairing must not imply R2 backup or incremental readiness")
		}
		doc := nativePairingPage(state, "", false)
		if doc.Sections[len(doc.Sections)-1].Status != section.Status {
			t.Fatal("native R2 status inconsistent")
		}
	}
}

func TestPairingBusyDoesNotOfferSetup(t *testing.T) {
	state := t.TempDir()
	if err := os.Chmod(state, 0700); err != nil {
		t.Fatal(err)
	}
	dir, lock, err := nodeState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	defer lock.Close()
	c := newPairingController(func(k string) string {
		if k == cfgPairState {
			return state
		}
		if k == cfgPairCredential {
			return filepath.Join(t.TempDir(), "key")
		}
		return ""
	}, nil)
	s := c.inspect(context.Background())
	if !s.Busy || s.Fresh || s.Available || s.HeartbeatReady || s.Enrolled {
		t.Fatalf("invalid busy status: %+v", s)
	}
	view := nativePairingPage(s, "", false)
	for _, section := range view.Sections {
		if section.Status == "Setup required" || section.Form != nil {
			t.Fatalf("busy operation offered setup: %+v", section)
		}
	}
	var html bytes.Buffer
	if err := pairingPage.Execute(&html, struct {
		Status pairingStatus
		Notice string
		Auto   bool
	}{s, "", false}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(html.String(), "Setup required") || strings.Contains(html.String(), "Pair device") {
		t.Fatal("busy operation offered setup in HTML")
	}
}

func TestPreparedBaselineStatusDoesNotClaimReceipt(t *testing.T) {
	s := pairingStatus{Busy: true, Baseline: localBaselineStatus{Status: "Backup in progress", TotalChunks: 154, VerifiedChunks: 31, ProgressKnown: true, CipherBytes: 154 << 20}}
	section := r2PairingSection(s)
	if section.Status != "Backup in progress" || section.Form != nil {
		t.Fatal(section)
	}
	if !strings.Contains(section.Details[2].Value, "31/154") {
		t.Fatal(section)
	}
}

func TestBackupSpeedUsesDecimalNetworkUnits(t *testing.T) {
	if formatBackupSpeed(256000) != "256.0 Kbps" || formatBackupSpeed(1250000) != "1.25 Mbps" {
		t.Fatal("incorrect rate conversion")
	}
	s := pairingStatus{Busy: true, Baseline: localBaselineStatus{Status: "Backup in progress", CipherBytes: 3 << 20, TotalChunks: 3, VerifiedChunks: 2, ProgressKnown: true, Speed: "256.0 Kbps", Estimate: "~1 min"}}
	sec := r2PairingSection(s)
	if sec.Progress == nil || sec.Progress.Value != 2<<20 || sec.Progress.Total != 3<<20 || sec.Progress.Rate != "256.0 Kbps" || !sec.Progress.Active {
		t.Fatal(sec)
	}
	s.Baseline.ProgressKnown = false
	s.Baseline.Speed = ""
	sec = r2PairingSection(s)
	if sec.Progress.Known || sec.Progress.Value != 0 || sec.Progress.Rate != "See Gate" {
		t.Fatal(sec)
	}
}
