# Narrow OIDC evidence for owner reauthorization

Use only with a provider profile that supplies an authenticated RS256 ID
token from a pinned issuer, an independently trusted RSA signing key lookup,
the existing provider subject, exactly one expected client audience and the
server-stored nonce. Proof requires expiration and a recent issue time;
unsupported key metadata, wrong identities and missing trust fail closed.

If an access token will be used or stored, pass it to the verifier. RS256
requires a correct SHA-256 at_hash for the exact access token. A successful
identity-only result cannot authorize storing an access or refresh token.
Refresh-token provenance still belongs to the trusted exchange adapter.

The verified issuer/subject/client evidence is suitable for matching against
the one-use receipt's independently authorized binding. It does not by
itself authenticate the Wick principal, authorize a destination connector,
verify an OAuth callback, or perform upstream token exchange. No route,
network key fetch, production provider wiring, or live keys are included.
