package handlers

import (
	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/mcpschema"
)

// JSONSchema is the input schema returned for a Wick operation.
type JSONSchema = mcpschema.JSONSchema

// JSONSchemaProperty describes one input property.
type JSONSchemaProperty = mcpschema.JSONSchemaProperty

// ConfigsToJSONSchema turns per-operation inputs into an MCP tool schema.
func ConfigsToJSONSchema(cfgs []entity.Config) JSONSchema {
	return mcpschema.ConfigsToJSONSchema(cfgs)
}
