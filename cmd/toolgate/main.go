// Command toolgate is the ToolGate MCP proxy binary.
//
// Slice 1 of Milestone 2: stdio downstream, stdio upstream spawned
// as a child process. Config files, the streamable HTTP transport,
// and OTLP export land in later Milestone 2 slices; spans go to the
// global OpenTelemetry provider, which is a no-op until one is
// installed.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/HridaySainathuni/toolgate-mcp/internal/proxy"
)

// Pinned in DESIGN.md. Bump only with a DECISIONS.md entry.
const (
	mcpSpecVersion = "2026-07-28"
	mcpSDKVersion  = "v1.9.1"
	otelVersion    = "v1.48.0"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "version":
		fmt.Printf("toolgate (milestone 2 slice 1)\nMCP spec %s\nMCP Go SDK %s\nOpenTelemetry Go %s\n",
			mcpSpecVersion, mcpSDKVersion, otelVersion)
	case "serve":
		if err := serve(logger, os.Args[2:]); err != nil {
			logger.Error("serve failed", "error", err.Error())
			os.Exit(1)
		}
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage:")
	fmt.Fprintln(os.Stderr, "  toolgate serve -- <upstream command> [args...]")
	fmt.Fprintln(os.Stderr, "  toolgate version")
}

// serve spawns the upstream MCP server command and proxies stdio
// between this process's stdin/stdout and the child's. All logging
// goes to stderr; stdout carries only MCP messages.
func serve(logger *slog.Logger, args []string) error {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		usage()
		return errors.New("serve: missing upstream command")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stderr = os.Stderr
	upstreamIn, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	upstreamOut, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	// Grace period then SIGKILL, per DESIGN.md stdio transport.
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start upstream: %w", err)
	}
	logger.Info("toolgate serving", "upstream", args[0], "pid", cmd.Process.Pid)

	p := proxy.New()
	p.Logger = logger
	serveErr := p.Serve(ctx, os.Stdin, os.Stdout, upstreamIn, upstreamOut)

	// Downstream is done or the upstream died: close the child's
	// stdin so it can exit, then reap it.
	_ = upstreamOut.Close()
	waitErr := cmd.Wait()

	if serveErr != nil && !errors.Is(serveErr, proxy.ErrUpstreamClosed) && ctx.Err() == nil {
		return serveErr
	}
	if waitErr != nil && ctx.Err() == nil && serveErr == nil {
		// Client closed cleanly but the upstream exited badly.
		logger.Warn("upstream exited with error", "error", waitErr.Error())
	}
	return nil
}
