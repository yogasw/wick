package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
	wickhost "github.com/yogasw/wick/pkg/plugin/host"
	"github.com/yogasw/wick/pkg/service"
)

const pairingTokenPrefix = "wickpair1."
const pairingJoinTokenPrefix = "wickpair2."
const pairingTokenMaxLength = 4096

type gatePairingToken struct {
	Origin    string              `json:"origin"`
	Workspace string              `json:"workspace"`
	Ticket    string              `json:"ticket"`
	ExpiresAt int64               `json:"expiresAt"`
	Join      *joinBootstrapToken `json:"join,omitempty"`
}

var tokenWorkspace = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// This is a transport envelope, not a signed JWT. The Gate consumes its
// high-entropy inner ticket exactly once after verifying the device proof.
func parseGatePairingToken(value string, now time.Time) (gatePairingToken, error) {
	var out gatePairingToken
	invalid := errors.New("invalid or expired pairing token")
	prefix := pairingTokenPrefix
	if strings.HasPrefix(value, pairingJoinTokenPrefix) {
		prefix = pairingJoinTokenPrefix
	}
	if len(value) > pairingTokenMaxLength || !strings.HasPrefix(value, prefix) || (prefix == pairingTokenPrefix && len(value) > 768) {
		return out, invalid
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimPrefix(value, prefix))
	if err != nil {
		return out, invalid
	}
	defer clear(raw)
	if json.Unmarshal(raw, &out) != nil {
		return gatePairingToken{}, invalid
	}
	canonical, err := json.Marshal(out)
	defer clear(canonical)
	if err != nil || !bytes.Equal(raw, canonical) {
		return gatePairingToken{}, invalid
	}
	u, err := url.Parse(out.Origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" ||
		u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.String() != out.Origin || len(out.Origin) > 261 || !tokenWorkspace.MatchString(out.Workspace) {
		return gatePairingToken{}, invalid
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(out.Ticket)
	defer clear(decoded)
	if err != nil || len(decoded) != 32 || out.ExpiresAt <= now.UnixMilli() || out.ExpiresAt > now.Add(10*time.Minute).UnixMilli() {
		return gatePairingToken{}, invalid
	}
	if prefix == pairingJoinTokenPrefix {
		if out.Join == nil || verifyJoinBootstrap(out, now) != nil {
			return gatePairingToken{}, invalid
		}
	} else if out.Join != nil {
		return gatePairingToken{}, invalid
	}
	return out, nil
}

const (
	cfgPairState       = "pairing_state_dir"
	cfgPairCredential  = "pairing_credential_file"
	cfgPairVersion     = "pairing_wick_version"
	cfgPairHeartbeat   = "pairing_heartbeat"
	cfgPhysicalRuntime = "physical_delta_runtime"
	pairingPath        = "/x/control_plane/pairing"
)

type pairingStatus struct {
	State, Credential, Origin, Workspace, Fingerprint, NodeID, Detail string
	Fresh, Prepared, Enrolled, Available, Provision, HeartbeatReady   bool
	LastHeartbeat, Version                                            string
	Busy                                                              bool
	Baseline                                                          localBaselineStatus
	MappingStatus                                                     string
	LogicalStatus                                                     string
	LogicalCursor                                                     uint64
	JoinStatus                                                        string
	JoinR2Status                                                      string
	LogicalMatchStatus                                                string
	PhysicalStatus, PhysicalProgress                                  string
}

// Local observations are advisory; only an independently verified remote
// receipt may indicate an acknowledged backup. Never authorize from this view.
type localBaselineStatus struct {
	Status, Description, Updated, Estimate, Speed string
	TotalChunks, VerifiedChunks                   int
	CipherBytes, VerifiedBytes                    int64
	ProgressKnown                                 bool
}

type pairingController struct {
	cfg                                          func(string) string
	roots                                        *x509.CertPool
	hostVersion                                  func(context.Context) string
	mu                                           sync.Mutex
	lastScope, lastHeartbeat                     string
	heartbeatNext                                time.Time
	mappingStatus                                string
	mappingProfile                               string
	mappingNext                                  time.Time
	mappingFailures                              int
	logicalStatus                                string
	mirrorStatus, mirrorReason                   string
	mirrorNext                                   time.Time
	mirrorFailures                               int
	logicalCursor                                uint64
	logicalCaptureRotation, logicalApplyRotation int
	logicalNext                                  time.Time
	logicalFailures                              int
	joinStatus                                   string
	joinNext                                     time.Time
	joinReconcileScope                           string
	joinReconcileTicket                          string
	joinReconcileNext                            time.Time
	joinReconcileFailures                        int
	joinReconcileWakeScope                       string
	joinR2Next                                   time.Time
	joinR2Status                                 string
	rebaselineAssignment                         *nodeclient.RebaselineValidationAssignment
	rebaselineAssignmentScope                    string
	rebaselineCompleted                          *nodeclient.RebaselineValidationAssignment
	logicalMatchNext                             time.Time
	logicalMatchStatus                           string
	physicalMu                                   sync.Mutex
	physicalStatus, physicalProgress             string
	physicalWake                                 physicalWakeState
	socketWake                                   socketWakeState
	physicalSocketPending                        string
	physicalSocketWake                           string
}

func pairScope(s pairingStatus) string { return s.State + "\x00" + s.Fingerprint + "\x00" + s.NodeID }

func (c *pairingController) physicalObservation() (string, string) {
	if c.cfg(cfgPhysicalRuntime) != "true" {
		return "", ""
	}
	c.physicalMu.Lock()
	defer c.physicalMu.Unlock()
	return c.physicalStatus, c.physicalProgress
}
func newPairingController(cfg func(string) string, roots *x509.CertPool) *pairingController {
	return &pairingController{cfg: cfg, roots: roots}
}

func registerPairing(mux *http.ServeMux, cfg func(string) string) {
	c := newPairingController(cfg, nil)
	c.hostVersion = actualHostVersion
	mux.Handle("/pairing", c)
	mux.Handle("/pairing/", c)
	// There is no host lifecycle callback; the service process owns this
	// goroutine and exits with it. Disabled unless an admin opts in.
	go c.supervise()
	go c.supervisePhysical()
	go c.superviseWake()
}

// Whoami is an always-allowed local Host API method. Use the host-reported
// Wick version rather than requiring a manual version setting for heartbeat.
func actualHostVersion(ctx context.Context) string {
	h, err := wickhost.FromEnv()
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	who, err := h.Whoami(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(who.GetWickVersion())
}

func (c *pairingController) version(ctx context.Context) string {
	if configured := strings.TrimSpace(c.cfg(cfgPairVersion)); configured != "" {
		return configured
	}
	if c.hostVersion != nil {
		return c.hostVersion(ctx)
	}
	return ""
}

func (c *pairingController) supervise() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for range t.C {
		autoR2 := c.r2ImportReady()
		// A read-only physical mirror has one writer: the mirror follower.
		mirror := c.cfg(cfgMirrorRuntime) == "true"
		logicalEnabled := (c.cfg(cfgLogicalRuntime) == "true" || autoR2) && !c.successorJoinFence() && !mirror
		profile := strings.TrimSpace(c.cfg(cfgMappingSetup))
		if profile == "" && logicalEnabled {
			profile = automaticProfile()
		}
		if c.successorJoinFence() {
			profile = ""
		}
		sourcePin := strings.TrimSpace(c.cfg(cfgJoinSourcePin))
		sourceAvailable := sourcePin != "" || ((c.cfg(cfgPairHeartbeat) == "true" || logicalEnabled || c.cfg(cfgJoinR2Runtime) == "true") && c.sourceJoinAvailable())
		if c.cfg(cfgPairHeartbeat) != "true" && !c.physicalManagesHeartbeat() && profile == "" && !sourceAvailable && !c.joinBootstrapAvailable() && c.cfg(cfgJoinR2Runtime) != "true" && c.cfg(cfgMirrorRuntime) != "true" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		c.mu.Lock()
		s := c.inspect(ctx)
		if !mirror && c.successorJoinFence() && c.cfg(cfgJoinR2Runtime) == "true" && c.successorReplicaSelected(s) {
			profile = automaticMappingProfile
			logicalEnabled = true
		}
		if c.cfg(cfgPairHeartbeat) == "true" || c.physicalManagesHeartbeat() {
			c.heartbeatIfDue(ctx, s, time.Now())
		}
		if profile != c.mappingProfile {
			c.mappingProfile = profile
			c.mappingStatus = ""
			c.mappingNext = time.Time{}
			c.mappingFailures = 0
			c.logicalStatus = ""
			c.logicalCursor = 0
			c.logicalCaptureRotation = 0
			c.logicalApplyRotation = 0
			c.logicalNext = time.Time{}
			c.logicalFailures = 0
		}
		if profile != "" && s.Enrolled && c.mappingStatus != "Owner mapping installed" && !time.Now().Before(c.mappingNext) {
			var err error
			mappingCtx, mappingCancel := context.WithTimeout(context.Background(), 30*time.Second)
			c.mappingStatus, err = c.mappingSetupTick(mappingCtx, profile)
			mappingCancel()
			if err != nil {
				c.mappingFailures = min(c.mappingFailures+1, 5)
				delay := max(idleControlPlaneDelay, time.Minute*time.Duration(1<<c.mappingFailures))
				var limited *nodeclient.LogicalRateLimit
				if errors.As(err, &limited) && limited.RetryAfter > delay {
					delay = limited.RetryAfter
				}
				c.mappingNext = time.Now().Add(delay)
			} else {
				c.mappingFailures = 0
				c.mappingNext = time.Now().Add(waitingControlPlaneDelay(c.mappingStatus))
			}
		}
		if profile != "" && s.Enrolled && c.mappingStatus == "Owner mapping installed" && logicalEnabled && !time.Now().Before(c.logicalNext) {
			var err error
			// Mapping and heartbeat must not consume the logical runtime's time budget.
			logicalCtx, logicalCancel := context.WithTimeout(context.Background(), 45*time.Second)
			c.logicalStatus, err = c.logicalServiceTick(logicalCtx, profile)
			logicalCancel()
			if err != nil {
				c.logicalFailures = min(c.logicalFailures+1, 5)
				delay := time.Minute * time.Duration(1<<c.logicalFailures)
				var limited *nodeclient.LogicalRateLimit
				if errors.As(err, &limited) && limited.RetryAfter > delay {
					delay = limited.RetryAfter
				}
				c.logicalNext = time.Now().Add(delay)
			} else {
				c.logicalFailures = 0
				c.logicalNext = time.Now().Add(time.Minute)
			}
		}
		if s.Enrolled && c.cfg(cfgMirrorRuntime) == "true" && !time.Now().Before(c.mirrorNext) {
			var err error
			mirrorCtx, mirrorCancel := context.WithTimeout(context.Background(), 45*time.Second)
			c.mirrorStatus, err = c.mirrorServiceTick(mirrorCtx)
			mirrorCancel()
			if err != nil {
				c.mirrorReason = err.Error() // fixed reason codes, e.g. mirror_delta_key_unavailable
				c.mirrorFailures = min(c.mirrorFailures+1, 5)
				c.mirrorNext = time.Now().Add(time.Minute * time.Duration(1<<c.mirrorFailures))
			} else {
				c.mirrorReason, c.mirrorFailures = "", 0
				c.mirrorNext = time.Now().Add(time.Minute)
			}
		}
		if s.Enrolled && sourceAvailable && !c.joinBootstrapAvailable() && !time.Now().Before(c.joinNext) {
			var err error
			joinCtx, joinCancel := context.WithTimeout(context.Background(), 30*time.Second)
			c.joinStatus, err = c.sourceJoinTick(joinCtx, s, sourcePin)
			joinCancel()
			connected := c.socketWake.isConnected(socketWakeScope(s))
			c.joinNext = time.Now().Add(wakeSourceDiscoveryDelay(c.joinStatus, err, connected))
		}
		if s.Enrolled && c.joinBootstrapAvailable() && !time.Now().Before(c.joinNext) {
			var err error
			joinCtx, joinCancel := context.WithTimeout(context.Background(), 30*time.Second)
			c.joinStatus, err = c.joinBootstrapTick(joinCtx, s)
			joinCancel()
			c.joinNext = time.Now().Add(joinBootstrapRetryDelay(c.joinStatus, err))
		}
		if !logicalEnabled {
			c.logicalStatus = ""
			c.logicalMatchStatus = ""
		}
		runR2 := s.Enrolled && c.cfg(cfgJoinR2Runtime) == "true" && !time.Now().Before(c.joinR2Next)
		if c.cfg(cfgJoinR2Runtime) != "true" {
			c.joinR2Status = ""
		}
		if runR2 {
			c.joinR2Next = time.Now().Add(time.Minute)
		}
		c.mu.Unlock()
		cancel()
		if runR2 {
			// Unlike metadata polling, reconstructing and integrity-checking a
			// large SQLite snapshot can exceed 45 seconds. Keep a bounded budget
			// below the five-minute heartbeat freshness window and permit expiry.
			restoreCtx, restoreCancel := context.WithTimeout(context.Background(), 3*time.Minute)
			done := make(chan struct{})
			go func() {
				ticker := time.NewTicker(2 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-done:
						return
					case <-restoreCtx.Done():
						return
					case <-ticker.C:
						if c.cfg(cfgJoinR2Runtime) != "true" {
							restoreCancel()
							return
						}
					}
				}
			}()
			status, err := c.joinR2ServiceTick(restoreCtx, s)
			close(done)
			restoreCancel()
			c.mu.Lock()
			c.joinR2Status = status
			connected := c.socketWake.isConnected(socketWakeScope(s))
			c.joinR2Next = time.Now().Add(wakeRestoreDiscoveryDelay(status, connected))
			if err != nil {
				delay := max(2*time.Minute, waitingControlPlaneDelay(status))
				var limited *nodeclient.LogicalRateLimit
				if errors.As(err, &limited) && limited.RetryAfter > delay {
					delay = limited.RetryAfter
				}
				c.joinR2Next = time.Now().Add(delay)
			}
			c.mu.Unlock()
		}
	}
}

// Keep the cheap heartbeat inside the existing five-minute liveness window.
// Pending owner discovery is not a heartbeat and has its own longer budget.
const (
	controlPlaneHeartbeatDelay = 3 * time.Minute
	idleControlPlaneDelay      = 15 * time.Minute
	physicalUnchangedDelay     = 30 * time.Minute
	physicalPublishedDelay     = 5 * time.Minute
)

// Called under c.mu by either supervisor. Do not let physical setup and the
// normal supervisor independently send the same heartbeat.
func (c *pairingController) heartbeatIfDue(ctx context.Context, s pairingStatus, now time.Time) {
	connected := c.consumeSocketWake(s)
	if !s.Enrolled || !s.HeartbeatReady {
		return
	}
	// A newly active state must not inherit a long idle heartbeat deadline.
	if c.wakeHeartbeatDelay(connected) == controlPlaneHeartbeatDelay && c.heartbeatNext.After(now.Add(controlPlaneHeartbeatDelay)) {
		c.heartbeatNext = now
	}
	if now.Before(c.heartbeatNext) {
		return
	}
	c.heartbeatNext = now.Add(controlPlaneHeartbeatDelay)
	if err := c.heartbeat(ctx, s); err != nil {
		c.lastScope = ""
		c.lastHeartbeat = ""
		c.physicalSocketPending = ""
		c.joinReconcileWakeScope = ""
		return
	}
	c.confirmPhysicalSocketWake(s)
	c.confirmJoinReconcileWake(s)
	c.heartbeatNext = now.Add(c.wakeHeartbeatDelay(connected))
}

func waitingControlPlaneDelay(status string) time.Duration {
	// Exact active validation and already approved successor work must not be
	// delayed by idle discovery. Transfer/acknowledgement retain the old cadence.
	switch status {
	case "Join awaiting-recovery-proof":
		return time.Minute
	case "Join awaiting-authority", "Join awaiting-recovery-key":
		return controlPlaneHeartbeatDelay
	case "Waiting for successor possession and exact R2 approval":
		return controlPlaneHeartbeatDelay
	case "Waiting for exact staged validation permit", "Waiting for exact successor R2 restore", "Waiting for exact source successor R2 preview", "Waiting for recipient verified successor R2 preview", "Waiting for recipient recovery envelope", "Waiting for verified R2 manifest":
		return time.Minute
	case "No pending source challenge", "Owner mapping installed", "Detached staged validation acknowledged", "R2 snapshot verified · preparing approved portable sync", "Successor R2 snapshot verified · select protected epoch 2 mapping trust", "Successor R2 preview verified · select protected epoch 2 mapping trust":
		return idleControlPlaneDelay
	}
	if strings.HasPrefix(status, "Waiting for") || strings.HasPrefix(status, "Join ") {
		return idleControlPlaneDelay
	}
	return time.Minute
}

// A new Join invitation can expire in five minutes, so the source's cheap
// no-pending check cannot be delayed to the slower owner/status cadence.
func sourceJoinDiscoveryDelay(status string, err error) time.Duration {
	if err != nil {
		return controlPlaneHeartbeatDelay
	}
	return min(waitingControlPlaneDelay(status), controlPlaneHeartbeatDelay)
}

// Only a new exact assignment from a successful authenticated heartbeat
// advances an otherwise idle R2 scheduler. It is a wake hint, not a permit.
func rebaselineAssignmentChanged(previous, current *nodeclient.RebaselineValidationAssignment, previousScope, currentScope string) bool {
	return current != nil && current.Valid() && (previous == nil || *previous != *current || previousScope != currentScope)
}

// Protected by c.mu. A job identity can wake the scheduler once; repeated
// ordinary heartbeats cannot induce another expensive authority traversal.
// This does not retain any permission or change the actual SyncTick flow.
type physicalWakeState struct {
	scope, id string
	expiresAt int64
	consumed  bool
}

func (w *physicalWakeState) observe(scope string, r *nodeclient.SyncRequest) {
	if r == nil {
		w.consumed = true
		return
	}
	if w.id == r.ID && w.scope == scope {
		return
	}
	*w = physicalWakeState{scope: scope, id: r.ID, expiresAt: r.ExpiresAt}
}

func (w *physicalWakeState) consume(scope string, now time.Time) bool {
	if w.consumed || w.id == "" || w.scope != scope || now.UnixMilli() >= w.expiresAt {
		return false
	}
	w.consumed = true
	return true
}

func physicalCycleDelay(published, unchanged bool) time.Duration {
	if published {
		return physicalPublishedDelay
	}
	if unchanged {
		return physicalUnchangedDelay
	}
	return idleControlPlaneDelay
}

var pairingPage = template.Must(template.New("pairing").Funcs(template.FuncMap{"r2Section": r2PairingSection}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Wick Control Plane</title>
<style>
:root{color-scheme:light dark;font-family:system-ui,sans-serif;color:#17202b;background:#f5f6f8}body{margin:0}main{max-width:760px;margin:0 auto;padding:40px 24px 72px}a{color:#1565b6}h1{font-size:2rem;letter-spacing:-.05em;margin:10px 0}h2{font-size:1.15rem;margin-top:0}.muted{color:#526273}.stack{display:grid;gap:16px}section{background:white;border:1px solid #dce1e8;border-radius:14px;padding:22px}.badge{display:inline-block;padding:4px 10px;border-radius:20px;background:#edf1f6;font-size:.82rem;font-weight:600}dl{display:grid;grid-template-columns:140px minmax(0,1fr);gap:10px;margin-bottom:0}dt{color:#526273}dd{margin:0;overflow-wrap:anywhere}label{display:block;margin:12px 0 6px;font-weight:550}input:not([type=checkbox]){width:100%;box-sizing:border-box;border:1px solid #bac5d3;border-radius:8px;padding:11px;font-size:1rem;background:white;color:inherit}button{background:#165db5;color:white;padding:11px 17px;border:0;border-radius:9px;font-weight:650;margin-top:15px;cursor:pointer}button:focus-visible,a:focus-visible,input:focus-visible{outline:3px solid #78b5fd;outline-offset:2px}.alert{padding:12px 15px;border-left:3px solid #be7b00;background:#fff7e5;color:#614300}.good{color:#08643b}code{overflow-wrap:anywhere}form{margin:0}.check{font-weight:400;font-size:.92em}@media(prefers-color-scheme:dark){:root{background:#15191f;color:#eef2f6}section,input:not([type=checkbox]){background:#1c222a;border-color:#454f5a}.muted,dt{color:#a9b4c2}.badge{background:#34404e}.good{color:#8bddb1}a{color:#8bbcff}}@media(max-width:480px){main{padding:24px 14px}section{padding:16px}dl{grid-template-columns:1fr;gap:5px}dd{margin-bottom:10px}}
</style></head><body><main>
<a href="/admin/advanced">← Advanced</a><h1>Wick Control Plane</h1><p class="muted">Connect this Wick installation to a trusted Gate. Pairing only registers this device and verifies its heartbeat; it does not send your application data.</p>
{{if .Notice}}<p class="alert" role="status">{{.Notice}}</p>{{end}}
<div class="stack"><section><h2>Device identity</h2><span class="badge">{{if .Status.Busy}}Protected operation in progress{{else if .Status.Enrolled}}Enrollment stored{{else if .Status.Prepared}}Ready to pair{{else if .Status.Fresh}}Not prepared{{else}}Setup required{{end}}</span>
<p>{{.Status.Detail}}</p>
{{if .Status.Prepared}}<dl><dt>Gate device origin</dt><dd>{{.Status.Origin}}</dd><dt>Workspace</dt><dd>{{.Status.Workspace}}</dd><dt>Fingerprint</dt><dd><code>{{.Status.Fingerprint}}</code></dd>{{if .Status.Enrolled}}<dt>Device ID</dt><dd><code>{{.Status.NodeID}}</code></dd>{{end}}</dl>{{end}}
{{if or .Status.Fresh (and .Status.Prepared .Status.Available (not .Status.Enrolled))}}<form method="post" action="/x/control_plane/pairing/connect" autocomplete="off">
<p>In your Gate dashboard, open Devices → Pair device, enter a device label, and generate a pairing token. Paste it here. Wick reads the Gate origin and workspace from the token and creates its device proof automatically.</p>
<label for="ticket">Pairing token</label><input id="ticket" name="ticket" type="password" required maxlength="4096" autocomplete="off" spellcheck="false">
{{if .Status.Fresh}}<dl><dt>Device state</dt><dd><code>{{.Status.State}}</code></dd><dt>Credential file</dt><dd><code>{{.Status.Credential}}</code></dd></dl><label class="check"><input type="checkbox" name="exclude" value="yes" required> I verified both paths are excluded from backups and restores.</label>{{end}}
<p class="muted">Only paste a token generated by a Gate you trust. It expires in five minutes and can be used once. Never share it in chat or command history.</p><button>Pair device</button></form>{{end}}
{{if and .Status.Prepared .Status.Available (not .Status.Enrolled)}}<details><summary>Legacy pairing ticket</summary><form method="post" action="/x/control_plane/pairing/enroll" autocomplete="off"><label for="legacy-ticket">One-time pairing ticket</label><input id="legacy-ticket" type="password" name="ticket" required minlength="43" maxlength="43" autocomplete="off" spellcheck="false"><button>Pair device</button></form></details>{{end}}</section>
{{if .Status.Enrolled}}<section><h2>Device heartbeat</h2>{{if .Status.LastHeartbeat}}<p class="good">Last verified by this service: {{.Status.LastHeartbeat}}</p>{{else}}<p>No heartbeat verified by this service in its current process. Enrollment alone is not proof of connectivity.</p>{{end}}
{{if .Status.HeartbeatReady}}<form method="post" action="/x/control_plane/pairing/heartbeat"><button>Verify heartbeat</button></form>{{else}}<p>The host version is unavailable. Configure the actual Wick build version in service settings to send a heartbeat.</p>{{end}}<p class="muted">Automatic heartbeat is {{if .Auto}}enabled{{else}}disabled{{end}}. Stop any other heartbeat supervisor before enabling it in the service settings.</p></section>{{end}}
{{if .Status.JoinR2Status}}<section><h2>R2 Join restore</h2><span class="badge">{{.Status.JoinR2Status}}</span><p>Verified snapshot does not mean import or data match has completed.</p></section>{{end}}
{{if .Status.MappingStatus}}<section><h2>Join / combine</h2><span class="badge">{{.Status.MappingStatus}}</span><p>Setup status only. It does not mean data has synced.</p></section>{{end}}
{{if .Status.LogicalStatus}}<section><h2>Logical sync</h2><span class="badge">{{.Status.LogicalStatus}}</span><p>Verified detached cursor: {{.Status.LogicalCursor}}</p></section>{{end}}
{{with r2Section .Status}}<section><h2>{{.Title}}</h2><span class="badge">{{.Status}}</span><p>{{.Description}}</p><dl>{{range .Details}}<dt>{{.Label}}</dt><dd>{{.Value}}</dd>{{end}}</dl><p class="muted">{{.Note}}</p></section>{{end}}</div></main></body></html>`))

func pairingHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	// Same-origin form submits must retain a real Origin; no-referrer can
	// cause browsers to serialize it as null. Cross-origin referrers are still suppressed.
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
}

func samePairingOrigin(r *http.Request) bool {
	base, e := url.Parse(service.BaseURL(r))
	o, e2 := url.Parse(r.Header.Get("Origin"))
	return e == nil && e2 == nil && o.Scheme == "https" && base.Scheme == "https" && o.Host != "" && strings.EqualFold(o.Host, base.Host) &&
		o.User == nil && o.Path == "" && o.RawQuery == "" && o.Fragment == "" && r.Header.Get("Sec-Fetch-Site") != "cross-site"
}

func (c *pairingController) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	pairingHeaders(w)
	if !isAdmin(r) {
		http.Error(w, "Admin access required.", http.StatusForbidden)
		return
	}
	if r.URL.RawQuery != "" {
		http.Error(w, "Query strings are not accepted.", http.StatusBadRequest)
		return
	}
	if r.Method != "GET" && r.Method != "POST" {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == "GET" && r.URL.Path != "/pairing" {
		http.NotFound(w, r)
		return
	}
	if r.Method == "POST" && !samePairingOrigin(r) {
		http.Error(w, "A same-origin HTTPS request is required.", http.StatusForbidden)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	notice := ""
	code := http.StatusOK
	status := c.inspect(ctx)
	if r.Method == "POST" {
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/x-www-form-urlencoded" {
			http.Error(w, "Form content required.", http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, pairingTokenMaxLength+1025))
		defer clear(body)
		if err != nil || len(body) > pairingTokenMaxLength+1024 {
			http.Error(w, "Invalid form.", http.StatusBadRequest)
			return
		}
		v, err := url.ParseQuery(string(body))
		if err != nil {
			http.Error(w, "Invalid form.", http.StatusBadRequest)
			return
		}
		defer v.Del("ticket")
		only := func(keys ...string) bool {
			if len(v) != len(keys) {
				return false
			}
			for _, k := range keys {
				if len(v[k]) != 1 {
					return false
				}
			}
			return true
		}
		switch r.URL.Path {
		case "/pairing/connect":
			if !(status.Fresh && only("ticket", "exclude") && v.Get("exclude") == "yes" ||
				status.Prepared && status.Available && !status.Enrolled && only("ticket")) {
				code = http.StatusConflict
				notice = "Pairing is unavailable for this device or storage exclusions were not confirmed."
				break
			}
			invite, err := parseGatePairingToken(strings.TrimSpace(v.Get("ticket")), time.Now())
			v.Del("ticket")
			if err != nil {
				code = http.StatusBadRequest
				notice = "Invalid or expired pairing token. Generate a new token in your trusted Gate."
				break
			}
			if status.Prepared && (status.Origin != invite.Origin || status.Workspace != invite.Workspace) {
				code = http.StatusConflict
				notice = "This identity belongs to a different Gate origin or workspace. Do not replace it."
				break
			}
			if status.Fresh {
				if c.prepare(ctx, status, invite.Origin, invite.Workspace) != nil {
					code = http.StatusConflict
					notice = "Device preparation failed. Verify protected local storage and the Gate origin."
					break
				}
				status = c.inspect(ctx)
			}
			if !status.Prepared || !status.Available || status.Enrolled || status.Origin != invite.Origin || status.Workspace != invite.Workspace {
				code = http.StatusConflict
				notice = "Device identity is unavailable. Verify protected local storage."
				break
			}
			if invite.Join != nil {
				if c.prepareJoinBootstrap(ctx, status, invite) != nil {
					code = http.StatusConflict
					notice = "Protected join preparation failed. Do not replace existing keys or enroll again."
					break
				}
			}
			ticket := []byte(invite.Ticket)
			err = c.enroll(ctx, status, ticket)
			clear(ticket)
			if err != nil {
				code = http.StatusConflict
				notice = "Pairing was not confirmed. Verify the Gate registry before any retry."
				break
			}
			status = c.inspect(ctx)
			notice = "Enrollment stored. Verify a heartbeat to confirm connectivity."
			if status.Enrolled && status.HeartbeatReady && c.heartbeat(ctx, status) == nil {
				notice = "Device paired and heartbeat verified."
				if invite.Join != nil {
					notice = "Device paired. Join recovery proof will continue automatically."
				}
			}
		case "/pairing/prepare":
			if !status.Fresh || !only("origin", "workspace", "exclude") || v.Get("exclude") != "yes" {
				code = http.StatusConflict
				notice = "Device cannot be prepared with the current state or form."
			} else if c.prepare(ctx, status, v.Get("origin"), v.Get("workspace")) != nil {
				code = http.StatusConflict
				notice = "Prepare failed. Verify the trusted origin, workspace and protected local storage."
			} else {
				notice = "Device prepared. Verify its fingerprint and create a pairing ticket in Gate."
			}
		case "/pairing/enroll":
			if !status.Prepared || status.Enrolled || !status.Available || !only("ticket") {
				code = http.StatusConflict
				notice = "Pairing is unavailable for this device."
			} else {
				ticket := []byte(v.Get("ticket"))
				v.Del("ticket")
				err := c.enroll(ctx, status, ticket)
				clear(ticket)
				if err != nil {
					code = http.StatusConflict
					notice = "Pairing was not confirmed. Verify the Gate registry before any retry."
				} else {
					notice = "Enrollment stored. Verify a heartbeat to confirm connectivity."
				}
			}
		case "/pairing/heartbeat":
			if len(v) != 0 || !status.Enrolled || !status.HeartbeatReady {
				code = http.StatusConflict
				notice = "Heartbeat is unavailable for this device."
			} else if c.heartbeat(ctx, status) != nil {
				c.lastScope = ""
				c.lastHeartbeat = ""
				code = http.StatusBadGateway
				notice = "Heartbeat was not confirmed. Verify the Gate device origin and registry."
			} else {
				notice = "Heartbeat verified."
			}
		default:
			http.NotFound(w, r)
			return
		}
		status = c.inspect(ctx)
	}
	if r.Header.Get(wickplugin.HeaderAdminPageView) == "1" {
		w.Header().Set("Content-Type", wickplugin.AdminPageContentType)
		w.WriteHeader(code)
		doc := nativePairingPage(status, notice, c.cfg(cfgPairHeartbeat) == "true")
		for i := range doc.Sections {
			sec := &doc.Sections[i]
			if r.Header.Get(wickplugin.HeaderAdminPageProgress) != "1" {
				sec.Progress = nil
				continue
			}
			if sec.Progress != nil {
				var details []wickplugin.AdminPageDetail
				for _, d := range sec.Details {
					if d.Label == "Incremental sync" {
						details = append(details, d)
					}
				}
				sec.Details = details
			}
		}
		_ = json.NewEncoder(w).Encode(doc)
		return
	}
	w.WriteHeader(code)
	_ = pairingPage.Execute(w, struct {
		Status pairingStatus
		Notice string
		Auto   bool
	}{status, notice, c.cfg(cfgPairHeartbeat) == "true"})
}

// nativePairingPage is a data-only view. The Wick host renders the same
// pairing state using its own admin navigation, components, and theme.
func nativePairingPage(s pairingStatus, notice string, auto bool) wickplugin.AdminPageView {
	doc := wickplugin.AdminPageView{
		Description: "Connect this Wick installation to a trusted Gate. Pairing registers this device and verifies its heartbeat, without uploading application data.",
		Notice:      notice,
	}
	identity := wickplugin.AdminPageSection{Title: "Device identity", Description: s.Detail, Status: "Setup required"}
	switch {
	case s.Busy:
		identity.Status = "Protected operation in progress"
	case s.Enrolled:
		identity.Status = "Enrollment stored"
	case s.Prepared:
		identity.Status = "Ready to pair"
	case s.Fresh:
		identity.Status = "Not prepared"
	}
	if s.Prepared {
		identity.Details = []wickplugin.AdminPageDetail{
			{Label: "Gate device origin", Value: s.Origin},
			{Label: "Workspace", Value: s.Workspace},
			{Label: "Fingerprint", Value: s.Fingerprint, Code: true},
		}
		if s.Enrolled {
			identity.Details = append(identity.Details, wickplugin.AdminPageDetail{Label: "Device ID", Value: s.NodeID, Code: true})
		}
	}
	if s.Fresh {
		identity.Details = []wickplugin.AdminPageDetail{
			{Label: "Device state", Value: s.State, Code: true},
			{Label: "Credential file", Value: s.Credential, Code: true},
		}
	}
	if s.Fresh || s.Prepared && s.Available && !s.Enrolled {
		fields := []wickplugin.AdminPageField{
			{Name: "ticket", Label: "Pairing token", Type: "password", Required: true, MaxLength: pairingTokenMaxLength, Placeholder: "wickpair1.…"},
		}
		if s.Fresh {
			fields = append(fields, wickplugin.AdminPageField{Name: "exclude", Label: "I verified both paths are excluded from backups and restores.", Type: "checkbox", Value: "yes", Required: true})
		}
		identity.Form = &wickplugin.AdminPageForm{
			Action: "/pairing/connect", Submit: "Pair device",
			Help:   "In your trusted Gate dashboard, open Devices → Pair device, enter a device label, and generate a token. Paste it here. Wick reads the Gate origin and workspace automatically. Only share the token with the intended Wick device; it is valid once for five minutes.",
			Fields: fields,
		}
	}
	doc.Sections = append(doc.Sections, identity)
	if s.Prepared && s.Available && !s.Enrolled {
		doc.Sections = append(doc.Sections, wickplugin.AdminPageSection{
			Title: "Legacy pairing ticket", Description: "For previously generated fingerprint-bound tickets only.",
			Form: &wickplugin.AdminPageForm{Action: "/pairing/enroll", Submit: "Pair device", Fields: []wickplugin.AdminPageField{{Name: "ticket", Label: "One-time pairing ticket", Type: "password", Required: true, MinLength: 43, MaxLength: 43}}},
		})
	}
	if s.Enrolled {
		section := wickplugin.AdminPageSection{Title: "Device heartbeat", Description: "No heartbeat verified by this service in its current process. Enrollment alone is not proof of connectivity.", Note: "Automatic heartbeat is disabled. Stop any other heartbeat supervisor before enabling it in the service settings."}
		if auto {
			section.Note = "Automatic heartbeat is enabled. Do not run another heartbeat supervisor."
		}
		if s.LastHeartbeat != "" {
			section.Description = "Last verified by this service: " + s.LastHeartbeat
			section.Status = "Verified"
		}
		if s.HeartbeatReady {
			section.Form = &wickplugin.AdminPageForm{Action: "/pairing/heartbeat", Submit: "Verify heartbeat"}
		} else {
			section.Description += " The host version is unavailable. Configure the actual Wick build version in service settings to send a heartbeat."
		}
		doc.Sections = append(doc.Sections, section)
	}
	if s.JoinStatus != "" {
		doc.Sections = append(doc.Sections, wickplugin.AdminPageSection{Title: "Join enrollment", Status: s.JoinStatus, Description: "Protected recovery proof only; data synchronization requires approved record scope."})
	}
	if s.LogicalMatchStatus != "" {
		doc.Sections = append(doc.Sections, wickplugin.AdminPageSection{Title: "Data validation", Status: s.LogicalMatchStatus, Description: "Gate compares both independently attested current approved record heads."})
	}
	if s.JoinR2Status != "" {
		doc.Sections = append(doc.Sections, wickplugin.AdminPageSection{Title: "R2 Join restore", Status: s.JoinR2Status, Description: "Restore progress is separate from approved live import and data-match verification."})
	}
	if s.MappingStatus != "" {
		doc.Sections = append(doc.Sections, wickplugin.AdminPageSection{Title: "Join / combine", Status: s.MappingStatus, Description: "Wick automatically checks for the exact Gate owner approval. This status reports setup only, not actual data sync."})
	}
	if s.LogicalStatus != "" {
		doc.Sections = append(doc.Sections, wickplugin.AdminPageSection{Title: "Logical sync", Status: s.LogicalStatus, Description: fmt.Sprintf("Verified detached cursor: %d. Current data is applied only with a signed Gate permit.", s.LogicalCursor)})
	}
	doc.Sections = append(doc.Sections, r2PairingSection(s))
	return doc
}

// r2PairingSection does not infer backup readiness from enrollment or
// heartbeat. The default native runtime still lacks production provisioning;
// switch these facts only when verified runtime bindings/status are available.
func r2PairingSection(s pairingStatus) wickplugin.AdminPageSection {
	if b := s.Baseline; b.Status != "" {
		details := []wickplugin.AdminPageDetail{{Label: "Encrypted backup", Value: b.Status}}
		if b.TotalChunks > 0 {
			details = append(details, wickplugin.AdminPageDetail{Label: "Prepared ciphertext", Value: fmt.Sprintf("%.1f MiB · %d chunks", float64(b.CipherBytes)/(1<<20), b.TotalChunks)})
			if b.ProgressKnown {
				verified := min(int64(b.VerifiedChunks)*(1<<20), b.CipherBytes)
				percent := 100 * float64(verified) / float64(b.CipherBytes)
				details = append(details, wickplugin.AdminPageDetail{Label: "Verified chunks", Value: fmt.Sprintf("%d/%d (%.1f%%) · %.1f / %.1f MiB", b.VerifiedChunks, b.TotalChunks, percent, float64(verified)/(1<<20), float64(b.CipherBytes)/(1<<20))})
			} else {
				details = append(details, wickplugin.AdminPageDetail{Label: "Verified chunks", Value: "Not reported locally; see Gate progress"})
			}
		}
		if b.TotalChunks > 0 && b.Status != "Backup acknowledged" {
			speed := b.Speed
			if speed == "" {
				if b.ProgressKnown {
					speed = "Measuring…"
				} else {
					speed = "Not reported by current uploader"
				}
			}
			details = append(details, wickplugin.AdminPageDetail{Label: "Verified speed", Value: speed})
			if b.Estimate == "" {
				details = append(details, wickplugin.AdminPageDetail{Label: "Time remaining", Value: "Waiting for verified progress"})
			}
		}
		if b.Updated != "" {
			details = append(details, wickplugin.AdminPageDetail{Label: "Last progress", Value: b.Updated})
		}
		if b.Estimate != "" {
			details = append(details, wickplugin.AdminPageDetail{Label: "Time remaining", Value: b.Estimate})
		}
		physical := s.PhysicalStatus
		if physical == "" {
			physical = "Native change capture not active"
		}
		details = append(details, wickplugin.AdminPageDetail{Label: "Incremental sync", Value: physical})
		if s.PhysicalProgress != "" {
			details = append(details, wickplugin.AdminPageDetail{Label: "Incremental progress", Value: s.PhysicalProgress})
		}
		sec := wickplugin.AdminPageSection{Title: "R2 sync", Status: b.Status, Description: b.Description, Details: details, Note: "An acknowledged backup is separate from incremental sync and restore verification."}
		if b.TotalChunks > 0 && b.CipherBytes > 0 {
			verified := int64(0)
			summary := fmt.Sprintf("%.1f MiB · %d chunks prepared · View live progress in Gate", float64(b.CipherBytes)/(1<<20), b.TotalChunks)
			if b.ProgressKnown {
				verified = min(int64(b.VerifiedChunks)*(1<<20), b.CipherBytes)
				summary = fmt.Sprintf("%.1f / %.1f MiB · %d/%d chunks verified", float64(verified)/(1<<20), float64(b.CipherBytes)/(1<<20), b.VerifiedChunks, b.TotalChunks)
			}
			rate, eta := b.Speed, b.Estimate
			if b.Status == "Backup acknowledged" {
				rate, eta = "Complete", "Done"
			} else {
				if rate == "" {
					if b.ProgressKnown {
						rate = "Measuring…"
					} else {
						rate = "See Gate"
					}
				}
				if eta == "" {
					if b.ProgressKnown && b.VerifiedChunks == b.TotalChunks {
						eta = "Finalizing receipt"
					} else {
						eta = "Waiting for progress"
					}
				}
			}
			sec.Progress = &wickplugin.AdminPageProgress{Label: "Encrypted backup", Value: verified, Total: b.CipherBytes, Known: b.ProgressKnown, Active: s.Busy && b.Status != "Backup acknowledged", Summary: summary, Rate: rate, ETA: eta, Updated: b.Updated}
		}
		return sec
	}
	if s.Busy {
		sec := wickplugin.AdminPageSection{Title: "R2 sync", Status: "Protected operation in progress", Description: "Another operation holds the device lock; backup readiness cannot be checked yet. No setup or reset is needed.", Note: "Refresh after the protected operation completes."}
		if s.PhysicalStatus != "" {
			sec.Details = append(sec.Details, wickplugin.AdminPageDetail{Label: "Incremental sync", Value: s.PhysicalStatus})
		}
		if s.PhysicalProgress != "" {
			sec.Details = append(sec.Details, wickplugin.AdminPageDetail{Label: "Incremental progress", Value: s.PhysicalProgress})
		}
		return sec
	}
	physical := s.PhysicalStatus
	if physical == "" {
		physical = "Native change capture not active"
	}
	description := "Pair this device with Gate and verify its heartbeat first."
	if s.Enrolled {
		description = "Enrollment is stored. Verify the Gate heartbeat before configuring backup."
		if s.LastHeartbeat != "" {
			description = "A Gate heartbeat was verified. Encrypted backup and incremental sync need separate setup."
		}
	}
	return wickplugin.AdminPageSection{
		Title: "R2 sync", Status: "Setup required", Description: description,
		Details: []wickplugin.AdminPageDetail{
			{Label: "Encrypted backup", Value: "Owner policy, trusted storage and recovery key required"},
			{Label: "Incremental sync", Value: physical},
		},
		Note: "Pairing alone does not upload your database or credentials.",
	}
}
