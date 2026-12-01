package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"helico/internal/backend"
	"helico/internal/mcp"
	"helico/internal/store"
)

func main() {
	var options mcp.BuiltinOptions
	flag.StringVar(&options.Home, "home", "", "helico data directory")
	flag.StringVar(&options.Conversation, "conversation", "", "conversation using the tools")
	flag.StringVar(&options.DSHStage, "dsh-stage", "", "DSH stage using the conversation tools")
	flag.StringVar(&options.PiStage, "pi-stage", "", "Pi stage using the conversation tools")
	flag.BoolVar(&options.DSHWrite, "dsh-write-tools", false, "serve the DSH workspace tools")
	flag.BoolVar(&options.PlanOnly, "plan-only", false, "serve the planning tool set")
	flag.BoolVar(&options.History, "history", false, "include history tools")
	flag.BoolVar(&options.NoTodos, "no-todos", false, "omit conversation to-do tools")
	flag.StringVar(&options.ReadyFile, "ready-file", "", "write a readiness receipt")
	flag.BoolVar(&options.ReadyOnList, "ready-on-list", false, "write the receipt after tools/list")
	userServer := flag.String("run", "", "run a configured user MCP server")
	readOnly := flag.Bool("read-only", false, "limit a user server to tools marked read-only")
	toolSet := flag.String("tool-set", "", "use a selected tool set")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, options, *userServer, *readOnly, *toolSet); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "helico mcp:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, options mcp.BuiltinOptions, userServer string, readOnly bool, toolSet string) error {
	if options.Home == "" {
		var err error
		options.Home, err = backend.Home()
		if err != nil {
			return err
		}
	}
	if toolSet == "channel" && userServer == "" {
		return mcp.RunChannelTools(ctx, options)
	}
	if toolSet == "dsh-interaction" && userServer == "" && options.Conversation != "" && options.DSHStage != "" {
		return mcp.RunDSHInteraction(ctx, options)
	}
	if toolSet != "" {
		return fmt.Errorf("unknown tool set %s", toolSet)
	}
	if userServer == "" {
		return mcp.RunBuiltin(ctx, options)
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	config := mcp.NewConfiguration(options.Home, store.NewCredentials(options.Home), nil)
	server, err := config.Resolve(ctx, userServer)
	if err != nil {
		return err
	}
	return mcp.RunUser(ctx, filepath.Dir(path), options, server, readOnly, os.Stdin, os.Stdout, os.Stderr)
}
