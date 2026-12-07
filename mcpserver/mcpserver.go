// Package mcpserver serves bgraph's agent tools (package agent: affected_tests, test_commands, dependents_of,
// explain_selection, unresolved_imports and repo_status) over the Model Context Protocol with the official Go SDK
// (docs/agents.md). The server keeps one *bgraph.Index open for the whole session, so the scan cache and the analysis memo
// stay warm.
//
// A host that already runs its own MCP server can register the same tools with AddTools, or serve agent.Specs and
// agent.Tools.Call with any other implementation.
package mcpserver

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qxbao/bgraph"
	"github.com/qxbao/bgraph/agent"
)

// ToolCaller dispatches MCP tool calls (implemented by *agent.Tools locally and by *daemon.Client / *daemon.FallbackCaller remotely).
type ToolCaller interface {
	Call(ctx context.Context, name string, args json.RawMessage) (agent.Result, error)
}

// New builds the MCP server for ix, with agent.Instructions as its instructions. It does not take ownership of ix: the caller
// closes it.
func New(ix *bgraph.Index, version string) (*mcp.Server, error) {
	return NewWithCaller(agent.NewTools(ix), version)
}

// NewWithCaller builds the MCP server backed by caller (local *agent.Tools or a warm daemon proxy).
func NewWithCaller(caller ToolCaller, version string) (*mcp.Server, error) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "bgraph", Version: version}, &mcp.ServerOptions{Instructions: agent.Instructions})
	if err := AddToolsWithCaller(srv, caller); err != nil {
		return nil, err
	}
	return srv, nil
}

// AddTools registers every agent tool of t on srv. A tool error (bad arguments, a git failure) is returned as a tool result
// with IsError set, not as a protocol error.
func AddTools(srv *mcp.Server, t *agent.Tools) error {
	return AddToolsWithCaller(srv, t)
}

// AddToolsWithCaller registers every agent tool on srv using caller to execute calls.
func AddToolsWithCaller(srv *mcp.Server, caller ToolCaller) error {
	specs, err := agent.Specs()
	if err != nil {
		return err
	}
	for _, s := range specs {
		tool := &mcp.Tool{Name: s.Name, Description: s.Description, InputSchema: s.InputSchema, OutputSchema: s.OutputSchema}
		if s.ReadOnly {
			f := false
			tool.Annotations = &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &f}
		}
		name := s.Name
		srv.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args json.RawMessage
			if req.Params != nil {
				args = req.Params.Arguments
			}
			res, err := caller.Call(ctx, name, args)
			if err != nil {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}}}, nil
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: res.Text}}, StructuredContent: res.Structured}, nil
		})
	}
	return nil
}

// Run serves ix on stdio until the client disconnects or ctx ends.
func Run(ctx context.Context, ix *bgraph.Index, version string) error {
	return RunWithCaller(ctx, agent.NewTools(ix), version)
}

// RunWithCaller serves caller on stdio until the client disconnects or ctx ends.
func RunWithCaller(ctx context.Context, caller ToolCaller, version string) error {
	srv, err := NewWithCaller(caller, version)
	if err != nil {
		return err
	}
	return srv.Run(ctx, &mcp.StdioTransport{})
}
