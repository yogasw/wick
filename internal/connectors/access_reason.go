package connectors

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

// AccessDenial explains, in words for an agent, why IsVisibleTo refused
// connectorID. It is called only after a refusal, so it never widens
// access; it only splits the old "not found or not accessible" into a
// missing row and a refusal with its reason, so an agent can tell "this
// id is wrong" from "the person who started this turn cannot reach it"
// and does not file access requests for a connector that does not exist.
//
// notFound is true when no such connector row exists.
func (s *Service) AccessDenial(ctx context.Context, connectorID, userID string, userTagIDs []string, isAdmin bool) (reason string, notFound bool) {
	row, err := s.repo.Get(ctx, connectorID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "no connector with this id", true
		}
		return "access check failed: " + err.Error(), false
	}
	scope := AgentScopeFrom(ctx)
	if scope != nil && !scope.AllowConnector(connectorID) {
		return "this agent's access settings do not include this connector (the agent owner changes that in the agent's Settings > Access)", false
	}
	if lv, _, why := callerLevel(ctx, userID, connectorID, false); lv == "off" {
		if why == "" {
			why = "your role has no access to this connector"
		}
		return why, false
	}
	if fs, ok := scope.(AgentFeatureScope); ok && !fs.AllowKey(row.Key) {
		return "this connector type is switched off for this agent", false
	}
	if row.Disabled {
		return "the connector is disabled", false
	}
	if ls, ok := scope.(LendingScope); ok {
		if lender, lent := ls.LentBy(connectorID); lent && lender != "" && lender != userID {
			return "the agent owner lends this connector, but the owner can no longer reach it", false
		}
	}
	if scope != nil {
		return "the person who started this turn cannot reach this connector with their own access, and the agent owner does not lend it. " +
			"An agent runs with the access of whoever triggered the turn, so a connector that worked earlier in this session can be refused now. " +
			"Ask the agent owner to lend it (Settings > Access), or file wick_request_access for this one call", false
	}
	return "your account's tags do not include this connector", false
}

// AccessDeniedMessage is the error text for a refused connector: "<what>
// not found" for a missing row, "<what> not accessible: <reason>"
// otherwise. what names the thing the caller passed ("tool_id",
// "connector").
func (s *Service) AccessDeniedMessage(ctx context.Context, what, connectorID, userID string, userTagIDs []string, isAdmin bool) string {
	reason, notFound := s.AccessDenial(ctx, connectorID, userID, userTagIDs, isAdmin)
	if notFound {
		return what + " not found: " + reason
	}
	return what + " not accessible: " + reason
}
