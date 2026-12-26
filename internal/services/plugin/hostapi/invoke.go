package hostapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/plugin/host"
	"github.com/yogasw/wick/pkg/plugin/proto/hostpb"
	"github.com/yogasw/wick/pkg/replica"
)

// InvokeCall is what an Invoke method handler runs with.
type InvokeCall struct {
	PluginKey string
	// UserID is the acting person; "" for a method whose scope is
	// plugin-level.
	UserID string
	Args   json.RawMessage
}

// InvokeHandler serves one method registered with RegisterMethod. It
// returns the JSON result.
type InvokeHandler func(ctx context.Context, in InvokeCall) (json.RawMessage, error)

type invokeMethod struct {
	info      *hostpb.MethodInfo
	userLevel bool
	h         InvokeHandler
}

var (
	methodsMu sync.RWMutex
	methods   = map[string]invokeMethod{}
)

// RegisterMethod makes name callable through Invoke under scope (an official
// RPC scope without a host_resources block). The method runs as the acting
// person when a user-level RPC uses the same scope (sessions, tickets,
// connectors.read), else as the plugin alone. Its admin item is the method
// name, so an admin can block one method and keep the rest of the scope.
// It panics on an unknown, declarative or resource scope, an empty name or
// a name taken by a built-in alias or another registration: programming
// errors caught at start-up.
func RegisterMethod(name, scope string, destructive bool, h InvokeHandler) {
	sc, ok := wickplugin.LookupHostScope(scope)
	if name == "" || h == nil || !ok || sc.Declarative || sc.Resource != "" || scope == wickplugin.ScopeHostWhoami {
		panic(fmt.Sprintf("hostapi: RegisterMethod(%q, %q): bad name, scope or handler", name, scope))
	}
	if _, taken := builtinInvoke[name]; taken || name == replicaCaptureMethod || name == replicaApplyMethod || name == replicaPrepareMethod || name == replicaCatalogMethod || name == replicaDraftMethod || name == replicaFinishMethod || name == replicaSealSettingsMethod || name == replicaMatchMethod {
		panic("hostapi: RegisterMethod: " + name + " is a built-in method")
	}
	methodsMu.Lock()
	defer methodsMu.Unlock()
	if _, taken := methods[name]; taken {
		panic("hostapi: RegisterMethod: " + name + " registered twice")
	}
	methods[name] = invokeMethod{
		info:      &hostpb.MethodInfo{Name: name, Scope: scope, Destructive: destructive || sc.Destructive},
		userLevel: scopeIsUserLevel(scope),
		h:         h,
	}
}

// unregisterMethod removes name (tests).
func unregisterMethod(name string) {
	methodsMu.Lock()
	delete(methods, name)
	methodsMu.Unlock()
}

func lookupMethod(name string) (invokeMethod, bool) {
	methodsMu.RLock()
	defer methodsMu.RUnlock()
	m, ok := methods[name]
	return m, ok
}

// scopeIsUserLevel reports whether any Host RPC under scope is user-level.
func scopeIsUserLevel(scope string) bool {
	for _, m := range wickplugin.HostMethods {
		if m.Scope == scope && m.UserLevel {
			return true
		}
	}
	return false
}

// builtinAlias exposes a Host RPC under an Invoke name. The call goes
// through the RPC itself, so its scope, identity and audit row are the
// RPC's own.
type builtinAlias struct {
	rpc string
	in  func() proto.Message
	fn  func(s *Server) rpcFunc
}

// builtinInvoke are the Invoke names of existing RPCs.
var builtinInvoke = map[string]builtinAlias{
	"users.list": {"ListUsers", func() proto.Message { return &hostpb.ListUsersRequest{} },
		func(s *Server) rpcFunc { return bind(s.ListUsers) }},
	"users.get": {"GetUser", func() proto.Message { return &hostpb.GetUserRequest{} },
		func(s *Server) rpcFunc { return bind(s.GetUser) }},
	"sessions.list": {"ListSessions", func() proto.Message { return &hostpb.ListSessionsRequest{} },
		func(s *Server) rpcFunc { return bind(s.ListSessions) }},
	"sessions.get": {"GetSessionMeta", func() proto.Message { return &hostpb.GetSessionMetaRequest{} },
		func(s *Server) rpcFunc { return bind(s.GetSessionMeta) }},
	"tickets.list": {"ListTickets", func() proto.Message { return &hostpb.ListTicketsRequest{} },
		func(s *Server) rpcFunc { return bind(s.ListTickets) }},
	"tickets.get": {"GetTicket", func() proto.Message { return &hostpb.GetTicketRequest{} },
		func(s *Server) rpcFunc { return bind(s.GetTicket) }},
	"connectors.list": {"ListConnectorInstances", func() proto.Message { return &hostpb.ListConnectorInstancesRequest{} },
		func(s *Server) rpcFunc { return bind(s.ListConnectorInstances) }},
}

// invokeMethods lists the built-in aliases and the registered methods, by
// name.
const replicaCaptureMethod = "replica.metadata.capture"
const replicaApplyMethod = "replica.metadata.apply"
const replicaPrepareMethod = "replica.metadata.prepare"
const replicaCatalogMethod = "replica.metadata.catalog"
const replicaDraftMethod = "replica.metadata.draft"
const replicaFinishMethod = "replica.metadata.finish"
const replicaSealSettingsMethod = "replica.metadata.seal_settings"
const replicaMatchMethod = "replica.metadata.attest_heads"

func invokeMethods() []*hostpb.MethodInfo {
	out := []*hostpb.MethodInfo{{Name: replicaCaptureMethod, Scope: wickplugin.ScopeHostReplicaMetadataRead, Summary: "Capture explicitly approved logical metadata."}, {Name: replicaApplyMethod, Scope: wickplugin.ScopeHostReplicaMetadataApply, Summary: "Apply independently verified encrypted logical metadata.", Destructive: true}, {Name: replicaPrepareMethod, Scope: wickplugin.ScopeHostReplicaMetadataApply, Summary: "Prepare opaque signed local CAS commitment."}}
	out = append(out,
		&hostpb.MethodInfo{Name: replicaCatalogMethod, Scope: wickplugin.ScopeHostReplicaMetadataRead, Summary: "List opaque owner connector keys."},
		&hostpb.MethodInfo{Name: replicaDraftMethod, Scope: wickplugin.ScopeHostReplicaMetadataApply, Summary: "Prepare exact local connector mapping."},
		&hostpb.MethodInfo{Name: replicaFinishMethod, Scope: wickplugin.ScopeHostReplicaMetadataApply, Summary: "Verify owner signature and install mapping."},
		&hostpb.MethodInfo{Name: replicaSealSettingsMethod, Scope: wickplugin.ScopeHostReplicaMetadataRead, Summary: "Seal approved portable connector settings for signed cohort."},
		&hostpb.MethodInfo{Name: replicaMatchMethod, Scope: wickplugin.ScopeHostReplicaMetadataRead, Summary: "Attest actual current applied owner-approved record heads without field values."})
	for name, a := range builtinInvoke {
		m, _ := wickplugin.LookupHostMethod(a.rpc)
		out = append(out, &hostpb.MethodInfo{Name: name, Scope: m.Scope, Summary: "Invoke alias of " + a.rpc + ".", Destructive: m.Destructive})
	}
	methodsMu.RLock()
	for _, m := range methods {
		out = append(out, proto.Clone(m.info).(*hostpb.MethodInfo))
	}
	methodsMu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Invoke calls a method by name with the scope of that method. Built-in
// aliases run their RPC (its own gate and audit row); registered methods
// are gated and audited here with the method name as the item.
func (s *Server) Invoke(ctx context.Context, in *hostpb.InvokeRequest) (*hostpb.InvokeResponse, error) {
	name := in.GetMethod()
	args := in.GetArgsJson()
	if name == replicaCaptureMethod || name == replicaApplyMethod || name == replicaPrepareMethod || name == replicaCatalogMethod || name == replicaDraftMethod || name == replicaFinishMethod || name == replicaSealSettingsMethod || name == replicaMatchMethod {
		return s.invokeReplica(ctx, name, args)
	}
	if a, ok := builtinInvoke[name]; ok {
		req := a.in()
		if len(args) > 0 {
			if err := host.UnmarshalHTTP(args, req); err != nil {
				return nil, status.Errorf(codes.InvalidArgument, "args for %s: %v", name, err)
			}
		}
		resp, err := a.fn(s)(ctx, req)
		if err != nil {
			return nil, err
		}
		body, err := host.MarshalHTTP(resp)
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		return &hostpb.InvokeResponse{ResultJson: body}, nil
	}
	m, ok := lookupMethod(name)
	if !ok {
		err := s.run(ctx, "Invoke", "", name, func(*call) error {
			return status.Errorf(codes.NotFound, "no Host API method %q (see ListMethods)", name)
		})
		return nil, err
	}
	var out *hostpb.InvokeResponse
	err := s.runGate(ctx, gate{rpc: "Invoke", scope: m.info.GetScope(), item: name, userLevel: m.userLevel}, func(c *call) error {
		if len(args) > 0 && !json.Valid(args) {
			return status.Error(codes.InvalidArgument, "args must be JSON")
		}
		res, err := m.h(ctx, InvokeCall{PluginKey: c.plugin.Key, UserID: c.userID, Args: json.RawMessage(args)})
		if err != nil {
			return err
		}
		if len(res) == 0 {
			res = json.RawMessage("null")
		}
		if !json.Valid(res) {
			return status.Errorf(codes.Internal, "method %s returned invalid JSON", name)
		}
		out = &hostpb.InvokeResponse{ResultJson: res}
		return nil
	})
	return out, err
}

// invokeReplica uses the normal host permission/audit gate plus an exact
// service-plugin identity and independent core grant/receipt verification.
// No plugin-provided local UUID, SQL, plaintext metadata or private key is
// accepted at the apply boundary. Nil core provisioning stays unavailable.
func (s *Server) invokeReplica(ctx context.Context, name string, args []byte) (*hostpb.InvokeResponse, error) {
	scope := wickplugin.ScopeHostReplicaMetadataRead
	if name == replicaApplyMethod || name == replicaPrepareMethod || name == replicaDraftMethod || name == replicaFinishMethod {
		scope = wickplugin.ScopeHostReplicaMetadataApply
	}
	var out *hostpb.InvokeResponse
	err := s.runGate(ctx, gate{rpc: "Invoke", scope: scope, item: name}, func(c *call) error {
		if c.plugin.Key != "control_plane" || c.plugin.Kind != wickplugin.KindService {
			return status.Error(codes.PermissionDenied, "replica metadata is restricted to Control Plane service")
		}
		if s.d.Replica == nil {
			return status.Error(codes.FailedPrecondition, "replica core policy not provisioned")
		}
		limit := 32768
		if name == replicaDraftMethod || name == replicaFinishMethod || name == replicaSealSettingsMethod || name == replicaMatchMethod || name == replicaApplyMethod {
			limit = 131072
		}
		if len(args) == 0 || len(args) > limit {
			return status.Error(codes.InvalidArgument, "invalid replica request")
		}
		dec := json.NewDecoder(bytes.NewReader(args))
		dec.DisallowUnknownFields()
		var result any
		var extra any
		if name == replicaMatchMethod {
			a, ok := s.d.Replica.(interface {
				AttestMatch(context.Context, replica.SignedCohort) (replica.MatchEvidence, error)
			})
			if !ok {
				return status.Error(codes.FailedPrecondition, "match verification unavailable")
			}
			var q replica.SignedCohort
			if dec.Decode(&q) != nil || dec.Decode(&extra) != io.EOF {
				return status.Error(codes.InvalidArgument, "invalid current-head verification request")
			}
			v, e := a.AttestMatch(ctx, q)
			if e != nil {
				return status.Error(codes.FailedPrecondition, "match verification denied")
			}
			result = v
		} else if name == replicaSealSettingsMethod {
			a, ok := s.d.Replica.(interface {
				SealSettings(context.Context, replica.SealSettingsRequest) (replica.SealSettingsResult, error)
			})
			if !ok {
				return status.Error(codes.FailedPrecondition, "portable settings unavailable")
			}
			var q replica.SealSettingsRequest
			if dec.Decode(&q) != nil || dec.Decode(&extra) != io.EOF {
				return status.Error(codes.InvalidArgument, "invalid sealed settings request")
			}
			v, e := a.SealSettings(ctx, q)
			if e != nil {
				return status.Error(codes.FailedPrecondition, "portable settings denied")
			}
			result = v
		} else if name == replicaCatalogMethod || name == replicaDraftMethod || name == replicaFinishMethod {
			a, ok := s.d.Replica.(interface {
				ConnectorCatalog(context.Context) (replica.ConnectorCatalog, error)
				PrepareConnectorDraft(context.Context, replica.ConnectorDraftRequest) (replica.MappingOwnerProposal, error)
				CompleteConnectorDraft(context.Context, replica.SignedMappingApproval) error
			})
			if !ok {
				return status.Error(codes.FailedPrecondition, "connector setup unavailable")
			}
			var e error
			switch name {
			case replicaCatalogMethod:
				if string(args) != "{}" {
					return status.Error(codes.InvalidArgument, "invalid catalog request")
				}
				result, e = a.ConnectorCatalog(ctx)
			case replicaDraftMethod:
				var q replica.ConnectorDraftRequest
				if dec.Decode(&q) != nil || dec.Decode(&extra) != io.EOF {
					return status.Error(codes.InvalidArgument, "invalid draft request")
				}
				result, e = a.PrepareConnectorDraft(ctx, q)
			case replicaFinishMethod:
				var q replica.SignedMappingApproval
				if dec.Decode(&q) != nil || dec.Decode(&extra) != io.EOF {
					return status.Error(codes.InvalidArgument, "invalid approval request")
				}
				e = a.CompleteConnectorDraft(ctx, q)
				result = struct {
					Status string `json:"status"`
				}{"installed"}
			}
			if e != nil {
				return status.Error(codes.FailedPrecondition, "connector setup denied or unavailable")
			}
		} else if name == replicaCaptureMethod {
			var q replica.CaptureRequest
			if dec.Decode(&q) != nil || dec.Decode(&extra) != io.EOF {
				return status.Error(codes.InvalidArgument, "invalid replica capture")
			}
			v, e := s.d.Replica.Capture(ctx, q)
			if e != nil {
				return status.Error(codes.FailedPrecondition, "replica capture denied or unavailable")
			}
			result = v
		} else if name == replicaPrepareMethod {
			var q replica.LogicalDelivery
			if dec.Decode(&q) != nil || dec.Decode(&extra) != io.EOF {
				return status.Error(codes.InvalidArgument, "invalid replica commitment request")
			}
			authority, ok := s.d.Replica.(interface {
				PrepareCommitment(context.Context, replica.LogicalDelivery) (replica.MappingAttestation, error)
			})
			if !ok {
				return status.Error(codes.FailedPrecondition, "connected replica authority unavailable")
			}
			v, e := authority.PrepareCommitment(ctx, q)
			if e != nil {
				return status.Error(codes.FailedPrecondition, "replica commitment unavailable")
			}
			result = v
		} else {
			var q replica.ApplyRequest
			if dec.Decode(&q) != nil || dec.Decode(&extra) != io.EOF {
				return status.Error(codes.InvalidArgument, "invalid replica delivery")
			}
			v, e := s.d.Replica.Apply(ctx, q)
			if e != nil {
				return status.Error(codes.FailedPrecondition, "replica apply denied or conflicted")
			}
			result = v
		}
		raw, e := json.Marshal(result)
		if e != nil {
			return status.Error(codes.Internal, "replica response unavailable")
		}
		out = &hostpb.InvokeResponse{ResultJson: raw}
		return nil
	})
	return out, err
}
