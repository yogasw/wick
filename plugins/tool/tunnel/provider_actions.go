package main

import (
	"context"
	"errors"
	"net/http"
)

type providerControls struct {
	Start        bool   `json:"start"`
	Stop         bool   `json:"stop"`
	Restart      bool   `json:"restart"`
	InstallLabel string `json:"install_label,omitempty"`
	Pending      string `json:"pending,omitempty"`
}

func controlsForProvider(s settings, p, source, operation string, active, external bool) providerControls {
	if external {
		return providerControls{}
	}
	if operation != "" {
		label := map[string]string{
			"start": "Starting client…", "stop": "Stopping client…",
			"restart": "Restarting client…", "install": "Downloading client…",
		}[operation]
		return providerControls{Pending: label}
	}
	var controls providerControls
	if _, _, err := releaseTarget(p, ""); err == nil {
		controls.InstallLabel = "Update client"
		if source == "unavailable" {
			controls.InstallLabel = "Install client"
		}
	}
	if s.enabled(p) && s.valid(p) {
		controls.Start = !active && source != "unavailable"
		controls.Stop = active
		controls.Restart = active && source != "unavailable"
	}
	return controls
}

func (c *controller) runProviderAction(ctx context.Context, p, action string, externalActive func(string) bool) (string, int, error) {
	switch action {
	case "start", "stop", "restart", "install":
	default:
		return "", http.StatusNotFound, errors.New("unknown action")
	}
	c.mu.Lock()
	if c.operations[p] != "" || c.started[p] || c.stopping[p] {
		c.mu.Unlock()
		return "", http.StatusConflict, errors.New("a client operation is already in progress")
	}
	c.operations[p] = action
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.operations, p)
		c.mu.Unlock()
	}()

	if action == "install" {
		if externalActive(p) {
			return "", http.StatusConflict, errors.New("manage this client through its systemd service")
		}
		binary, err := installProviderClient(ctx, c.dir, p)
		if err != nil {
			return "", http.StatusBadGateway, err
		}
		return binary, http.StatusOK, nil
	}

	c.reconcileMu.Lock()
	defer c.reconcileMu.Unlock()

	c.mu.Lock()
	s, ch := c.cfg, c.children[p]
	c.mu.Unlock()
	if externalActive(p) {
		return "", http.StatusConflict, errors.New("manage this client through its systemd service")
	}
	if action == "stop" {
		if ch == nil {
			return "", http.StatusConflict, errors.New("the managed client is already stopped")
		}
		c.mu.Lock()
		c.stopped[p] = true
		c.mu.Unlock()
		c.stop(p)
		return "", http.StatusOK, nil
	}
	if !s.enabled(p) || !s.valid(p) {
		return "", http.StatusBadRequest, errors.New("save valid settings and enable this provider first")
	}
	if (action == "restart") != (ch != nil) {
		return "", http.StatusConflict, errors.New("the client state changed; check the current status")
	}
	binary, _ := providerClient(c.dir, p)
	if binary == "" {
		return "", http.StatusConflict, errors.New("install the provider client first")
	}
	if action == "restart" {
		c.stop(p)
		if externalActive(p) {
			return "", http.StatusConflict, errors.New("manage this client through its systemd service")
		}
	}
	c.mu.Lock()
	c.stopped[p] = false
	c.mu.Unlock()
	if !c.launch(p, s, binary) {
		return "", http.StatusBadGateway, errors.New("the provider client could not start; check its current status")
	}
	return "", http.StatusOK, nil
}
