//go:build linux && !android

package main

import (
	"context"
	"errors"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"strings"
	"testing"
	"time"
)

func TestResolveRebaselineCandidateAckNoUnverifiedPropose(t *testing.T) {
	digest := strings.Repeat("a", 64)
	now := int64(100)
	clock := func() time.Time { return time.Unix(now, 0) }
	for _, c := range []struct {
		name, status       string
		lookupErr          bool
		expireDuringLookup bool
		wantPropose        int
		wantOK             bool
	}{
		{"current", "recorded-current", false, false, 0, true}, {"absent", "not-recorded", false, false, 1, true}, {"expired", "recorded-expired", false, false, 0, false}, {"denied", "", true, false, 0, false}, {"expired-race", "recorded-current", false, true, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			now = 100
			calls := 0
			lookup := func(context.Context, []byte) (nodeclient.RebaselineCandidateAck, error) {
				if c.expireDuringLookup {
					now = 200
				}
				if c.lookupErr {
					return nodeclient.RebaselineCandidateAck{}, errors.New("unavailable")
				}
				return nodeclient.RebaselineCandidateAck{Status: c.status, ProposalSHA256: digest}, nil
			}
			propose := func(context.Context, []byte) (nodeclient.RebaselineSourceProposalResult, error) {
				calls++
				return nodeclient.RebaselineSourceProposalResult{ProposalSHA256: digest, Status: "awaiting-owner"}, nil
			}
			got, e := resolveRebaselineCandidateAck(t.Context(), []byte("fixture"), 200, clock, lookup, propose)
			if (e == nil) != c.wantOK || calls != c.wantPropose || e == nil && got.ProposalSHA256 != digest || e != nil && got != (nodeclient.RebaselineSourceProposalResult{}) {
				t.Fatal("wrong acknowledgement disposition", calls, e)
			}
		})
	}
}
