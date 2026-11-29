package cli

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nlink-jp/mcp"
	"github.com/nlink-jp/mcp/client"

	"github.com/nlink-jp/mcptool/serve"

	"github.com/nlink-jp/image-forge/internal/mcp/tools"
)

// isolateMCP keeps the developer's environment out of the mcp subcommand: a
// home of its own, an empty config file, and stdin and the stdout claim
// standing in for the process's. It returns the server's stdout.
func isolateMCP(t *testing.T, stdin io.Reader) *os.File {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	cfgFile := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("IMAGE_FORGE_CONFIG", cfgFile)
	origIn, origClaim := mcpStdin, mcpClaim
	t.Cleanup(func() { mcpStdin, mcpClaim = origIn, origClaim })
	mcpStdin = stdin
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	mcpClaim = func() (*os.File, error) { return outW, nil }
	t.Cleanup(func() { _ = outR.Close() })
	return outR
}

// SIGINT and SIGTERM end the server through its ctx, even while stdin is
// open (server-migration §2), and both are the ones registered.
func TestASignalEndsTheMCPServer(t *testing.T) {
	inR, inW := io.Pipe()
	defer func() { _ = inW.Close() }()
	isolateMCP(t, inR)
	orig := serve.NotifyContext
	t.Cleanup(func() { serve.NotifyContext = orig })
	var registered []os.Signal
	serve.NotifyContext = func(parent context.Context, sigs ...os.Signal) (context.Context, context.CancelFunc) {
		registered = sigs
		ctx, cancel := context.WithCancel(parent)
		go func() { time.Sleep(100 * time.Millisecond); cancel() }() // the signal arrives
		return ctx, cancel
	}
	done := make(chan error, 1)
	go func() { done <- runMCP(nil) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runMCP: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not end on the signal")
	}
	for _, want := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		if !slices.Contains(registered, want) {
			t.Errorf("%v is not among the signals that end the server: %v", want, registered)
		}
	}
}

// What the mcp subcommand serves opens with nlink-jp/mcp's client in the
// modern era, carries the instructions, lists the tools, and returns nil once
// stdin ends.
func TestMCPOpensWithTheModuleClient(t *testing.T) {
	inR, inW := io.Pipe()
	out := isolateMCP(t, inR)
	done := make(chan error, 1)
	go func() { done <- runMCP(nil) }()
	conn, err := client.NewLineConn(out, inW, func() { _ = inW.Close() }, client.LineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cl, err := client.Open(ctx, conn, client.Options{Client: mcp.Implementation{Name: "test", Version: "0"}})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if cl.Era() != mcp.EraModern || cl.Server().Name != "image-forge-mcp" || cl.Instructions() != tools.Instructions {
		t.Errorf("era %v, server %+v, instructions %q", cl.Era(), cl.Server(), cl.Instructions())
	}
	list, err := cl.ListTools(ctx)
	if err != nil || len(list.Tools) != 5 {
		t.Fatalf("tools/list = %+v, %v", list, err)
	}
	_ = cl.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("runMCP after EOF: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the server did not end when stdin closed")
	}
}

// The engine is freed after the jobs drained, and not at all when the drain
// timed out: a render still inside it would use freed memory. serve.Run calls
// afterDrain once the wait is over (mcptool tests the order).
func TestTheEngineIsFreedOnlyAfterADrain(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, drained := range []bool{true, false} {
		closed := false
		afterDrain(func() { closed = true }, logger)(drained)
		if closed != drained {
			t.Errorf("drained %v: the engine closed %v", drained, closed)
		}
	}
}

// runMCP hands the jobs to serve.Run as background work, drained for
// jobDrain (30 s), and the engine to afterDrain. The jobs drained are the
// ones the tools submit to, the engine freed is the resident one, and the
// one logger reaches the server, the tools and serve.Run.
func TestTheJobsAreDrainedOnTheWayOut(t *testing.T) {
	if jobDrain != 30*time.Second {
		t.Errorf("jobDrain = %v, want 30s", jobDrain)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "mcp.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var background, drain, after, toolsJobs, renders bool
	loggers := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok {
			// Which struct each Logger: logger sits in.
			if sel, ok := lit.Type.(*ast.SelectorExpr); ok {
				for _, e := range lit.Elts {
					kv, _ := e.(*ast.KeyValueExpr)
					if kv == nil {
						continue
					}
					k, _ := kv.Key.(*ast.Ident)
					v, _ := kv.Value.(*ast.Ident)
					if k != nil && v != nil && k.Name == "Logger" && v.Name == "logger" {
						loggers[fmt.Sprint(sel.X)+"."+sel.Sel.Name] = true
					}
				}
			}
		}
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		k, _ := kv.Key.(*ast.Ident)
		switch {
		case k != nil && k.Name == "re":
			// residentRenderer{re: re}: the engine the tools render on.
			id, ok := kv.Value.(*ast.Ident)
			renders = renders || (ok && id.Name == "re")
		case k != nil && k.Name == "Jobs":
			id, ok := kv.Value.(*ast.Ident)
			toolsJobs = ok && id.Name == "jobs"

		case k != nil && k.Name == "Background":
			lit, _ := kv.Value.(*ast.CompositeLit)
			for _, e := range lit.Elts {
				if id, ok := e.(*ast.Ident); ok && id.Name == "jobs" {
					background = true
				}
			}
		case k != nil && k.Name == "DrainTimeout":
			id, ok := kv.Value.(*ast.Ident)
			drain = ok && id.Name == "jobDrain"
		case k != nil && k.Name == "AfterDrain":
			call, ok := kv.Value.(*ast.CallExpr)
			if !ok {
				break
			}
			fn, _ := call.Fun.(*ast.Ident)
			var closes bool
			if len(call.Args) == 2 {
				sel, _ := call.Args[0].(*ast.SelectorExpr)
				x, _ := sel.X.(*ast.Ident)
				closes = sel != nil && x != nil && x.Name == "re" && sel.Sel.Name == "Close"
			}
			after = fn != nil && fn.Name == "afterDrain" && closes
		}
		return true
	})
	if !background || !drain || !after {
		t.Errorf("serve.Options: the jobs as Background %v, DrainTimeout jobDrain %v, AfterDrain afterDrain(re.Close, …) %v", background, drain, after)
	}
	if !renders {
		t.Error("residentRenderer does not get re: re — the engine afterDrain frees would not be the one the tools render on")
	}
	if !toolsJobs {
		t.Error("tools.Deps does not get Jobs: jobs — the tools would submit to a manager nobody drains")
	}
	for _, want := range []string{"mcptool.Options", "tools.Deps", "serve.Options"} {
		if !loggers[want] {
			t.Errorf("%s does not get Logger: logger (got %v)", want, loggers)
		}
	}
}

// A failure to guard stdout says what failed.
func TestAFailedStdoutGuardSaysWhat(t *testing.T) {
	orig := mcpClaim
	t.Cleanup(func() { mcpClaim = orig })
	mcpClaim = func() (*os.File, error) { return nil, errors.New("bad file descriptor") }
	if err := runMCP(nil); err == nil || !strings.Contains(err.Error(), "mcp: isolate stdout: bad file descriptor") {
		t.Errorf("err = %v", err)
	}
}

// The stdout claim is mcptool's serve.GuardStdout: it points fd 1 itself at
// stderr, which mcptool tests in a child process.
func TestTheStdoutClaimIsMcptoolsGuard(t *testing.T) {
	if reflect.ValueOf(mcpClaim).Pointer() != reflect.ValueOf(serve.GuardStdout).Pointer() {
		t.Error("mcpClaim is not serve.GuardStdout")
	}
}
