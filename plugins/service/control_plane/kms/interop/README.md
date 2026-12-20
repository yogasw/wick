# Local X-Wing wire-compatibility fixture
Use Go 1.26+ and Node 24. Run `npm ci && npm test` in this directory.
This fixture generates fresh synthetic keys and streams test vectors through
pipes. Do not use real keys or write fixture vectors into the repository.
Go and local Workerd exercise base-mode ML-KEM768/X25519 (X-Wing, ID 0x647a),
HKDF-SHA256 and AES-256-GCM with both exact Wick deployment-key contexts.
Wrong context, wrong recipient, and modified ciphertext must fail both ways.

This is wire-compatibility evidence only. The JS X-Wing dependency is
experimental; production Workers API compatibility and resource limits are
unverified. It does not implement approval verification, session binding, key
custody, or a remote unlock. No deploy command or external key service is used.
