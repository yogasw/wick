package plugin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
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
	return args[0] == "--mcp" || args[0] == "--stdio" || args[0] == "--port" || strings.HasPrefix(args[0], "--port=")
}

type mcpOptions struct {
	quick      bool
	stdio      bool
	port       int
	auth       standaloneAuthMode
	oauth      oauthOptions
	bearer     standaloneBearerOptions
	configPath string
	allowed    map[string]bool
}

func parseMCPOptions(args []string) (mcpOptions, error) {
	o := mcpOptions{allowed: map[string]bool{}}
	f := flag.NewFlagSet("connector MCP", flag.ContinueOnError)
	f.BoolVar(&o.quick, "mcp", false, "Start HTTP MCP using saved settings (default port 8765)")
	f.BoolVar(&o.stdio, "stdio", false, "Serve MCP via stdin and stdout")
	f.IntVar(&o.port, "port", 0, "Serve MCP over loopback HTTP")
	f.Var(&o.auth, "auth", "Use a static bearer token (bare --auth) or OAuth (--auth=oauth)")
	f.StringVar(&o.oauth.publicURL, "public-url", "", "Public HTTPS base URL for OAuth (/mcp is added automatically)")
	f.StringVar(&o.oauth.clientID, "oauth-client-id", "", "Preconfigured OAuth client ID")
	f.StringVar(&o.oauth.redirectURI, "oauth-redirect-uri", "", "Exact callback URL (default: ChatGPT callback)")
	f.StringVar(&o.oauth.statePath, "oauth-state", "", "Path to the private OAuth grant file")
	f.StringVar(&o.bearer.token, "token", "", "Override the standalone HTTP bearer token for this run")
	f.StringVar(&o.bearer.path, "token-config", "", "Local JSON file for the standalone HTTP bearer token")
	f.StringVar(&o.configPath, "config", "", "Connector settings as a JSON object")
	f.Func("allow-destructive", "Enable one destructive operation by key; repeat for each operation", func(key string) error {
		o.allowed[key] = true
		return nil
	})
	if err := f.Parse(args); err != nil {
		return o, err
	}
	portSet := false
	f.Visit(func(current *flag.Flag) {
		portSet = portSet || current.Name == "port"
	})
	if o.quick {
		if o.stdio || f.NArg() != 0 || (portSet && (o.port < 1 || o.port > 65535)) {
			return o, errors.New("--mcp requires HTTP mode and a valid port")
		}
	}
	oauthFlags := o.oauth != (oauthOptions{})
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
	secret := os.Getenv(oauthClientSecretEnv)
	if o.quick || o.auth == "oauth" && (secret == "" || o.oauth.clientID == "") {
		profile, path, err := loadStandaloneProfile(mod.Meta.Key, o)
		if err != nil {
			return err
		}
		if o.quick && o.bearer == (standaloneBearerOptions{}) && os.Getenv(standaloneTokenEnv) == "" {
			o.bearer.token = profile.BearerToken
			if err := validateBearerToken(o.bearer.token); err != nil {
				return fmt.Errorf("mcp_bearer_token in %s: %w", path, err)
			}
		}
		if o.port == 0 {
			o.port = profile.Port
		}
		if o.port < 1 || o.port > 65535 {
			return fmt.Errorf("invalid port in %s", path)
		}
		if o.oauth.publicURL == "" {
			o.oauth.publicURL = profile.PublicURL
		}
		if o.auth == "" {
			o.auth = "bearer"
			if o.oauth.publicURL != "" {
				o.auth = "oauth"
			}
		}
		if o.oauth.clientID == "" {
			o.oauth.clientID = profile.ClientID
		}
		if o.oauth.redirectURI == "" {
			o.oauth.redirectURI = chatGPTRedirect
		}
		if secret == "" {
			secret = profile.ClientSecret
		}
		fmt.Fprintf(os.Stderr, "MCP settings: %s (port %d)\n", path, o.port)
	}
	var oauth *standaloneOAuth
	if o.auth == "oauth" {
		oauth, err = newStandaloneOAuth(o.oauth, secret, mod.Meta.Key, os.Stderr)
		if err != nil {
			return err
		}
	}
	cfg, err := standaloneConfig(mod, o.configPath)
	if err != nil {
		return err
	}
	server, err := standaloneServer(mod, cfg, o.allowed)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if o.stdio {
		return server.Run(ctx, &mcp.StdioTransport{})
	}
	if oauth != nil && !o.quick {
		go oauth.commands(os.Stdin)
		return runMCPHTTP(ctx, o.port, oauth.handler(standaloneStreamableHandler(server)))
	}
	token, path, err := standaloneBearerToken(mod.Meta.Key, o.bearer, os.Getenv(standaloneTokenEnv))
	if err != nil {
		return err
	}
	if path != "" {
		fmt.Fprintf(os.Stderr, "MCP bearer token is in %s (mcp_bearer_token)\n", path)
	}
	if oauth != nil {
		oauth.headerDigest = tokenDigest(token)
		go oauth.commands(os.Stdin)
		return runMCPHTTP(ctx, o.port, oauth.handler(standaloneStreamableHandler(server)))
	}
	return runMCPHTTP(ctx, o.port, standaloneHTTPHandler(server, token))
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
			(op.Destructive && !allowed[op.Key]) {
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
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		JSONResponse:        true,
		SessionTimeout:      10 * time.Minute,
		MaxRequestBodyBytes: MaxGRPCMessageBytes,
	})
}

func standaloneHTTPHandler(server *mcp.Server, token string) http.Handler {
	handler := standaloneStreamableHandler(server)
	want := sha256.Sum256([]byte("Bearer " + token))
	mux := http.NewServeMux()
	mux.Handle("/mcp", http.NewCrossOriginProtection().Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
		if len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	})))
	return mux
}

func runMCPHTTP(ctx context.Context, port int, handler http.Handler) error {
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("listen for connector MCP: %w", err)
	}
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
	fmt.Fprintf(os.Stderr, "Connector MCP listening at http://%s/mcp\n", listener.Addr())
	err = server.Serve(listener)
	if !stop() {
		<-stopped
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
