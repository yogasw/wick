// Package sso manages SSO provider credentials (Google OAuth and Cloudflare Access).
// Credentials live in the `sso_providers` table and are cached in
// memory after Bootstrap — lookups don't touch the DB. Saving a
// provider via the admin UI refreshes the cache, so OAuth wiring
// reflects changes without restarting the server.
//
// The callback URL is never stored. It's derived from
// configs.Service.AppURL() + "/auth/callback" every time the oauth2
// config is built.
package sso

import (
	"context"
	"fmt"
	"github.com/yogasw/wick/internal/entity"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"gorm.io/gorm"
)

// CallbackPath is the relative path the OAuth redirect lands on.
// Kept as a package constant so the admin UI and login handler agree
// on the same suffix.
const CallbackPath = "/auth/callback"

type Service struct {
	repo  *repo
	mu    sync.RWMutex
	cache map[string]entity.SSOProvider
}

func NewService(db *gorm.DB) *Service {
	return &Service{
		repo:  newRepo(db),
		cache: make(map[string]entity.SSOProvider),
	}
}

// Bootstrap ensures every known provider has at least an empty row and
// populates the cache. Call once at startup.
func (s *Service) Bootstrap(ctx context.Context) error {
	// Seed the provider rows we care about. New providers get added
	// here as we support them.
	for _, provider := range []string{entity.SSOProviderGoogle, entity.SSOProviderCloudflare} {
		if err := s.repo.EnsureProvider(ctx, provider); err != nil {
			return fmt.Errorf("ensure provider %s: %w", provider, err)
		}
	}
	return s.reloadCache(ctx)
}

// reloadCache pulls every provider row from the DB into the in-memory
// cache. Called on Bootstrap and after every Update.
func (s *Service) reloadCache(ctx context.Context) error {
	rows, err := s.repo.ListAll(ctx)
	if err != nil {
		return err
	}
	fresh := make(map[string]entity.SSOProvider, len(rows))
	for _, r := range rows {
		fresh[r.Provider] = r
	}
	s.mu.Lock()
	s.cache = fresh
	s.mu.Unlock()
	return nil
}

// List returns every provider row, sorted by provider name. Used by
// the admin UI.
func (s *Service) List() []entity.SSOProvider {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]entity.SSOProvider, 0, len(s.cache))
	// Iterate in a stable order — follow the seed list above.
	for _, provider := range []string{entity.SSOProviderGoogle, entity.SSOProviderCloudflare} {
		if p, ok := s.cache[provider]; ok {
			out = append(out, p)
		}
	}
	return out
}

// Get returns the cached row for a provider, or (zero, false) if the
// provider was never bootstrapped.
func (s *Service) Get(provider string) (entity.SSOProvider, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.cache[provider]
	return p, ok
}

// AnyEnabled reports whether at least one provider has Enabled=true
// and valid configuration.
func (s *Service) AnyEnabled() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.cache {
		if providerEnabled(p) {
			return true
		}
	}
	return false
}

// UpdateInput is the editable part of a provider row.
type UpdateInput struct {
	ClientID             string
	ClientSecret         string
	CloudflareTeamDomain string
	CloudflareAudience   string
	Enabled              bool
	// AllowedDomains: comma-separated; empty = any domain may sign in.
	AllowedDomains string
	// AutoApproveDomains: comma-separated; empty = nobody is auto-approved.
	AutoApproveDomains string
	// AutoApproveTags: comma-separated tag ids given on auto-approval.
	AutoApproveTags string
	// DisableAutoRegister refuses sign-in for emails with no account yet.
	DisableAutoRegister bool
}

// Update writes new settings for a provider and refreshes the cache.
func (s *Service) Update(ctx context.Context, provider string, in UpdateInput) error {
	if provider != entity.SSOProviderGoogle && provider != entity.SSOProviderCloudflare {
		return fmt.Errorf("unknown SSO provider")
	}
	if provider == entity.SSOProviderCloudflare {
		in.DisableAutoRegister = true
		in.AutoApproveDomains = ""
		in.AutoApproveTags = ""
		in.CloudflareTeamDomain = strings.TrimSpace(in.CloudflareTeamDomain)
		in.CloudflareAudience = strings.TrimSpace(in.CloudflareAudience)
		if in.Enabled && (!validCloudflareTeam(in.CloudflareTeamDomain) || !validCloudflareAudience(in.CloudflareAudience)) {
			return fmt.Errorf("Cloudflare Access requires an HTTPS team domain and application AUD tag")
		}
	}
	in.AllowedDomains = normalizeDomains(in.AllowedDomains)
	in.AutoApproveDomains = normalizeDomains(in.AutoApproveDomains)
	in.AutoApproveTags = normalizeIDs(in.AutoApproveTags)
	if err := s.repo.Update(ctx, provider, in); err != nil {
		return err
	}
	return s.reloadCache(ctx)
}

// IsEmailAllowed reports whether an email's domain is permitted to sign
// in through this provider. Empty AllowedDomains means no restriction.
// Returns false for malformed emails.
func (s *Service) IsEmailAllowed(provider, email string) bool {
	p, ok := s.Get(provider)
	if !ok {
		return false
	}
	if p.AllowedDomains == "" {
		return true
	}
	return domainListed(p.AllowedDomains, email)
}

// SignupPolicy is what a provider decides about an account at sign-in.
type SignupPolicy struct {
	// AllowCreate: an email with no account may get one (pending or not).
	AllowCreate bool
	// AutoApprove: the account is approved without an admin.
	AutoApprove bool
	// Tags: comma-separated tag ids to give the account when this policy
	// approves it. Empty unless AutoApprove.
	Tags string
}

// SignupPolicy reports how a sign-in through provider treats email. An
// unknown provider allows nothing.
func (s *Service) SignupPolicy(provider, email string) SignupPolicy {
	p, ok := s.Get(provider)
	if !ok {
		return SignupPolicy{}
	}
	out := SignupPolicy{
		AllowCreate: !p.DisableAutoRegister,
		AutoApprove: p.AutoApproveDomains != "" && domainListed(p.AutoApproveDomains, email),
	}
	if out.AutoApprove {
		out.Tags = p.AutoApproveTags
	}
	return out
}

// normalizeIDs trims, de-duplicates and re-joins a comma-separated id list,
// keeping the first-seen order.
func normalizeIDs(raw string) string {
	seen := map[string]bool{}
	out := []string{}
	for _, id := range strings.Split(raw, ",") {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return strings.Join(out, ",")
}

// emailDomain returns the lowercased domain of email, or "" when malformed.
func emailDomain(email string) string {
	at := strings.LastIndex(email, "@")
	if at <= 0 || at == len(email)-1 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(email[at+1:]))
}

// domainListed reports whether email's domain is an entry of the
// comma-separated list. Matching is exact (no subdomains) and
// case-insensitive.
func domainListed(list, email string) bool {
	domain := emailDomain(email)
	if domain == "" {
		return false
	}
	for _, d := range strings.Split(list, ",") {
		if strings.ToLower(strings.TrimSpace(d)) == domain {
			return true
		}
	}
	return false
}

// normalizeDomains trims whitespace around each entry, lowercases it,
// and drops empty ones. Keeps the stored value canonical so matching
// doesn't need to re-parse on every login.
func normalizeDomains(raw string) string {
	parts := strings.Split(raw, ",")
	out := parts[:0]
	for _, p := range parts {
		p = strings.ToLower(strings.TrimSpace(p))
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, ",")
}

// OAuthConfig builds the oauth2.Config for a provider, with the
// callback URL derived from appURL. Returns (nil, false) if the
// provider isn't configured or isn't enabled — callers should treat
// that as "Google login disabled".
func (s *Service) OAuthConfig(provider, appURL string) (*oauth2.Config, bool) {
	p, ok := s.Get(provider)
	if !ok || !p.Enabled || p.ClientID == "" || p.ClientSecret == "" {
		return nil, false
	}
	switch provider {
	case entity.SSOProviderGoogle:
		return &oauth2.Config{
			ClientID:     p.ClientID,
			ClientSecret: p.ClientSecret,
			RedirectURL:  appURL + CallbackPath,
			Scopes:       []string{"openid", "email", "profile"},
			Endpoint:     google.Endpoint,
		}, true
	default:
		return nil, false
	}
}
