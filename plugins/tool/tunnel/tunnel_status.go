package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const openAIHealthTimeout = 1500 * time.Millisecond

var localHealthClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type tunnelEvidence struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type openAIPollObservation struct {
	Status  string `json:"status"`
	State   string `json:"state"`
	Details struct {
		LastSuccess *time.Time `json:"last_success"`
		LastError   *time.Time `json:"last_error"`
		NextRetry   *time.Time `json:"next_retry"`
		Failure     string     `json:"failure_category"`
		HTTPStatus  int        `json:"http_status"`
	} `json:"details"`
}

func inspectLocalHTTP(ctx context.Context, endpoint string, result any) int {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0
	}
	resp, err := localHealthClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK && result != nil {
		if json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(result) != nil {
			return 0
		}
	}
	return resp.StatusCode
}

func (c *controller) states(s settings) []providerState {
	return []providerState{c.providerStatus(openAIProvider, s), c.providerStatus("cloudflare", s)}
}

func (c *controller) providerStatus(p string, s settings) providerState {
	x := providerState{
		Provider: p, Name: providerName(p), Enabled: s.enabled(p), State: "stopped", Label: "Stopped",
		Source: providerClientSource(c.dir, p), Settings: providerSettings(p, s),
	}
	c.mu.Lock()
	ch, problem, stopped, updated := c.children[p], c.errors[p], c.stopped[p], c.updated[p]
	operation := c.operations[p]
	if operation == "" && c.started[p] {
		operation = "start"
	}
	if operation == "" && c.stopping[p] {
		operation = "stop"
	}
	c.mu.Unlock()
	x.Updated = updated
	x.Active = ch != nil
	x.External = systemdUnitOwnsClient(p)
	x.Controls = controlsForProvider(s, p, x.Source, operation, x.Active, x.External)
	if p == openAIProvider {
		x.Evidence = []tunnelEvidence{
			{"Client process", "Stopped"},
			{"Process liveness", "Not checked"},
			{"Local readiness", "Not checked"},
			{"OpenAI polling", "Not observed"},
			{"OpenAI runtime authentication", "Unknown"},
			{"ChatGPT MCP round trip", "Unverified"},
		}
		x.Events = c.openAIEvents.recent()
	} else {
		x.Evidence = []tunnelEvidence{
			{"Client process", "Stopped"},
			{"Local readiness", "Not checked"},
			{"Cloudflare token authentication", "Unknown"},
		}
	}

	switch {
	case x.External:
		x.State, x.Label = "supervised", "Managed by systemd"
		x.Detail = "Systemd controls this provider service."
		x.NextAction = "Manage the client and check its logs through systemd."
		x.setEvidence("Client process", "Managed by systemd")
	case operation == "start" || operation == "stop" || operation == "restart":
		x.State, x.Label = "transition", x.Controls.Pending
		x.setEvidence("Client process", x.Controls.Pending)
	case !x.Enabled:
		x.Label = "Disabled"
		x.NextAction = "Enable and save the provider in Settings to start it."
	case s.unresolvedCredential(p) != "":
		x.State, x.Label = "attention", "Credential not readable"
		x.Detail = "The " + s.unresolvedCredential(p) + " reached the tunnel still encrypted, so the client was not started with it."
		x.NextAction = "Paste the plain " + s.unresolvedCredential(p) + " again in Settings and save. Configuration below shows which encrypted form it has."
	case !s.valid(p):
		x.State, x.Label = "attention", "Settings incomplete"
		x.NextAction = "Complete the provider settings and save them before starting."
	case ch != nil && p == openAIProvider:
		x.setEvidence("Client process", "Running under Wick")
		x.applyOpenAIHealth(ch.ready, time.Now())
	case ch != nil:
		x.setEvidence("Client process", "Running under Wick")
		x.State, x.Label = "connecting", "Readiness unverified"
		x.NextAction = "Check the Cloudflare client and its service logs."
		ready := cloudflareReadiness(context.Background(), ch.ready)
		x.setEvidence("Local readiness", localHealthLabel(ready))
		if ready == http.StatusOK {
			x.State, x.Label = "connected", "Cloudflare readiness passed"
			x.NextAction = "Test the public hostname if you use the Cloudflare route."
		}
	case x.Source == "unavailable":
		x.State, x.Label = "attention", "Client unavailable"
		x.NextAction = "Install the provider client or make a compatible binary available on PATH."
	case stopped:
		x.NextAction = "Select Start to resume the provider."
	case problem != "":
		x.State, x.Label = "attention", "Client start or exit error"
		x.Detail = "The provider did not stay running."
		x.NextAction = "Check the installed client and its diagnostic events."
	default:
		x.NextAction = "Select Start to start the provider."
	}
	return x
}

func (x *providerState) setEvidence(label, value string) {
	for i := range x.Evidence {
		if x.Evidence[i].Label == label {
			x.Evidence[i].Value = value
			return
		}
	}
}

func providerName(p string) string {
	if p == openAIProvider {
		return "OpenAI Secure MCP"
	}
	return "Cloudflare Tunnel"
}

// providerSettings is the saved configuration an admin needs to compare on
// the dashboard. Credentials only appear as first/last-three previews.
func providerSettings(p string, s settings) []tunnelEvidence {
	if p != openAIProvider {
		return []tunnelEvidence{{"Tunnel token", maskCredential(s.CloudflareToken)}}
	}
	auth := "OAuth discovery"
	if strings.TrimSpace(s.WickToken) != "" {
		auth = "Wick PAT · OAuth discovery disabled"
	}
	tunnelID := strings.TrimSpace(s.TunnelID)
	if tunnelID == "" {
		tunnelID = "Not set"
	}
	endpoint := "Not set"
	if validMCPURL(s.MCPURL) {
		endpoint = normalizeMCP(s.MCPURL)
	}
	return []tunnelEvidence{
		{"Tunnel ID", tunnelID},
		{"OpenAI runtime key", maskCredential(s.RuntimeKey)},
		{"Wick PAT", maskCredential(s.WickToken)},
		{"Authentication", auth},
		{"Wick MCP endpoint", endpoint},
	}
}

func (x *providerState) applyOpenAIHealth(file string, now time.Time) {
	x.State, x.Label = "running", "Running · polling unverified"
	x.NextAction = "Check tunnel-client diagnostics for local health and authenticated polling."
	base, ok := openAIHealthURL(file)
	if !ok {
		x.setEvidence("Process liveness", "Health listener not discovered")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), openAIHealthTimeout)
	defer cancel()
	live := inspectLocalHTTP(ctx, base+"/healthz", nil)
	ready := inspectLocalHTTP(ctx, base+"/readyz", nil)
	var poll openAIPollObservation
	pollProbe := inspectLocalHTTP(ctx, base+"/health/control-plane", &poll)
	x.setEvidence("Process liveness", localHealthLabel(live))
	x.setEvidence("Local readiness", localHealthLabel(ready))
	if live != http.StatusOK || ready != http.StatusOK {
		x.State, x.Label = "connecting", "Local health unverified"
		x.NextAction = "Check tunnel-client diagnostics and the configured Wick MCP listener."
	}
	if pollProbe != http.StatusOK {
		x.setEvidence("OpenAI polling", localHealthLabel(pollProbe)+" from the local polling diagnostics")
		return
	}

	x.setEvidence("OpenAI polling", poll.label())
	x.setEvidence("OpenAI runtime authentication", poll.authentication())
	if poll.Details.LastSuccess != nil {
		x.Evidence = append(x.Evidence, tunnelEvidence{"Last successful poll", formatTunnelTime(*poll.Details.LastSuccess)})
	}
	if poll.Details.LastError != nil {
		x.Evidence = append(x.Evidence, tunnelEvidence{"Last polling error", formatTunnelTime(*poll.Details.LastError)})
	}
	if poll.Details.NextRetry != nil && poll.Details.NextRetry.After(now) {
		x.Evidence = append(x.Evidence, tunnelEvidence{"Next poll retry", formatTunnelTime(*poll.Details.NextRetry)})
	}
	switch {
	case poll.Status == "degraded" && (poll.Details.HTTPStatus == 401 || poll.Details.HTTPStatus == 403):
		x.State, x.Label = "attention", "OpenAI authentication error"
		x.NextAction = "Check that the runtime key belongs to the tunnel’s OpenAI organization and has Tunnels Read and Use."
	case poll.Status == "degraded" && poll.Details.HTTPStatus == 429:
		x.State, x.Label = "backoff", "OpenAI rate limited"
		x.NextAction = "Wait for the client’s scheduled retry. If 429 repeats, review tunnel limits and request volume."
	case poll.State == "backoff":
		x.State, x.Label = "backoff", "OpenAI polling retry"
		x.NextAction = "Wait for the scheduled retry and check recent client diagnostics if failures repeat."
	case poll.State == "backpressured":
		x.State, x.Label = "running", "Polling paused"
		x.NextAction = "Let queued requests drain, then check whether polling resumes."
	case live == http.StatusOK && ready == http.StatusOK && poll.recentSuccess(now):
		x.State, x.Label = "connected", "OpenAI polling verified"
		x.NextAction = "Run a read-only tool in ChatGPT and confirm its expected response to verify the MCP round trip."
	}
}

func localHealthLabel(status int) string {
	switch status {
	case http.StatusOK:
		return "Passed"
	case 0:
		return "Unavailable"
	default:
		return fmt.Sprintf("HTTP %d", status)
	}
}

func (p openAIPollObservation) recentSuccess(now time.Time) bool {
	if p.Status != "ok" || p.Details.LastSuccess == nil || (p.State != "polling" && p.State != "idle") {
		return false
	}
	age := now.Sub(*p.Details.LastSuccess)
	return age >= -15*time.Second && age < 3*time.Minute
}

func (p openAIPollObservation) label() string {
	var label string
	switch p.State {
	case "polling":
		label = "Poll in progress"
	case "idle":
		label = "Between polls"
	case "starting":
		label = "Starting"
	case "backoff":
		label = "Waiting to retry"
	case "backpressured":
		label = "Paused while the local queue drains"
	case "stopped":
		label = "Stopped"
	default:
		label = "Unknown"
	}
	return label + p.failureLabel()
}

func (p openAIPollObservation) failureLabel() string {
	if p.Status != "degraded" {
		return ""
	}
	if status := p.Details.HTTPStatus; status >= 100 && status <= 599 {
		return fmt.Sprintf(" · last failure HTTP %d", status)
	}
	switch p.Details.Failure {
	case "timeout":
		return " · last poll timed out"
	case "network_error":
		return " · last poll had a network error"
	case "request_error":
		return " · last poll failed"
	default:
		return ""
	}
}

func (p openAIPollObservation) authentication() string {
	switch {
	case p.Status == "degraded" && p.Details.HTTPStatus == 401:
		return "OpenAI rejected authentication · HTTP 401"
	case p.Status == "degraded" && p.Details.HTTPStatus == 403:
		return "OpenAI denied access · HTTP 403"
	case p.Details.LastSuccess != nil:
		return "OpenAI accepted the last successful poll"
	default:
		return "Unknown"
	}
}

func formatTunnelTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
