package snapshot

import "errors"

// Cursor records the last snapshot made visible to this isolated receiver.
// Persist it in the same transaction as the imported application data.
type Cursor struct {
	Scope  Scope
	Digest string
}

// Stage derives the next cursor only after authenticating a snapshot from a
// trusted manifest. It never mutates state or publishes an image. The caller
// must compare-and-swap the original cursor and validate the staged SQLite
// image before publishing. Manifest authentication is implemented by transport.
func Stage(key []byte, approved Scope, expectedDigest string, previous *Cursor, ciphertext []byte) ([]byte, Cursor, error) {
	if len(ciphertext) > maxEnvelope || Digest(ciphertext) != expectedDigest {
		return nil, Cursor{}, errors.New("snapshot digest or size mismatch")
	}
	if previous != nil {
		prior := previous.Scope
		if prior.Workspace != approved.Workspace || prior.Dataset != approved.Dataset || prior.SourceNode != approved.SourceNode {
			return nil, Cursor{}, errors.New("snapshot stream does not match checkpoint")
		}
		if prior.Generation >= approved.Generation {
			return nil, Cursor{}, errors.New("snapshot generation has already been accepted")
		}
		// Every bounded snapshot is a complete image, never a delta. Offline
		// receivers may skip generations but cannot roll back the key epoch.
		if approved.KeyVersion < prior.KeyVersion {
			return nil, Cursor{}, errors.New("snapshot key version has rolled back")
		}
	}
	image, err := Open(key, approved, ciphertext)
	if err != nil {
		return nil, Cursor{}, err
	}
	return image, Cursor{Scope: approved, Digest: expectedDigest}, nil
}
