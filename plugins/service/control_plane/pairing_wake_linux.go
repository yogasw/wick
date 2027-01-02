//go:build linux && !android

package main

import (
	"context"
	"errors"
	"math/rand/v2"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
)

func (c *pairingController) wakeEnabled() bool {
	return c.cfg(cfgPairHeartbeat) == "true" || c.physicalManagesHeartbeat()
}

// Open the enrolled state and obtain the one-use wake capability under the
// same protected lock as all other proof operations. The lock, key material
// and durable counter database are closed before opening the idle socket.
func (c *pairingController) prepareSocketWake(ctx context.Context, s pairingStatus) (*nodeclient.WakeTicket, error) {
	dir, lock, err := nodeState(s.State)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	defer lock.Close()
	keys, err := nodeKeys(s.Credential, s.State)
	if err != nil {
		return nil, err
	}
	defer keys.clear()
	meta, device, err := loadNode(s.State, keys)
	if err != nil {
		return nil, err
	}
	fingerprint, err := nodeclient.Fingerprint(&device.PublicKey)
	if err != nil || fingerprint != s.Fingerprint || meta.Origin != s.Origin || meta.Workspace != s.Workspace {
		return nil, errors.New("wake enrollment changed")
	}
	var enrolled protectedEnrollment
	if nodeReadJSON(filepath.Join(s.State, sessionFile), &enrolled) != nil || enrolled.NodeID != s.NodeID {
		return nil, errors.New("wake enrollment changed")
	}
	client, err := nodeclient.New(meta.Origin, meta.Workspace, c.roots, device)
	if err != nil {
		return nil, err
	}
	db, seq, err := nodeSequences(ctx, s.State, false)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	session, err := client.ResumeSession(keys.session, enrolled.Envelope, nodeclient.SessionIdentity{
		NodeID: enrolled.NodeID, Platform: meta.Platform, Device: &device.PublicKey,
	}, seq)
	if err != nil {
		return nil, err
	}
	return session.PrepareWake(ctx)
}

func (c *pairingController) superviseWake() {
	failures := 0
	for {
		if !c.wakeEnabled() {
			failures = 0
			time.Sleep(time.Minute)
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		c.mu.Lock()
		s := c.inspect(ctx)
		c.mu.Unlock()
		if !s.Enrolled || !s.HeartbeatReady || s.Busy {
			cancel()
			time.Sleep(time.Minute)
			continue
		}
		ticket, err := c.prepareSocketWake(ctx, s)
		cancel()
		delay := time.Minute
		if err == nil {
			started := time.Now()
			c.listenSocketWake(ticket, s)
			if time.Since(started) < time.Minute {
				failures = min(failures+1, 5)
				delay = min(15*time.Minute, time.Minute*time.Duration(1<<failures))
			} else {
				failures = 0
			}
		} else {
			// Older/default-off Gates respond with an ordinary refusal.
			// Keep the signed fallback and avoid repeated ticket attempts.
			delay = 15 * time.Minute
			var limited *nodeclient.GateRateLimit
			if errors.As(err, &limited) {
				delay = max(delay, limited.RetryAfter)
			}
		}
		time.Sleep(delay + time.Duration(rand.Int64N(int64(delay/5+1))))
	}
}

func (c *pairingController) listenSocketWake(ticket *nodeclient.WakeTicket, s pairingStatus) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scope := socketWakeScope(s)
	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				state, cred, _ := c.pairPaths()
				if !c.wakeEnabled() || state != s.State || cred != s.Credential {
					cancel()
					return
				}
				// Same-path re-enrollment must not retain an old socket.
				// A busy protected operation is not evidence of replacement.
				check, stop := context.WithTimeout(ctx, 2*time.Second)
				c.mu.Lock()
				current := c.inspect(check)
				c.mu.Unlock()
				stop()
				if !current.Busy && (!current.Enrolled || socketWakeScope(current) != scope) {
					cancel()
					return
				}
			}
		}
	}()
	_ = ticket.Listen(ctx, func(revision uint64) error {
		c.twoWayWoken.Store(true) // peers committed changes (or other work): pull once
		return c.socketWake.observe(scope, revision)
	})
	c.socketWake.disconnected(scope)
}
