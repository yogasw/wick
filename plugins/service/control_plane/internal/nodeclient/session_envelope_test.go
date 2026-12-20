package nodeclient

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestProtectedSessionDoesNotCrossProvisioningScope(t *testing.T) {
	key := bytes.Repeat([]byte{37}, 32)
	c, err := NewLegacyStaging("https://management.invalid", "lab", nil)
	if err != nil {
		t.Fatal(err)
	}
	device, other := newKey(t), newKey(t)
	fp, err := Fingerprint(&device.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	s := &Session{client: c, nodeID: "node-1", platform: "linux", fingerprint: fp, token: tokenOfByte(73), seq: new(fakeSequence)}
	id := SessionIdentity{NodeID: s.nodeID, Platform: s.platform, Device: &device.PublicKey}
	blob, err := s.SealSession(key)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.SealSession(key)
	if err != nil || bytes.Equal(blob, second) || bytes.Contains(blob, []byte(s.token)) {
		t.Fatal("envelope not randomized or unexpectedly exposes credential")
	}
	resumed, err := c.ResumeSession(key, blob, id, s.seq)
	if err != nil || resumed.token != s.token || strings.Contains(fmt.Sprintf("%#v", resumed), s.token) {
		t.Fatal("invalid protected session round trip")
	}
	fail := func(cl *Client, k, b []byte, identity SessionIdentity) {
		t.Helper()
		if got, err := cl.ResumeSession(k, b, identity, s.seq); got != nil || !errors.Is(err, errSessionEnvelope) {
			t.Fatal("mismatched protected session accepted")
		}
	}
	c2, _ := NewLegacyStaging("https://other.invalid", "lab", nil)
	c3, _ := NewLegacyStaging("https://management.invalid", "other", nil)
	fail(c2, key, blob, id)
	fail(c3, key, blob, id)
	wrong := id
	wrong.NodeID = "node-2"
	fail(c, key, blob, wrong)
	wrong = id
	wrong.Platform = "android"
	fail(c, key, blob, wrong)
	wrong = id
	wrong.Device = &other.PublicKey
	fail(c, key, blob, wrong)
	fail(c, bytes.Repeat([]byte{38}, 32), blob, id)
	mod := bytes.Clone(blob)
	mod[len(mod)-1] ^= 1
	fail(c, key, mod, id)
	fail(c, key, blob[:len(blob)-1], id)
}
