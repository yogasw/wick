package keyprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/yogasw/wick/internal/pqwrap"
)

type Remote struct {
	base   url.URL
	client http.Client
}

func NewRemote(endpoint string) (*Remote, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		u.RawPath != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("key provider must be an HTTPS origin")
	}
	return &Remote{base: *u, client: http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

// Probe reads public metadata and intentionally sends no credentials.
func (r *Remote) Probe(ctx context.Context) (Capabilities, error) {
	u := r.base
	u.Path = "/v1/capabilities"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Capabilities{}, err
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return Capabilities{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Capabilities{}, fmt.Errorf("key provider probe: HTTP %d", resp.StatusCode)
	}
	const maxBytes = 4096
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return Capabilities{}, err
	}
	if len(body) > maxBytes {
		return Capabilities{}, errors.New("key provider capabilities exceed size limit")
	}
	var caps Capabilities
	if err := json.Unmarshal(body, &caps); err != nil || caps.Version != 1 {
		return Capabilities{}, errors.New("invalid key provider capability document")
	}
	// These features need a local implementation and verified peer. A remote
	// assertion alone may not turn a locked deployment into an unlocked one.
	caps.RemoteUnlock = false
	caps.HybridHPKE = false
	return caps, nil
}

func (r *Remote) Unlock(context.Context, Store) (pqwrap.Protector, error) {
	return pqwrap.Protector{}, ErrRemoteLocked
}

var _ Provider = (*Remote)(nil)
