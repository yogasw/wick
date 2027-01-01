// Package configs manages runtime-editable configuration stored in
// the `configs` table. Adding a new app-level knob is a two-step
// change:
//
//  1. Declare a default in appDefaults() below + add its key constant.
//  2. (Optional) Add a typed accessor on Service — e.g. AppURL(),
//     SessionSecret() — so callers don't juggle strings.
//
// Module-level configs live in each module's Config struct; the
// framework reflects those at boot via entity.StructToConfigs.
//
// Values live in a cache guarded by RWMutex, populated at startup and
// refreshed on every Set() — so hot-reload is transparent to callers.
package configs

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/pkg/connector"
)

// Canonical key constants. Always reference a variable by these rather
// than the string literal — renaming then becomes a one-line change
// the compiler catches everywhere.
const (
	KeyAppName                  = "app_name"
	DefaultAppName              = "Wick Mini Tools"
	KeyAppDescription           = "app_description"
	DefaultAppDescription       = "A lightweight internal tooling platform — build, deploy, and run custom tools for your team in minutes."
	KeyAppURL                   = "app_url"
	KeySSORequired              = "sso_required"
	KeyPasskeyEnabled           = "passkey_enabled"
	KeyPasskeyReverifyHours     = "passkey_reverify_hours"
	KeyPasskeyPeriodicReverify  = "passkey_periodic_reverify"
	KeyPasskeyRequired          = "passkey_required"
	KeyPasskeyLogin             = "passkey_login_enabled"
	KeyPasskeySensitiveRequired = "passkey_sensitive_required"
	KeyAllowedOrigins           = "allowed_origins"
	KeyDNSServers               = "dns_servers"
	KeySessionSecret            = "session_secret"
	KeyAdminPasswordChanged     = "admin_password_changed"
	KeyEncryptionKey            = "encryption_key"
	KeyStartupScript            = "startup_script"
	KeyStartupScriptEnabled     = "startup_script_enabled"
	KeyProfile                  = "profile"
	KeyPluginTestEnabled        = "plugin_test_enabled"
	KeyUISkinsEnabled           = "ui_skins_enabled"
	KeyPluginAutoInstall        = "plugin_auto_install"
	KeyConfigGroupsCollapsed    = "config_groups_collapsed"
	DefaultProfile              = "full"
	KeyFileAllowedFormats       = "file_io.allowed_formats"
	KeyFileMaxBinaryMB          = "file_io.max_binary_mb"
)

// appValidators check an app-level value before it is stored, so a value
// the reader would ignore is refused on the admin page instead.
var appValidators = map[string]func(string) error{
	KeyFileAllowedFormats:       connector.ValidateFileFormats,
	KeySSORequired:              validateAuthBool,
	KeyPasskeyEnabled:           validateAuthBool,
	KeyPasskeyReverifyHours:     validateReverifyHours,
	KeyPasskeyPeriodicReverify:  validateAuthBool,
	KeyPasskeyRequired:          validateAuthBool,
	KeyPasskeyLogin:             validateAuthBool,
	KeyPasskeySensitiveRequired: validateSensitiveRequired,
	KeyFileMaxBinaryMB:          connector.ValidateMaxBinaryMB,
}

// generators maps app-level keys to the function that produces a fresh
// value on first-boot (when the row is missing) and on admin-triggered
// Regenerate(). Keep this tight — only real secrets belong here.
var generators = map[string]func() string{
	KeySessionSecret: generateHex32,
	KeyEncryptionKey: generateHex32,
}

// envOverrides maps app-level keys to env-var names that override the
// DB value at read time. Useful for bootstrap on remote hosts where
// the seeded localhost app_url blocks the admin UI behind its own
// host allowlist — exporting APP_URL lets the operator break in
// without first reaching the UI to flip the row. The admin UI marks
// these rows as read-only while the env var is set so it is obvious
// where the value is coming from.
var envOverrides = map[string]string{
	KeyAppURL:      "APP_URL",
	KeySSORequired: "WICK_SSO_REQUIRED",
	// Host recovery: WICK_PASSKEY_REQUIRED=false lifts the requirement when
	// nobody can enrol (e.g. the app URL lost HTTPS).
	KeyPasskeyRequired: "WICK_PASSKEY_REQUIRED",
	// Host recovery for a lost passkey: WICK_PASSKEY_ENABLED=false switches
	// passkeys off, which lifts re-verification and the requirement.
	KeyPasskeyEnabled: "WICK_PASSKEY_ENABLED",
	KeyAllowedOrigins: "ALLOWED_ORIGINS",
	KeyDNSServers:     "WICK_DNS_SERVERS",
	KeyEncryptionKey:  "WICK_ENC_KEY",
}

// EnvOverrideFor reports the env-var override for a key, if any. Returns
// (envName, value, true) only when the env var is declared in
// envOverrides AND currently set to a non-empty value.
func EnvOverrideFor(key string) (envName, value string, set bool) {
	envName = envOverrides[key]
	if envName == "" {
		return "", "", false
	}
	v := strings.TrimSpace(os.Getenv(envName))
	if v == "" {
		return "", "", false
	}
	return envName, v, true
}

// appDefaults returns the seed rows reconciled into `configs` on every
// boot. Existing rows win — these defaults only fill in what is
// missing. Metadata columns (description, is_secret, required, ...)
// are always refreshed so renaming/retagging never needs a migration.
func appDefaults() []entity.Config {
	return []entity.Config{
		{
			Key:         KeyAppName,
			Type:        "text",
			Value:       DefaultAppName,
			Description: "Display name shown in the browser tab, navbar, login page, and home hero. Change it to rebrand the entire UI in one place.",
		},
		{
			Key:         KeyAppDescription,
			Type:        "text",
			Value:       DefaultAppDescription,
			Description: "Short tagline shown below the app name on the home hero. Describe what this instance is for.",
		},
		{
			Key:         KeyAppURL,
			Type:        "url",
			Value:       "http://localhost:9425",
			Description: "Base URL where this app is reachable. Used to build the OAuth callback URL and other absolute links. Update after moving the app behind a new domain.",
		},
		{Key: KeySSORequired, Type: "bool", Value: "false", Description: "Require SSO for browser sessions; password and standalone passkey login are disabled and older non-SSO sessions are rejected. Configure and test an SSO provider before enabling. WICK_SSO_REQUIRED=false is the host recovery override."},
		{Key: KeyPasskeyEnabled, Type: "bool", Value: "false", Description: "Enable WebAuthn passkeys (HTTPS or localhost): users register them in Profile and verify their session with them. Signing in with a passkey alone is the separate passkey_login_enabled switch. WICK_PASSKEY_ENABLED=false is the host recovery override (for example when the only admin lost their passkey)."},
		{Key: KeyPasskeyLogin, Type: "bool", Value: "false", Description: "Show \"Sign in with passkey\" on the login page (passkey as the only sign-in step). Off by default: passkeys then only verify a session that signed in another way (password, Google, Cloudflare). Needs passkeys enabled; blocked while SSO is required."},
		{Key: KeyPasskeyRequired, Type: "bool", Value: "false", Description: "Require every user to register a passkey. Users without one are sent to Profile › Passkeys until they add one. Only applies while passkeys are enabled. WICK_PASSKEY_REQUIRED=false is the host recovery override."},
		{Key: KeyPasskeySensitiveRequired, Type: "text", Value: "", Description: "Comma-separated sensitive gates requiring enrollment even for accounts without a passkey: webtty, provider-terminal, admin-advanced, admin-policy, plugins. All Admin pages require enrollment when passkeys are enabled; other protected features still verify enrolled accounts."},
		{Key: KeyPasskeyPeriodicReverify, Type: "bool", Value: "true", Description: "Require periodic passkey verification across the entire signed-in session. Turn off to ask only when accessing protected features; passkey enrollment, login and sensitive access checks remain available."},
		{Key: KeyPasskeyReverifyHours, Type: "number", Value: strconv.Itoa(DefaultPasskeyReverifyHours), Description: "Interval for periodic passkey verification (1 to 8760 hours). Default 24. Applies only when periodic verification and passkeys are enabled."},
		{
			Key:         KeyAllowedOrigins,
			Type:        "kvlist",
			Options:     "url",
			Value:       "[]",
			Description: "Extra URLs that may reach the admin/host allowlist beyond app_url. Add one row per origin (e.g. http://192.168.1.42:9425) when you need to open the app from another device on the same network. The ALLOWED_ORIGINS env var (comma-separated) overrides this list — handy for Termux/LAN bootstrap before the admin UI is reachable.",
		},
		{
			Key:         KeyDNSServers,
			Type:        "text",
			Value:       "8.8.8.8,8.8.4.4",
			Hidden:      true,
			Description: "DNS provider for connector plugins on Termux. Defaults to Google DNS. WICK_DNS_SERVERS overrides this value. Restart active plugin processes after changing it.",
		},
		{
			Key:           KeySessionSecret,
			Type:          "text",
			Value:         generateHex32(),
			Description:   "HMAC secret used to sign session cookies. Regenerating invalidates every active session — all users get logged out.",
			IsSecret:      true,
			CanRegenerate: true,
		},
		{
			Key:         KeyAdminPasswordChanged,
			Type:        "bool",
			Value:       "false",
			Description: "Set to true once the default admin password has been changed. Used to show a security warning on startup.",
			Hidden:      true,
		},
		{
			Key:         KeyPluginTestEnabled,
			Type:        "bool",
			Value:       "false",
			Hidden:      true,
			Description: "Allow plugin test requests: a locally built connector plugin (go run / dlv with --run-op) may ask to run against a real instance's config. Each request still needs admin approval on Admin → Plugins → Development mode.",
		},
		{
			Key:         KeyUISkinsEnabled,
			Type:        "bool",
			Value:       "true",
			Description: "Let users install and pick skins (custom stylesheets over a built-in theme) under Account → theme. Turn off to hide every skin at once: pages then use the built-in themes only.",
		},
		{
			Key:         KeyPluginAutoInstall,
			Type:        "bool",
			Value:       "false",
			Description: "Let people who are not admins install tool plugins from the marketplace catalog for themselves, for example through the Plugins connector. The tool stays personal to the person who installed it. Off: only admins can install. Other plugin kinds, and plugins from a URL or file, always need an admin.",
		},
		{
			Key:         KeyConfigGroupsCollapsed,
			Type:        "bool",
			Value:       "true",
			Description: "Config pages: named groups (cards) of a connector, tool or job start collapsed — click a card to open it. The default Configuration card and groups tagged |open stay open.",
		},
		{
			Key:         KeyStartupScriptEnabled,
			Type:        "bool",
			Value:       "false",
			Description: "Run the startup script below in a shell when the server boots. Output is captured to logs/startup-script-YYYY-MM-DD.log. The process is killed when the server stops.",
		},
		{
			Key:         KeyStartupScript,
			Type:        "textarea",
			Value:       "",
			Description: "Shell script run on server boot (sh on Linux/macOS, PowerShell on Windows). Use it to launch a tunnel like `ngrok http 9425` or `cloudflared tunnel run my-tunnel` so the local port stays unexposed. Edit + restart the server (tray menu) to apply.",
			VisibleWhen: "startup_script_enabled:true",
		},
		{
			Key:           KeyEncryptionKey,
			Type:          "text",
			Value:         generateHex32(),
			Description:   "Master key for the encrypted-fields layer (HKDF salt = user_uuid, AES-256-GCM). Regenerating invalidates every wick_enc_ token already issued. Set WICK_ENC_KEY in the environment to override the DB value (vault injection); set WICK_ENC_DISABLE=true to disable encryption entirely.",
			IsSecret:      true,
			CanRegenerate: true,
		},
		{
			Key:         KeyFileAllowedFormats,
			Type:        "text",
			Value:       "",
			Description: "File types (extensions, comma-separated) a connector may write into an agent session's artifacts/ folder, e.g. a Slack file downloaded with read_file. Empty means the built-in list, which follows wick upgrades: " + connector.DefaultFileFormats + ". The text formats csv, tsv, json, ndjson and txt stay allowed whatever this says. Scripts and executables (exe, sh, py, js, php and the like) are always refused. Warning: html, htm and svg are active content that can run script when the file is previewed in a browser, so add them only if you trust every file source. Applies without a restart.",
		},
		{
			Key:         KeyFileMaxBinaryMB,
			Type:        "number",
			Value:       "",
			Description: "Largest file, in MB, a connector may download and write into artifacts/ (Slack read_file refuses bigger files before downloading). Empty means " + strconv.Itoa(connector.DefaultMaxBinaryMB) + ", and " + strconv.Itoa(connector.MaxBinaryMBCeiling) + " is the most allowed. Applies without a restart.",
		},
		{
			Key:         KeyProfile,
			Type:        "text",
			Value:       DefaultProfile,
			Description: "Connector profile this instance registers at boot: full (all builtin connectors), agent (curated subset), or lite (none). Set via `<app> config profile <name>`; takes effect on restart.",
		},
	}
}

// generateHex32 returns 64 hex chars (32 random bytes) — the default
// generator for secret keys.
func generateHex32() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// MaxPasskeyReverifyHours caps the re-verification interval at one year.
const (
	MaxPasskeyReverifyHours     = 8760
	DefaultPasskeyReverifyHours = 24
)

func validateReverifyHours(value string) error {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || n < 1 || n > MaxPasskeyReverifyHours {
		return fmt.Errorf("value must be a whole number of hours between 1 and %d; turn periodic verification off to stop session-wide prompts", MaxPasskeyReverifyHours)
	}
	return nil
}

func validateAuthBool(value string) error {
	if value != "true" && value != "false" {
		return fmt.Errorf("value must be true or false")
	}
	return nil
}

func validateSensitiveRequired(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	for _, v := range strings.Split(raw, ",") {
		switch strings.TrimSpace(v) {
		case "webtty", "provider-terminal", "admin-advanced", "admin-policy", "plugins":
		default:
			return fmt.Errorf("unknown sensitive gate %q", v)
		}
	}
	return nil
}
