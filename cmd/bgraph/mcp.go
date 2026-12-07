package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/qxbao/bgraph"
	"github.com/qxbao/bgraph/mcpserver"
)

// runMCP serves the MCP protocol on stdio (stdout carries protocol messages only; diagnostics go to stderr).
func runMCP(args []string, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runMCPWithOptions(ctx, args, stderr, mcpserver.RunWithOptions)
}

func runMCPWith(ctx context.Context, args []string, stderr io.Writer, serve func(context.Context, *bgraph.Index, string) error) int {
	return runMCPWithOptions(ctx, args, stderr, func(ctx context.Context, ix *bgraph.Index, ver string, _ mcpserver.Options) error {
		return serve(ctx, ix, ver)
	})
}

func runMCPWithOptions(ctx context.Context, args []string, stderr io.Writer, serve func(context.Context, *bgraph.Index, string, mcpserver.Options) error) int {
	fs := flag.NewFlagSet("bgraph mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "directory inside the repo")
	var opt bgraph.Options
	var textOnly bool
	var opsLogPath string
	fs.StringVar(&opt.StateDir, "state-dir", "", "durable state and cache directory (overrides $BGRAPH_CACHE_DIR and user cache dir)")
	fs.BoolVar(&textOnly, "text-only", false, "omit duplicate structuredContent JSON from tool responses (send concise TextContent only)")
	fs.StringVar(&opsLogPath, "ops-log", "", "append per-call JSONL telemetry (tool, latency_ms, wire_bytes, est_tokens) to FILE")
	fs.StringVar(&opt.Python, "python", "", "interpreter of the dynamic layer (overrides bgraph.toml [dynamic_layer] python)")
	fs.StringVar(&opt.Node, "node", "", "node executable of the dynamic layer (overrides bgraph.toml [dynamic_layer] node)")
	fs.StringVar(&opt.Ruby, "ruby", "", "ruby executable of the dynamic layer (overrides bgraph.toml [dynamic_layer] ruby)")
	fs.StringVar(&opt.PHP, "php", "", "php executable of the dynamic layer (overrides bgraph.toml [dynamic_layer] php)")
	fs.StringVar(&opt.Go, "go", "", "go command of the dynamic layer (overrides bgraph.toml [dynamic_layer] go)")
	fs.StringVar(&opt.Cargo, "cargo", "", "cargo command of the dynamic layer (overrides bgraph.toml [dynamic_layer] cargo)")
	fs.StringVar(&opt.Dart, "dart", "", "dart executable of the dynamic layer (overrides bgraph.toml [dynamic_layer] dart)")
	fs.StringVar(&opt.Flutter, "flutter", "", "flutter executable of the dynamic layer (overrides bgraph.toml [dynamic_layer] flutter)")
	fs.BoolVar(&opt.TrustNativeEnv, "trust-native-env", false, "as bgraph.toml [dynamic_layer] trust_native_env = true")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "mcp: extra arguments: %v\n", fs.Args())
		return 2
	}
	if opt.StateDir != "" {
		abs, err := filepath.Abs(opt.StateDir)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		opt.StateDir = abs
	}
	var mcpOpt mcpserver.Options
	mcpOpt.TextOnly = textOnly
	if opsLogPath != "" {
		if err := os.MkdirAll(filepath.Dir(opsLogPath), 0o755); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		f, err := os.OpenFile(opsLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		defer f.Close()
		mcpOpt.OpsLog = f
	}
	ix, err := bgraph.Open(ctx, *root, opt)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer ix.Close()
	if err := serve(ctx, ix, buildVersion(), mcpOpt); err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}
