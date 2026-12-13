package connectors

import (
	"context"
	"errors"
	"fmt"
	"strings"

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
		return what + " not found: " + reason + s.connectorSuggestions(ctx, connectorID, userID, userTagIDs, isAdmin)
	}
	return what + " not accessible: " + reason
}

// maxConnectorSuggestions caps the "did you mean" list of a not-found id.
const maxConnectorSuggestions = 5

// connectorSuggestions turns a wrong connector id into a hint the agent can
// act on in its next call: the connectors the caller can reach whose key or
// label equals what was passed (an agent writing wick_get id:"git") or whose
// id starts like it (a UUID retyped with a few wrong characters). Without it
// the agent pays wick_list plus a read of its spilled output to recover.
// "" when nothing matches or the list cannot be read.
func (s *Service) connectorSuggestions(ctx context.Context, given, userID string, userTagIDs []string, isAdmin bool) string {
	given = strings.TrimSpace(given)
	if given == "" {
		return ""
	}
	rows, err := s.repo.List(ctx)
	if err != nil {
		return ""
	}
	var picks []string
	for _, c := range rows {
		if len(picks) == maxConnectorSuggestions {
			break
		}
		if c.Disabled || !suggestsConnector(given, c.ID, c.Key, c.Label) {
			continue
		}
		if ok, verr := s.IsVisibleTo(ctx, c.ID, userID, userTagIDs, isAdmin); verr != nil || !ok {
			continue
		}
		picks = append(picks, fmt.Sprintf("%s (%s, key %s)", c.ID, c.Label, c.Key))
	}
	if len(picks) == 0 {
		return ""
	}
	return "; did you mean: " + strings.Join(picks, ", ")
}

// suggestsConnector reports whether given plausibly meant the connector
// (id, key, label): the same key or label ignoring case, or an id sharing
// its first 4 characters when given is id-sized. A retyped UUID usually
// keeps the head right and drifts a few characters in (81a97e0f… for
// 81a97be9…), and among a few dozen hex ids 4 shared characters rarely
// match by chance.
func suggestsConnector(given, id, key, label string) bool {
	if strings.EqualFold(given, key) || strings.EqualFold(given, label) {
		return true
	}
	const prefix, idSized = 4, 8
	return len(given) >= idSized && len(id) >= prefix && strings.EqualFold(given[:prefix], id[:prefix])
}
