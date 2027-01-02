package mcp

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"

	"github.com/yogasw/wick/internal/accesstoken"
	"github.com/yogasw/wick/internal/connectors"
	"github.com/yogasw/wick/internal/credentialpause"
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/login"
	"github.com/yogasw/wick/internal/mcp/handlers"
)

// userResolver loads a user record by id. login.Service satisfies it
// — kept as an interface so tests can stub.
type userResolver interface {
	GetUserByID(ctx context.Context, id string) (*entity.User, error)
	GetUserFilterTagIDs(ctx context.Context, userID string) []string
}

// oauthValidator is the optional OAuth opaque-token validator. nil
// while the OAuth server isn't wired (Phase C); when present it gets
// every bearer that doesn't carry the wick_pat_ prefix.
//
// Returns user_id on success. Only a recognized, paused credential gets
// dashboard guidance. Other validation failures get a uniform 401.
type oauthValidator interface {
	Authenticate(ctx context.Context, token string) (userID string, err error)
}

// AuthMiddleware extracts the Authorization: Bearer header, routes the
// token to the right validator (PAT vs OAuth), loads the user record
// + filter-tag IDs, and stamps both onto the request context using
// login.WithUser so downstream code reads identity exactly the way it
// does for cookie-authed requests.
//
// Unauth requests get a 401 with WWW-Authenticate pointing at the
// resource-metadata document (RFC 9728), so spec-compliant MCP clients
// can discover the OAuth server and run the auth dance.
type AuthMiddleware struct {
	tokens          *accesstoken.Service
	users           userResolver
	oauth           oauthValidator // optional; nil disables OAuth validation
	resourceMetaURL string         // absolute URL to /.well-known/oauth-protected-resource
	// internalToken authenticates wick's own agent spawns over loopback;
	// matching it grants a synthetic admin principal. Empty = off.
	internalToken string
	// scoped issues per-sub-agent tokens that authenticate as the REAL
	// triggering user with an already-narrowed tag set, instead of the
	// admin principal internalToken grants. Sub-agents must never hold
	// internalToken, or profile tag limits would be bypassed entirely.
	// nil = no sub-agent tokens accepted.
	scoped *ScopedTokens
}

// WithScopedTokens attaches the sub-agent token issuer.
func (m *AuthMiddleware) WithScopedTokens(s *ScopedTokens) *AuthMiddleware {
	m.scoped = s
	return m
}

// WithInternalToken sets the per-boot internal MCP secret agent spawns
// send as their Bearer token to reach the live MCP server over loopback.
func (m *AuthMiddleware) WithInternalToken(token string) *AuthMiddleware {
	m.internalToken = token
	return m
}

// InternalAgentUserID is the id of the synthetic admin principal the per-boot
// internal token maps to. Agent spawns authenticate with that token, so this
// id shows up as the caller's user id for agent MCP calls that don't resolve a
// session owner — per-owner gates (data tables) treat it as an unrestricted
// system principal rather than a real user.
const InternalAgentUserID = "wick-agent-internal"

// internalSystemUser is the synthetic admin principal the internal
// token maps to (full connector visibility, never persisted).
func internalSystemUser() *entity.User {
	return &entity.User{ID: InternalAgentUserID, Name: "wick agent (internal)", Role: entity.RoleAdmin, Approved: true}
}

// NewAuthMiddleware wires the bearer middleware. Pass nil oauth to
// run PAT-only (Phase B); attach later by replacing the field.
func NewAuthMiddleware(tokens *accesstoken.Service, users userResolver, oauth oauthValidator, resourceMetaURL string) *AuthMiddleware {
	return &AuthMiddleware{
		tokens:          tokens,
		users:           users,
		oauth:           oauth,
		resourceMetaURL: resourceMetaURL,
	}
}

// Wrap returns the http.Handler middleware. Apply to /mcp.
func (m *AuthMiddleware) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerFromHeader(r)
		if !ok {
			m.reject(w, "")
			return
		}

		// Sub-agent tokens are checked BEFORE the internal token so a
		// scoped principal can never fall through to the admin branch.
		// These carry the human who triggered the delegation plus a tag
		// set already intersected down to what that human may reach, so
		// downstream tag filtering applies normally.
		if m.scoped != nil && strings.HasPrefix(token, ScopedTokenPrefix) {
			userID, tagIDs, stripAdmin, ok := m.scoped.LookupGrant(token)
			if !ok {
				m.reject(w, "invalid_token")
				return
			}
			user, err := m.users.GetUserByID(r.Context(), userID)
			if err != nil || user == nil || !user.Approved {
				m.reject(w, "invalid_token")
				return
			}
			// Strip admin for a SUB-AGENT: it must be filtered by tags even
			// when the human who triggered it is an administrator, because
			// the profile's narrowing list is the whole point of the scope.
			//
			// A top-level session token is minted with stripAdmin=false: the
			// principal there is the human who is chatting, so demoting them
			// would remove their own admin-only tools while granting no
			// isolation — nothing is being narrowed on their behalf.
			// The credential decides which session this call belongs to.
			// A token that names one WINS over the X-Wick-Session-Id
			// header: the header is sent by the agent process and can be
			// retyped by anything holding the token (a shell inside the
			// workspace, say), while the grant was written by the minter
			// at spawn and never leaves this process.
			//
			// Nothing legitimate disagrees here. A token is minted per
			// spawn for exactly one session — including a sub-agent's,
			// which names its own CHILD session, not its parent's — so
			// the header a provider sends carries the same id anyway. A
			// grant that names no session leaves the header in place, and
			// PAT / OAuth / internal callers have no grant at all, so
			// their header and session_id argument are untouched.
			grantSession, _ := m.scoped.LookupSession(token)

			scopedUser := *user
			ctx := r.Context()
			if grantSession != "" {
				ctx = handlers.WithSessionID(ctx, grantSession)
			}
			if stripAdmin {
				scopedUser.Role = entity.RoleUser
				// Mark the principal as already-narrowed so ownership does
				// not become a second way in behind the profile's back: a
				// sub-agent must not inherit every row its parent created.
				ctx = login.WithScopedUser(ctx, &scopedUser, tagIDs)
			} else {
				ctx = login.WithUser(ctx, &scopedUser, tagIDs)
			}
			serveWithSession(next, w, r, ctx, false)
			return
		}

		if m.internalToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(m.internalToken)) == 1 {
			ctx := login.WithUser(r.Context(), internalSystemUser(), nil)
			ctx = handlers.WithSessionTrustAll(ctx)
			serveWithSession(next, w, r, ctx, true)
			return
		}

		ref, err := m.resolveToken(r.Context(), token)
		if errors.Is(err, credentialpause.ErrPaused) {
			path := credentialpause.ConnectionsPage
			if strings.HasPrefix(token, accesstoken.Prefix) {
				path = credentialpause.TokenPage
			}
			credentialpause.WriteResponse(w, path, false)
			return
		}
		if err != nil {
			m.reject(w, "invalid_token")
			return
		}
		ctx, rejection := m.userContext(r.Context(), ref.user)
		if rejection != "" {
			m.reject(w, rejection)
			return
		}
		ctx = context.WithValue(ctx, bindingKey{}, ref)
		serveWithSession(next, w, r, ctx, false)
	})
}

// serveWithSession dispatches with the session stamped on the context.
// A grant that named one has already put it there; otherwise the wire
// header is used, which is how a provider that predates per-session
// tokens (and the stdio transport) still resolves its session.
// headerTrusted is true only for wick's own internal token; any other
// credential's header is stamped as unverified (see SessionTrusted).
func serveWithSession(next http.Handler, w http.ResponseWriter, r *http.Request, ctx context.Context, headerTrusted bool) {
	if handlers.SessionIDFrom(ctx) == "" {
		if headerTrusted {
			ctx = handlers.WithSessionID(ctx, r.Header.Get(handlers.SessionHeader))
		} else {
			ctx = handlers.WithUnverifiedSessionID(ctx, r.Header.Get(handlers.SessionHeader))
		}
	}
	// A session that belongs to an Agents-app agent reaches only that
	// agent's checklist. Applying a header-named checklist is safe because
	// a scope only takes away — but the LENDING half of it gives, so it is
	// kept only when the caller may use that session (named by their own
	// credential, or theirs). Anyone else gets the checklist without the
	// lend: naming someone else's session narrows, never widens.
	sid := handlers.SessionIDFrom(ctx)
	ctx = withAgentScope(ctx, sid)
	if sid != "" && !handlers.SessionTrusted(ctx, sid) {
		ctx = connectors.WithAgentScope(connectors.WithoutAgentScope(ctx), connectors.WithoutLending(connectors.AgentScopeFrom(ctx)))
	}
	next.ServeHTTP(w, r.WithContext(ctx))
}

// Only AuthMiddleware can establish a credential binding. Never derive it
// from tool arguments, a plugin-supplied owner, or a session header.
type bindingKey struct{}
type binding struct{ user, kind, id string }

type oauthReference interface {
	AuthenticateToken(context.Context, string) (*entity.OAuthToken, error)
	Revalidate(context.Context, string, string) error
}

func (m *AuthMiddleware) resolveToken(ctx context.Context, token string) (binding, error) {
	if strings.HasPrefix(token, accesstoken.Prefix) {
		row, err := m.tokens.AuthenticateToken(ctx, token)
		if err != nil {
			return binding{}, err
		}
		return binding{row.UserID, "pat", row.ID}, nil
	}
	if oauth, ok := m.oauth.(oauthReference); ok {
		row, err := oauth.AuthenticateToken(ctx, token)
		if err != nil {
			return binding{}, err
		}
		return binding{row.UserID, "oauth", row.ID}, nil
	}
	if m.oauth == nil {
		return binding{}, errors.New("no validator for token")
	}
	id, err := m.oauth.Authenticate(ctx, token)
	return binding{user: id}, err
}

func (m *AuthMiddleware) recheck(ctx context.Context, b binding) bool {
	switch b.kind {
	case "pat":
		return m.tokens != nil && m.tokens.Revalidate(ctx, b.id, b.user) == nil
	case "oauth":
		oauth, ok := m.oauth.(oauthReference)
		return ok && oauth.Revalidate(ctx, b.id, b.user) == nil
	}
	return false
}

// userContext resolves the current approval and filter tags for both HTTP
// and delegated calls. Only the original HTTP request gets an issuer binding.
func (m *AuthMiddleware) userContext(ctx context.Context, id string) (context.Context, string) {
	user, err := m.users.GetUserByID(ctx, id)
	if err != nil || user == nil || user.ID != id || id == "" {
		return ctx, "invalid_token"
	}
	if !user.Approved {
		return ctx, "insufficient_scope"
	}
	tags := m.users.GetUserFilterTagIDs(ctx, id)
	return login.WithUser(ctx, user, tags), ""
}

// reject writes a 401 with the WWW-Authenticate challenge per RFC
// 6750 + RFC 9728. errKind is one of "" (no token), "invalid_token",
// "insufficient_scope". Body is short text — clients read the header.
func (m *AuthMiddleware) reject(w http.ResponseWriter, errKind string) {
	challenge := `Bearer realm="wick"`
	if m.resourceMetaURL != "" {
		challenge += `, resource_metadata="` + m.resourceMetaURL + `"`
	}
	if errKind != "" {
		challenge += `, error="` + errKind + `"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte("unauthorized"))
}

// bearerFromHeader returns the token portion of an Authorization:
// Bearer header. Treats whitespace tolerantly; rejects any other
// scheme.
func bearerFromHeader(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", false
	}
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return "", false
	}
	tok := strings.TrimSpace(h[len(prefix):])
	if tok == "" {
		return "", false
	}
	return tok, true
}
