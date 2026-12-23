package main

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"time"
)

type joinBootstrapPins struct {
	JoinPublicDER    string `json:"joinPublicDER"`
	OwnerPublicDER   string `json:"ownerPublicDER"`
	ReceiptPublicDER string `json:"receiptPublicDER"`
	RemotePublicDER  string `json:"remotePublicDER"`
}
type joinBootstrapToken struct {
	Decision nodeclient.JoinDecision `json:"decision"`
	Pins     joinBootstrapPins       `json:"pins"`
}

func parseJoinPin(s string) (*ecdsa.PublicKey, []byte, error) {
	if len(s) > 256 {
		return nil, nil, errors.New("invalid join pin")
	}
	b, e := base64.RawURLEncoding.Strict().DecodeString(s)
	if e != nil || base64.RawURLEncoding.EncodeToString(b) != s {
		return nil, nil, errors.New("invalid join pin")
	}
	k, e := x509.ParsePKIXPublicKey(b)
	p, ok := k.(*ecdsa.PublicKey)
	if e != nil || !ok || p.Curve.Params().Name != "P-256" {
		return nil, nil, errors.New("invalid join pin")
	}
	return p, b, nil
}
func verifyJoinBootstrap(t gatePairingToken, now time.Time) error {
	if t.Join == nil {
		return errors.New("missing join bootstrap")
	}
	p := t.Join.Pins
	seen := map[string]bool{}
	var joinPin *ecdsa.PublicKey
	for i, x := range []string{p.JoinPublicDER, p.OwnerPublicDER, p.ReceiptPublicDER, p.RemotePublicDER} {
		if seen[x] {
			return errors.New("join pins not independent")
		}
		seen[x] = true
		q, _, e := parseJoinPin(x)
		if e != nil {
			return e
		}
		if i == 0 {
			joinPin = q
		}
	}
	return nodeclient.VerifyJoinInvitationDecision(t.Join.Decision, joinPin, t.Workspace, t.Ticket, t.ExpiresAt, now)
}
