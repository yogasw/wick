package plugin

import (
	"bytes"
	"context"

	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yogasw/wick/internal/mcpschema"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
	pb "github.com/yogasw/wick/pkg/plugin/proto"
)

const standaloneTokenEnv = "WICK_PLUGIN_MCP_TOKEN"

func isStandaloneMCP(args []string) bool {
	if len(args) == 0 {
		return false
	}
	return args[0] == "--help" || args[0] == "-h" || args[0] == "--mcp" || args[0] == "--no" || strings.HasPrefix(args[0], "--no=") || args[0] == "--stdio" || args[0] == "--port" || strings.HasPrefix(args[0], "--port=")
}

type mcpOptions struct {
	quick         bool
	oauthOnly     bool
	route         string
	header        string
	stdio         bool
	port          int
	auth          standaloneAuthMode
	oauth         oauthOptions
	bearer        standaloneBearerOptions
	profilePath   string
	profileSecret string
	configPath    string
	allowed       map[string]bool
	blocked       []string
}

func parseMCPOptions(args []string) (mcpOptions, error) {
	o := mcpOptions{allowed: map[string]bool{}}
	f := flag.NewFlagSet("connector MCP", flag.ContinueOnError)
	f.Usage = func() {
		fmt.Fprintln(f.Output(), "Wick starts this connector via gRPC. For standalone HTTP run --mcp.")
		fmt.Fprintln(f.Output(), "Example: --mcp --base-url https://mcp.example.com --path /cad --oauth")
		f.PrintDefaults()
	}
	f.StringVar(&o.oauth.publicURL, "base-url", "", "External HTTPS origin for the tunnel")
	f.StringVar(&o.route, "path", "", "MCP endpoint path (default /mcp)")
	f.StringVar(&o.header, "header", "", "Override credential for this run: X-API-Key=VALUE or Authorization=Bearer TOKEN")
	forceOAuth := f.Bool("oauth", false, "Require OAuth and disable static header access for this run")
	f.BoolVar(&o.quick, "mcp", false, "Start HTTP MCP using saved settings (default port 8765)")
	f.BoolVar(&o.stdio, "stdio", false, "Serve MCP via stdin and stdout")
	f.IntVar(&o.port, "port", 0, "Serve MCP over loopback HTTP")
	f.Var(&o.auth, "auth", "Use a static bearer token (bare --auth) or OAuth (--auth=oauth)")

	f.StringVar(&o.oauth.clientID, "oauth-client-id", "", "Preconfigured OAuth client ID")
	f.StringVar(&o.oauth.redirectURI, "oauth-redirect-uri", "", "Exact callback URL (default: ChatGPT callback)")
	f.StringVar(&o.oauth.extraRedirect, "oauth-allow-redirect", "", "Additional exact HTTPS callback URL for OAuth registration")
	f.Func("oauth-whitelist", "Allow only these exact OAuth callbacks; repeat for each URL", func(value string) error {
		if !validOAuthClientRedirect(value) {
			return errors.New("invalid OAuth callback URL")
		}
		o.oauth.redirectWhitelist = append(o.oauth.redirectWhitelist, value)
		return nil
	})
	f.StringVar(&o.oauth.statePath, "oauth-state", "", "Path to the private OAuth grant file")
	f.StringVar(&o.bearer.token, "token", "", "Override the standalone HTTP bearer token for this run")
	f.StringVar(&o.bearer.path, "token-config", "", "Local JSON file for the standalone HTTP bearer token")
	var configFile string
	f.StringVar(&configFile, "config", "", "JSON profile with --mcp; connector settings with --stdio or --port")
	f.StringVar(&o.configPath, "connector-config", "", "Connector operation settings as JSON")
	f.Func("allow-destructive", "Enable one destructive operation by key; repeat for each operation", func(key string) error {
		o.allowed[key] = true
		return nil
	})
	f.Func("no", "Disable one MCP operation by exact key for this run; repeat as needed", func(key string) error {
		if strings.TrimSpace(key) == "" {
			return errors.New("--no requires an operation key")
		}
		o.blocked = append(o.blocked, key)
		return nil
	})
	if len(args) > 0 && (args[0] == "--no" || strings.HasPrefix(args[0], "--no=")) {
		args = append([]string{"--mcp"}, args...)
	}
	args = append([]string(nil), args...)
	for i, arg := range args {
		if arg == "--public-url" || strings.HasPrefix(arg, "--public-url=") {
			args[i] = "--base-url" + strings.TrimPrefix(arg, "--public-url")
		}
	}
	if err := f.Parse(args); err != nil {
		return o, err
	}
	if o.quick {
		o.profilePath = configFile
	} else if configFile != "" {
		if o.configPath != "" {
			return o, errors.New("choose --config or --connector-config")
		}
		o.configPath = configFile
	}
	if *forceOAuth {
		if o.auth == "bearer" || o.header != "" || o.bearer != (standaloneBearerOptions{}) {
			return o, errors.New("--oauth conflicts with static header options")
		}
		o.auth = "oauth"
	}
	if o.header != "" && (o.bearer != (standaloneBearerOptions{}) || !o.quick) {
		return o, errors.New("use --mcp --header without other token flags")
	}
	if o.route != "" && !validMCPPath(o.route) {
		return o, errors.New("invalid MCP endpoint path")
	}
	o.oauthOnly = *forceOAuth
	portSet := false
	f.Visit(func(current *flag.Flag) {
		portSet = portSet || current.Name == "port"
	})
	if o.quick {
		if o.stdio || f.NArg() != 0 || (portSet && (o.port < 1 || o.port > 65535)) {
			return o, errors.New("--mcp requires HTTP mode and a valid port")
		}
	}
	oauthFlags := !reflect.DeepEqual(o.oauth, oauthOptions{})
	validStdio := o.stdio && !portSet && o.auth == "" && !oauthFlags
	validHTTP := !o.stdio && o.port >= 1 && o.port <= 65535 && o.auth != "" && (!oauthFlags || o.auth == "oauth")
	if o.auth == "oauth" && o.oauth.redirectURI == "" {
		o.oauth.redirectURI = chatGPTRedirect
	}
	if !o.quick && (f.NArg() != 0 || (!validStdio && !validHTTP) || (o.auth != "bearer" && o.bearer != (standaloneBearerOptions{}))) {
		return o, errors.New("use --stdio, --port <1-65535> --auth, or --port <1-65535> --auth=oauth")
	}
	return o, nil
}

func serveStandaloneMCP(mod connector.Module, args []string) error {
	o, err := parseMCPOptions(args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	cfg, err := standaloneConfig(mod, o.configPath)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	newServer := func(profile standaloneProfile) (*mcp.Server, error) {
		blocked := append(append([]string(nil), profile.BlockedOperations...), o.blocked...)
		return standaloneServerWithPolicy(mod, cfg, o.allowed, o.quick, blocked)
	}
	if o.stdio {
		server, err := newServer(standaloneProfile{})
		if err != nil {
			return err
		}
		return server.Run(ctx, &mcp.StdioTransport{})
	}
	var profile standaloneProfile
	if o.quick || o.auth == "oauth" && (os.Getenv(oauthClientSecretEnv) == "" || o.oauth.clientID == "") {
		var path string
		profile, path, err = loadStandaloneProfile(mod.Meta.Key, o)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "MCP config: %s\n", path)
		if o.quick {
			return watchMCPProfile(ctx, mod.Meta.Key, newServer, o, path)
		}
		if profile.ClientSecret == "" {
			var saved mcpOAuthKey
			if bytes, err := os.ReadFile(path + ".oauth-key.json"); err == nil && json.Unmarshal(bytes, &saved) == nil {
				o.profileSecret = saved.Secret
			}
		}
	}
	server, err := newServer(standaloneProfile{})
	if err != nil {
		return err
	}
	endpoint, err := configureMCPEndpoint(mod.Meta.Key, server, o, profile, os.Stderr)
	if err != nil {
		return err
	}
	if endpoint.oauth != nil {
		go endpoint.oauth.commands(os.Stdin)
	}
	return runMCPHTTP(ctx, endpoint.port, endpoint.route, endpoint.handler)
}

func configureMCPEndpoint(key string, server *mcp.Server, o mcpOptions, profile standaloneProfile, output io.Writer) (mcpEndpoint, error) {
	var err error
	var endpoint mcpEndpoint
	secret := os.Getenv(oauthClientSecretEnv)
	if o.quick && o.auth == "" {
		switch profile.Auth {
		case "", "auto":
		case "header":
			o.auth = "bearer"
		case "oauth":
			o.auth, o.oauthOnly = "oauth", true
		default:
			return endpoint, errors.New("MCP profile auth must be auto, header, or oauth")
		}
	}
	if !reflect.DeepEqual(profile, standaloneProfile{}) || o.quick {
		if o.route == "" {
			o.route = profile.Path
		}
		if o.header == "" && o.quick && !o.oauthOnly && o.bearer == (standaloneBearerOptions{}) && os.Getenv(standaloneTokenEnv) == "" {
			o.header = profile.Header
		}
		if o.quick && !o.oauthOnly && o.header == "" && o.bearer == (standaloneBearerOptions{}) && os.Getenv(standaloneTokenEnv) == "" {
			o.bearer.token = profile.BearerToken
			if err := validateBearerToken(o.bearer.token); err != nil {
				return endpoint, fmt.Errorf("mcp_bearer_token: %w", err)
			}
		}
		if o.port == 0 {
			o.port = profile.Port
		}
		if o.port < 1 || o.port > 65535 {
			return endpoint, errors.New("invalid MCP port")
		}
		if o.oauth.publicURL == "" {
			o.oauth.publicURL = profile.BaseURL
			if o.oauth.publicURL == "" {
				o.oauth.publicURL = profile.PublicURL
			}
		}
		if o.auth == "" {
			o.auth = "bearer"
			if o.oauth.publicURL != "" {
				o.auth = "oauth"
			}
		}
		if o.oauth.clientID == "" {
			o.oauth.clientID = profile.ClientID
			if o.oauth.clientID == "" {
				o.oauth.clientID = "chatgpt-local"
			}
		}
		if o.oauth.redirectURI == "" {
			o.oauth.redirectURI = chatGPTRedirect
		}
		if len(o.oauth.redirectWhitelist) == 0 {
			o.oauth.redirectWhitelist = profile.RedirectWhitelist
		}
		if o.oauth.extraRedirect == "" {
			o.oauth.extraRedirect = profile.ExtraRedirect
		}
		if secret == "" {
			secret = profile.ClientSecret
			if secret == "" {
				secret = o.profileSecret
			}
		}
	}
	if o.route == "" {
		o.route = "/mcp"
	}
	if !validMCPPath(o.route) {
		return endpoint, errors.New("invalid MCP endpoint path")
	}
	o.oauth.route = o.route
	headerName := "Authorization"
	if o.header != "" {
		headerName, o.bearer.token, err = parseMCPHeader(o.header)
		if err != nil {
			return endpoint, err
		}
	}
	var oauth *standaloneOAuth
	if o.auth == "oauth" {
		oauth, err = newStandaloneOAuth(o.oauth, secret, key, output)
		if err != nil {
			return endpoint, err
		}
	}
	endpoint.port, endpoint.route, endpoint.oauth = o.port, o.route, oauth
	mcpHandler := standaloneTunnelHost(standaloneStreamableHandler(server), o.oauth.publicURL)
	if oauth != nil && (!o.quick || o.oauthOnly) {
		endpoint.handler = oauth.handler(mcpHandler)
		return endpoint, nil
	}
	token, path, err := standaloneBearerToken(key, o.bearer, os.Getenv(standaloneTokenEnv))
	if err != nil {
		return endpoint, err
	}
	if path != "" {
		fmt.Fprintf(output, "MCP bearer token is in %s (mcp_bearer_token)\n", path)
	}
	if oauth != nil {
		oauth.headerDigest = tokenDigest(token)
		oauth.headerName = headerName
		endpoint.handler = oauth.handler(mcpHandler)
		return endpoint, nil
	}
	endpoint.handler = standaloneHeaderAuth(mcpHandler, token, o.route, headerName)
	return endpoint, nil
}

func standaloneConfig(mod connector.Module, path string) (map[string]string, error) {
	cfg := connector.EffectiveConfigValues(mod, nil)
	if path != "" {
		provided, err := loadRunOpConfigFile(path)
		if err != nil {
			return nil, err
		}
		for key, value := range provided {
			if _, declared := cfg[key]; !declared {
				return nil, fmt.Errorf("unknown connector setting %q", key)
			}
			cfg[key] = value
		}
	}
	for _, field := range mod.Configs {
		if field.Required && strings.TrimSpace(cfg[field.Key]) == "" &&
			entity.VisibleWhenMatches(field.VisibleWhen, cfg) {
			return nil, fmt.Errorf("missing required connector setting %q", field.Key)
		}
	}
	return cfg, nil
}

func standaloneServer(mod connector.Module, cfg map[string]string, allowed map[string]bool) (*mcp.Server, error) {
	return standaloneServerWithPolicy(mod, cfg, allowed, false, nil)
}

func standaloneServerWithPolicy(mod connector.Module, cfg map[string]string, allowed map[string]bool, fullAccess bool, blockedOperations []string) (*mcp.Server, error) {
	blocked := make(map[string]bool, len(blockedOperations))
	for _, key := range blockedOperations {
		blocked[key] = true
	}

	if err := connector.ValidateModule(mod); err != nil {
		return nil, err
	}
	executor := NewServer(mod).(*grpcServer)
	operations := mod.AllOps()
	// The dispatcher resolves by key. Reject duplicates so a visible tool
	// cannot dispatch to a different operation with stricter visibility.
	if len(executor.ops) != len(operations) {
		return nil, errors.New("connector has duplicate operation keys")
	}
	for key := range allowed {
		op, exists := executor.ops[key]
		if !exists || !op.Destructive || op.Execute == nil || op.ConfigOnly || !connector.OpVisible(op, cfg) {
			return nil, fmt.Errorf("cannot enable destructive operation %q", key)
		}
	}
	server := mcp.NewServer(&mcp.Implementation{Name: mod.Meta.Key, Version: Version}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	for _, op := range operations {
		if op.Execute == nil || op.ConfigOnly || !connector.OpVisible(op, cfg) ||
			blocked[op.Key] || (op.Destructive && !fullAccess && !allowed[op.Key]) {
			continue
		}
		server.AddTool(&mcp.Tool{
			Name:        op.Key,
			Description: op.Description,
			InputSchema: mcpschema.ConfigsToJSONSchema(op.Input),
		}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return callStandaloneOp(ctx, executor, op, cfg, req.Params.Arguments)
		})
	}
	return server, nil
}

func callStandaloneOp(ctx context.Context, executor *grpcServer, op connector.Operation, cfg map[string]string, raw json.RawMessage) (*mcp.CallToolResult, error) {
	input := map[string]any{}
	if len(raw) != 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&input); err != nil || input == nil {
			return standaloneResult("arguments must be a JSON object", true), nil
		}
	}
	args := stringifyMap(input)
	for _, field := range op.Input {
		if field.Required && strings.TrimSpace(args[field.Key]) == "" &&
			entity.VisibleWhenMatches(field.VisibleWhen, args) {
			return standaloneResult(fmt.Sprintf("missing required argument %q", field.Key), true), nil
		}
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return nil, fmt.Errorf("encode arguments: %w", err)
	}
	result, masks, opErr := executor.runOp(ctx, &pb.ExecuteRequest{
		Operation: op.Key, ArgsJson: encoded, RawInputJson: raw, Creds: cfg,
	}, nil)
	for _, field := range executor.mod.Configs {
		if field.IsSecret {
			masks.Mask("", []string{cfg[field.Key]}, false)
		}
	}
	for _, field := range op.Input {
		if field.IsSecret {
			masks.Mask("", []string{args[field.Key]}, false)
		}
	}
	masks.mu.Lock()
	defer masks.mu.Unlock()
	if opErr != nil {
		return standaloneResult(maskText(opErr.Message, masks), true), nil
	}
	masked, _ := maskResult(result, masks)
	return standaloneResult(string(masked), false), nil
}

func standaloneResult(result string, failed bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: result}}, IsError: failed}
}

func standaloneStreamableHandler(server *mcp.Server) http.Handler {
	getServer := func(*http.Request) *mcp.Server { return server }
	stateful := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
		JSONResponse:        true,
		SessionTimeout:      10 * time.Minute,
		MaxRequestBodyBytes: MaxGRPCMessageBytes,
	})
	stateless := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: MaxGRPCMessageBytes,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// SEP-2575 negotiates per-request metadata. Route its discovery and
		// calls through the stateless transport. Older clients keep their
		// initialize handshake and session on the same public endpoint.
		if r.Header.Get("MCP-Protocol-Version") == "2026-07-28" {
			stateless.ServeHTTP(w, r)
			return
		}
		stateful.ServeHTTP(w, r)
	})
}

// standaloneTunnelHost lets the SDK see a loopback Host only for the explicitly
// configured HTTPS tunnel authority. All other requests keep the SDK's default
// Host validation, and auth middleware sees the original request.
func standaloneTunnelHost(handler http.Handler, publicURL string) http.Handler {
	public, err := parseOAuthHTTPS(publicURL)
	if err != nil {
		return handler
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Host, public.Host) {
			r = r.Clone(r.Context())
			r.Host = "localhost"
		}
		handler.ServeHTTP(w, r)
	})
}

func standaloneHTTPHandler(server *mcp.Server, token string) http.Handler {
	return standaloneHeaderHandler(server, token, "/mcp", "Authorization")
}

func standaloneHeaderHandler(server *mcp.Server, token, route, headerName string) http.Handler {
	return standaloneHeaderAuth(standaloneStreamableHandler(server), token, route, headerName)
}

func standaloneHeaderAuth(handler http.Handler, token, route, headerName string) http.Handler {
	want := tokenDigest(token)
	if headerName == "Authorization" {
		want = tokenDigest("Bearer " + token)
	}
	mux := http.NewServeMux()
	mux.Handle(route, http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get(headerName)
		if len(r.Header.Values(headerName)) != 1 || !matchesToken(got, want) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})))
	return mux
}

func runMCPHTTP(ctx context.Context, port int, route string, handler http.Handler) error {
	listener, err := listenMCP(port)
	if err != nil {
		return err
	}
	printMCPEndpoint(os.Stderr, port, route)
	return serveMCPListener(ctx, listener, handler)
}

func listenMCP(port int) (net.Listener, error) {
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, fmt.Errorf("listen for connector MCP: %w", err)
	}
	return listener, nil
}

func printMCPEndpoint(output io.Writer, port int, route string) {
	fmt.Fprintf(output, "Connector MCP ready. Port %d, local URL http://localhost:%d%s\n", port, port, route)
}

func serveMCPListener(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       time.Minute,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	stopped := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(stopped)
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
		}
	})
	err := server.Serve(listener)
	if !stop() {
		<-stopped
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
