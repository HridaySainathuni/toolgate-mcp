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
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/HridaySainathuni/toolgate-mcp/internal/fault"
	"github.com/HridaySainathuni/toolgate-mcp/internal/proxy"
	"github.com/HridaySainathuni/toolgate-mcp/internal/store"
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
	fmt.Fprintln(os.Stderr, "  toolgate serve [--record-db f.db | --replay-db f.db] [--run-id id] [--fault-config faults.json] -- <upstream command> [args...]")
	fmt.Fprintln(os.Stderr, "  toolgate serve --replay-db f.db   (no upstream; answers from the recording)")
	fmt.Fprintln(os.Stderr, "  toolgate version")
}

// serve spawns the upstream MCP server command and proxies stdio
// between this process's stdin/stdout and the child's. All logging
// goes to stderr; stdout carries only MCP messages.
func serve(logger *slog.Logger, args []string) error {
	mode := proxy.Off
	dbPath, runID, faultPath := "", "", ""
	for len(args) > 0 {
		switch args[0] {
		case "--record-db", "--replay-db", "--run-id", "--fault-config":
			if len(args) < 2 {
				return fmt.Errorf("serve: %s needs a value", args[0])
			}
			switch args[0] {
			case "--record-db":
				mode, dbPath = proxy.Record, args[1]
			case "--replay-db":
				mode, dbPath = proxy.Replay, args[1]
			case "--run-id":
				runID = args[1]
			case "--fault-config":
				faultPath = args[1]
			}
			args = args[2:]
		case "--":
			args = args[1:]
			goto flagsDone
		default:
			goto flagsDone
		}
	}
flagsDone:
	var faults *fault.Injector
	if faultPath != "" {
		var err error
		faults, err = fault.Load(faultPath)
		if err != nil {
			return err
		}
		logger.Info("toolgate fault injection on", "config", faultPath)
	}
	var st *store.Store
	if mode != proxy.Off {
		var err error
		st, err = store.Open(dbPath, runID)
		if err != nil {
			return err
		}
		defer func() { _ = st.Close() }()
	}
	if len(args) == 0 && mode != proxy.Replay {
		usage()
		return errors.New("serve: missing upstream command")
	}
	if mode == proxy.Replay && len(args) == 0 {
		// No upstream process: replay answers from the store and
		// never writes upstream. Block the upstream pump on a
		// pipe that stays open until the client closes.
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		p := proxy.New()
		p.Logger = logger
		p.Mode = mode
		p.Store = st
		p.Faults = faults
		upstreamR, upstreamW := io.Pipe()
		defer func() { _ = upstreamW.Close() }()
		logger.Info("toolgate replaying", "db", dbPath)
		return p.Serve(ctx, os.Stdin, os.Stdout, upstreamR, io.Discard)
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
	p.Mode = mode
	p.Store = st
	p.Faults = faults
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
