package portability

import "time"

type RefreshStatus string

const (
	RefreshUnavailable             RefreshStatus = "unavailable"
	RefreshReady                   RefreshStatus = "ready"
	RefreshInProgress              RefreshStatus = "refresh_in_progress"
	RefreshReauthorizationRequired RefreshStatus = "reauthorization_required"
	RefreshRevoked                 RefreshStatus = "revoked"
)

// Status exposes a non-secret owner-facing state without changing replay
// fences or granting a node permission to refresh.
func (s RefreshState) Status(now time.Time) RefreshStatus {
	switch {
	case s.Revoked:
		return RefreshRevoked
	case now.IsZero() || s.LineageID == "" || s.OwnerNode == "":
		return RefreshUnavailable
	case s.Current == nil:
		return RefreshReady
	case !now.Before(s.Current.Deadline):
		return RefreshReauthorizationRequired
	default:
		return RefreshInProgress
	}
}
