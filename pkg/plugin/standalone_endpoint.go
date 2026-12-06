package plugin

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
)

var mcpRoute = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)

func validMCPPath(path string) bool {
	return mcpRoute.MatchString(path) && path != "/oauth" && !strings.HasPrefix(path, "/oauth/")
}

// Limit credential headers to fields under the client's control. In particular,
// proxy-populated routing and forwarding headers cannot authenticate a client.
func parseMCPHeader(raw string) (string, string, error) {
	name, value, ok := strings.Cut(raw, "=")
	name = http.CanonicalHeaderKey(name)
	if name == "Authorization" {
		var bearer bool
		value, bearer = strings.CutPrefix(value, "Bearer ")
		ok = ok && bearer
	}
	if !ok || (name != "X-Api-Key" && name != "Authorization") || validateBearerToken(value) != nil {
		return "", "", errors.New("--header expects X-API-Key=VALUE or Authorization=Bearer TOKEN")
	}
	return name, value, nil
}
