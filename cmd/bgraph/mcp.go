package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/qxbao/bgraph"
	"github.com/qxbao/bgraph/mcpserver"
)

// runMCP serves the MCP protocol on stdio (stdout carries protocol messages only; diagnostics go to stderr).
func runMCP(args []string, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return runMCPWith(ctx, args, stderr, mcpserver.Run)
}

func runMCPWith(ctx context.Context, args []string, stderr io.Writer, serve func(context.Context, *bgraph.Index, string) error) int {
	fs := flag.NewFlagSet("bgraph mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	root := fs.String("root", ".", "directory inside the repo")
	var opt bgraph.Options
	fs.StringVar(&opt.StateDir, "state-dir", "", "durable state and cache directory (overrides $BGRAPH_CACHE_DIR and user cache dir)")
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
	// bgraph.Open makes the state dir absolute and refuses one inside the repository.
	ix, err := bgraph.Open(ctx, *root, opt)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer ix.Close()
	// The server runs until the client leaves: report a degraded cache now (stderr goes to the MCP host log).
	printCacheWarnings(stderr, ix)
	if err := serve(ctx, ix, buildVersion()); err != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}
