// Package credentialpause defines the profile's inactivity policy and the
// safe response for a recognized credential that is temporarily paused.
package credentialpause

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/entity"
)

const (
	// TokenPage is the dashboard for personal access tokens.
	TokenPage = "/profile/tokens"
	// ConnectionsPage is the dashboard for OAuth grants.
	ConnectionsPage = "/profile/connections"
	// Code is the machine-readable paused-credential response.
	Code = "credential_paused"
)

// ErrPaused is returned only after recognizing the supplied credential.
var ErrPaused = errors.New("credential paused")

// Status explains whether a credential is paused and what triggered it.
type Status string

const (
	// Manual is an explicit pause that only Resume clears.
	Manual Status = "Paused"
	// Idle is an automatic pause under the profile's inactivity policy.
	Idle Status = "Paused · inactive"
)

// Evaluate applies the current policy using the most recent creation, use
// or resume as the idle baseline. Resuming does not fabricate a usage event.
func Evaluate(now, createdAt time.Time, lastUsedAt, pausedAt, resumedAt *time.Time, idleDays int) Status {
	if pausedAt != nil {
		return Manual
	}
	if idleDays == 0 {
		return ""
	}
	baseline := createdAt
	for _, t := range []*time.Time{lastUsedAt, resumedAt} {
		if t != nil && t.After(baseline) {
			baseline = *t
		}
	}
	if !baseline.After(now.Add(-time.Duration(idleDays) * 24 * time.Hour)) {
		return Idle
	}
	return ""
}

// IdleDays reads the policy without loading the user's password or metadata.
func IdleDays(ctx context.Context, db *gorm.DB, userID string) (int, error) {
	user := entity.User{}
	err := db.WithContext(ctx).Select("credential_idle_days").Where("id = ?", userID).Take(&user).Error
	return user.EffectiveCredentialIdleDays(), err
}

// Message directs the caller to a fixed, signed-in dashboard.
func Message(path string) string {
	return "Credential paused. Ask the credential owner to sign in to the Wick dashboard at " + path + " and select Resume before retrying."
}

// WriteResponse returns guidance without account or credential identifiers.
// OAuth token exchanges use a retryable response to preserve the refresh token.
func WriteResponse(w http.ResponseWriter, path string, tokenExchange bool) {
	status, code := http.StatusForbidden, Code
	if tokenExchange {
		status, code = http.StatusServiceUnavailable, "temporarily_unavailable"
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":             code,
		"code":              Code,
		"error_description": Message(path),
		"resume_url":        path,
	})
}
