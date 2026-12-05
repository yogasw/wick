package main

import (
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/yogasw/wick/pkg/connector"
	"github.com/yogasw/wick/pkg/entity"
	wickplugin "github.com/yogasw/wick/pkg/plugin"
	"github.com/yogasw/wick/pkg/wickdocs"
	"github.com/yogasw/wick/plugins/tags"
)

type toolInput struct {
	Name      string `wick:"required;desc=Tool name returned by list_tools"`
	Arguments string `wick:"textarea;desc=JSON object matching the upstream input schema"`
}

func module() connector.Module {
	return connector.Module{
		Meta: connector.Meta{
			Key:         key,
			Name:        "FreeCAD MCP",
			Description: "Discover and call tools from the FreeCAD MCP backend.",
			DefaultTags: []entity.DefaultTag{tags.Connector, tags.Development},
		},
		Operations: []connector.Category{
			connector.Cat("FreeCAD", "Tools supplied by the FreeCAD MCP server",
				connector.Op("list_tools", "List tools", "List FreeCAD tool names and input schemas.", struct{}{}, listTools, wickdocs.Docs{}),
				connector.OpDestructive("call_tool", "Call tool", "Call a named FreeCAD tool with its JSON arguments. Tools may change documents or files.", toolInput{}, callTool, wickdocs.Docs{}),
			),
		},
	}
}

func openBackend(c *connector.Ctx) (*mcp.ClientSession, error) {
	cfg, err := loadConfig(filepath.Join(wickplugin.DataDir(key), "config.json"), true)
	if err != nil {
		return nil, err
	}
	return connectBackend(c.Context(), cfg)
}

func listTools(c *connector.Ctx) (any, error) {
	session, err := openBackend(c)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	tools := []*mcp.Tool{}
	for tool, err := range session.Tools(c.Context(), nil) {
		if err != nil {
			return nil, err
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func callTool(c *connector.Ctx) (any, error) {
	if c.Input("name") == "" {
		return nil, errors.New("tool name is required")
	}
	var arguments map[string]json.RawMessage
	if raw := c.Input("arguments"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &arguments); err != nil || arguments == nil {
			return nil, errors.New("arguments must be a JSON object")
		}
	}
	session, err := openBackend(c)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	return session.CallTool(c.Context(), &mcp.CallToolParams{Name: c.Input("name"), Arguments: arguments})
}
