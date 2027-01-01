package api

import (
	"context"

	agentchannels "github.com/yogasw/wick/internal/agents/channels"
	agentconfig "github.com/yogasw/wick/internal/agents/config"
	"github.com/yogasw/wick/internal/agents/delegation"
	event "github.com/yogasw/wick/internal/agents/event"
	agentpool "github.com/yogasw/wick/internal/agents/pool"
	"github.com/yogasw/wick/internal/agents/session"
)

// Async delivery + take-over wiring for sub-agent delegation.
//
// The delegation package deliberately knows nothing about channels or the
// pool; these adapters supply that knowledge so async results can reach a
// human and a human can reach a running sub-agent.

// poolDeliverer routes finished async results.
type poolDeliverer struct {
	pool     *agentpool.Pool
	channels *agentchannels.Registry
}

// DeliverToChannel posts a result back to the conversation that asked for
// it.
//
// Written as a system-sourced turn rather than a user message: the text
// is a report ABOUT the sub-agent's work, and injecting it as a user turn
// would make the leader treat wick's own status update as a human
// instruction.
func (d poolDeliverer) DeliverToChannel(ctx context.Context, parentSessionID, text string) error {
	if d.channels == nil {
		// No channel layer wired (headless/tests): fall back to the
		// session path so the result still reaches somewhere, rather than
		// being dropped after it was paid for.
		return d.DeliverToSession(ctx, parentSessionID, "", text)
	}
	// Reuse the normal agent-event path so the result renders and routes
	// exactly like any other agent output — one delivery mechanism, no
	// second formatting path that could drift from it. TextDelta then Done
	// is the shape every channel consumer already expects for a complete
	// turn.
	d.channels.DispatchAgentEvent(parentSessionID, event.AgentEvent{Type: event.TextDelta, Text: text})
	d.channels.DispatchAgentEvent(parentSessionID, event.AgentEvent{Type: event.Done})
	return nil
}

// DeliverToSession re-prompts the leader with the result, waking it so it
// can act on work it fired in the background.
func (d poolDeliverer) DeliverToSession(ctx context.Context, parentSessionID, agentName, text string) error {
	if d.pool == nil {
		return nil
	}
	// Source "subagent", not OriginUI. This text did not come from the
	// person at the keyboard, and labelling it as though it did tells the
	// leader its operator said something they never said — and hides from
	// the reader that a sub-agent came back at all.
	// WithoutCancel: same as SendToChild — the leader woken here must
	// outlive whatever call carried the result.
	return d.pool.Send(context.WithoutCancel(ctx), parentSessionID, agentName, sourceSubAgent, "user", text)
}

// sourceSubAgent marks a turn wick posted on a sub-agent's behalf. The
// front-end badges any source that is not the local UI.
const sourceSubAgent = agentpool.SourceSubAgent

// poolSteerer delivers a human take-over message into a running
// sub-agent's session.
type poolSteerer struct {
	pool *agentpool.Pool
}

// SendToChild injects a message as a normal user turn, so the sub-agent
// reacts to it exactly as it would to any instruction — it queues behind
// the in-flight turn rather than interrupting it.
//
// It carries a person's take-over and a peer's inbox alike, so it does
// not mark the message as a person's itself: the caller's ctx says so
// (teamlink.WithPersonMessage, set by the take-over and a person's
// @mention), and WithoutCancel keeps that mark.
func (s poolSteerer) SendToChild(ctx context.Context, childSessionID, agentName, message string) error {
	if s.pool == nil {
		return nil
	}
	// WithoutCancel: ctx is the connector call's (message / take-over),
	// cancelled the moment it answers "sent". A child spawned for this
	// message starts its agent with this ctx, and a cancelled one ends the
	// turn it was woken for before the prompt goes out.
	return s.pool.Send(context.WithoutCancel(ctx), childSessionID, agentName, string(session.OriginUI), "user", message)
}

// poolWaker makes a sub-agent readable-to again after its process has
// exited, so a message sent minutes later still reaches somebody.
type poolWaker struct {
	pool   *agentpool.Pool
	layout agentconfig.Layout
}

// WakeChild reports whether the target can receive a message with its
// memory intact.
//
// It does not spawn: pool.Send already spawns on demand, and the delivery
// that follows this call goes through exactly that path. What this adds is
// the HONESTY check — whether the spawn about to happen will resume the
// child's transcript or start a blank one. A resumed agent answers from
// what it did before; a blank one answers confidently from nothing, and
// the sender cannot tell the two apart without being told.
func (w poolWaker) WakeChild(_ context.Context, childSessionID, agentName string) error {
	if w.resumable(childSessionID, agentName) {
		return nil
	}
	return delegation.ErrContextLost
}

// resumable answers the honesty check itself: will the next spawn of this
// child carry --resume, or start it blank?
//
// Shared with delegation.Service.Resumable so message-and-wake and
// continue cannot disagree about whether a sub-agent still remembers
// anything — two copies of this rule would drift, and the whole value of
// the answer is that it is trustworthy.
func (w poolWaker) resumable(childSessionID, agentName string) bool {
	if w.pool == nil {
		return true
	}
	// Already running: its context is whatever it currently holds.
	for _, a := range w.pool.ActiveSnapshot() {
		if a.SessionID == childSessionID {
			return true
		}
	}
	sess, err := session.Load(w.layout, childSessionID)
	if err != nil {
		return false
	}
	for _, a := range sess.Agents {
		if agentName != "" && a.Name != agentName {
			continue
		}
		if a.CLISessionID != "" {
			return true // the next Send will pass --resume
		}
	}
	return false
}
