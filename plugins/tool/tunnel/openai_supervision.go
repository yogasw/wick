package main

import (
	"time"

	"github.com/rs/zerolog/log"
)

const (
	openAIStartupGrace = time.Minute
	openAIFailureLimit = 3
	openAIRestartMin   = 2 * time.Minute
	openAIRestartMax   = 15 * time.Minute
	openAIStablePeriod = 10 * time.Minute
)

type openAIChildHealth struct {
	failures     int
	healthySince time.Time
}

type openAIRestartBackoff struct {
	next  time.Time
	delay time.Duration
}

// observe is called once per controller tick. The cooldown spans replacement
// processes, so a succession of failed children cannot defeat the backoff.
func (b *openAIRestartBackoff) observe(h *openAIChildHealth, live bool, now, retryUntil time.Time) bool {
	if live {
		h.failures = 0
		if h.healthySince.IsZero() {
			h.healthySince = now
		}
		if now.Sub(h.healthySince) >= openAIStablePeriod {
			*b = openAIRestartBackoff{}
		}
		return false
	}

	h.healthySince = time.Time{}
	h.failures = min(h.failures+1, openAIFailureLimit)
	return h.failures == openAIFailureLimit && !now.Before(b.next) && !now.Before(retryUntil)
}

func (b *openAIRestartBackoff) restarted(now time.Time) {
	if b.delay == 0 {
		b.delay = openAIRestartMin
	} else {
		b.delay = min(b.delay*2, openAIRestartMax)
	}
	b.next = now.Add(b.delay)
}

func (c *controller) managedOpenAIChild() *child {
	c.mu.Lock()
	defer c.mu.Unlock()

	ch := c.children[openAIProvider]
	if ch == nil || c.stopped[openAIProvider] || c.operations[openAIProvider] != "" ||
		!c.cfg.enabled(openAIProvider) || ch.fingerprint != c.cfg.fingerprint(openAIProvider) {
		return nil
	}
	return ch
}

func (c *controller) superviseOpenAI(now time.Time, externalActive func(string) bool) {
	c.reconcileMu.Lock()
	defer c.reconcileMu.Unlock()

	ch := c.managedOpenAIChild()
	if ch == nil || now.Sub(ch.launchedAt) < openAIStartupGrace || externalActive(openAIProvider) {
		return
	}

	// /readyz and control-plane status can be degraded during normal client
	// retries. Only the client's own process liveness warrants a restart.
	live := openAIHealthOK(ch.ready, "/healthz")
	if !c.openAIRestarts.observe(&ch.openAIHealth, live, now, ch.openAILogs.retryDeadline()) {
		return
	}
	if c.managedOpenAIChild() != ch || externalActive(openAIProvider) {
		return
	}

	c.openAIRestarts.restarted(now)
	c.openAIEvents.record(openAIClientEvent{category: "liveness_restart"})
	log.Warn().Str("provider", openAIProvider).Dur("cooldown", c.openAIRestarts.delay).
		Msg("restarting tunnel client after repeated liveness failures")
	c.stop(openAIProvider)
}
