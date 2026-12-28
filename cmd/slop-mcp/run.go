package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/builtins"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/logging"
	"github.com/standardbeagle/slop-mcp/internal/registry"
	"github.com/standardbeagle/slop-mcp/internal/server"
	"github.com/standardbeagle/slop/pkg/slop"
)

func cmdRun(args []string) {
	opts, err := parseRunArgs(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		printRunUsage()
		os.Exit(1)
	}
	if opts.showHelp {
		printRunUsage()
		return
	}

	// Get script content
	var script string
	if opts.inlineScript != "" {
		script = opts.inlineScript
	} else {
		data, err := os.ReadFile(opts.scriptFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error reading script file: %v\n", err)
			os.Exit(1)
		}
		script = string(data)
	}

	// Load merged three-tier config (same path as serve)
	cwd, err := currentWorkingDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	cfg, err := config.Load(cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		os.Exit(1)
	}

	// Create SLOP runtime with a MaxDuration matching --timeout so a runaway
	// script self-terminates even if it ignores context. Round up so a
	// sub-second timeout still yields at least 1s (0 would disable the limit).
	maxDurationSecs := int64((opts.timeout + time.Second - 1) / time.Second)
	rt := builtins.NewRuntimeWithConfig(slop.Config{
		MaxDuration: maxDurationSecs,
	})
	defer rt.Close()

	// Register built-in functions
	builtins.RegisterCrypto(rt)
	builtins.RegisterSlopSearch(rt)
	builtins.RegisterJWT(rt)
	builtins.RegisterTemplate(rt)

	// Cancel on a signal as well as the timeout so Ctrl-C stops execution.
	baseCtx, stop := signal.NotifyContext(context.Background(), stopSignals()...)
	defer stop()
	ctx, cancel := context.WithTimeout(baseCtx, opts.timeout)
	defer cancel()

	// The script's MCPs. Each one connects on its first call.
	reg := configuredRegistry(cfg)
	defer reg.Close()
	server.RegisterLLM(ctx, rt, cfg.LLM, reg)
	server.RegisterMCPServices(ctx, rt, reg, logging.Default())

	// Execute script under the timeout/signal context.
	result, err := builtins.RunScriptContext(ctx, rt, script)
	if err != nil {
		// First, as os.Exit runs no defers, and writing to a closed pipe ends us.
		reg.Close()
		fmt.Fprintf(os.Stderr, "Script execution error: %v\n", err)
		os.Exit(1)
	}

	if err := printRunOutput(os.Stdout, result, rt.Emitted(), opts.outputJSON); err != nil {
		reg.Close()
		fmt.Fprintf(os.Stderr, "Error writing the output: %v\n", err)
		os.Exit(1)
	}
}

// printRunOutput prints what a script returned and emitted. A script without a
// result prints none, and "result": null as JSON.
func printRunOutput(w io.Writer, result slop.Value, emittedValues []slop.Value, asJSON bool) error {
	plainResult := plainValue(slop.ValueToGo(result))
	emitted := make([]any, 0, len(emittedValues))
	for _, v := range emittedValues {
		emitted = append(emitted, plainValue(slop.ValueToGo(v)))
	}

	if asJSON {
		pretty, err := json.MarshalIndent(map[string]any{"result": plainResult, "emitted": emitted}, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, string(pretty))
		return err
	}

	var out strings.Builder
	if plainResult != nil {
		fmt.Fprintln(&out, formatAnyValue(plainResult))
	}
	if len(emitted) > 0 {
		fmt.Fprintln(&out, "\nEmitted values:")
		for i, v := range emitted {
			fmt.Fprintf(&out, "  [%d] %s\n", i, formatAnyValue(v))
		}
	}
	_, err := io.WriteString(w, out.String())
	return err
}

type runOptions struct {
	scriptFile   string
	inlineScript string
	timeout      time.Duration
	outputJSON   bool
	showHelp     bool
}

func parseRunArgs(args []string) (runOptions, error) {
	opts := runOptions{timeout: 5 * time.Minute}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--help" || arg == "-h":
			opts.showHelp = true
		case arg == "-e":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("-e requires a script value")
			}
			i++
			opts.inlineScript = args[i]
		case arg == "--json":
			opts.outputJSON = true
		case arg == "--timeout":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("--timeout requires a value")
			}
			i++
			timeout, err := parseTimeoutValue(args[i])
			if err != nil {
				return opts, err
			}
			opts.timeout = timeout
		case strings.HasPrefix(arg, "--timeout="):
			timeout, err := parseTimeoutValue(strings.TrimPrefix(arg, "--timeout="))
			if err != nil {
				return opts, err
			}
			opts.timeout = timeout
		case strings.HasPrefix(arg, "-"):
			return opts, fmt.Errorf("unknown option %q", arg)
		default:
			if opts.scriptFile != "" {
				return opts, fmt.Errorf("only one script file may be provided")
			}
			opts.scriptFile = arg
		}
	}

	if opts.showHelp {
		return opts, nil
	}
	if opts.scriptFile == "" && opts.inlineScript == "" {
		return opts, fmt.Errorf("either script file or -e '<script>' is required")
	}
	if opts.scriptFile != "" && opts.inlineScript != "" {
		return opts, fmt.Errorf("script file and -e cannot both be provided")
	}

	return opts, nil
}

// parseTimeoutValue parses a --timeout value: either a Go duration string
// ("30s", "5m") or a bare number of seconds ("300").
func parseTimeoutValue(s string) (time.Duration, error) {
	if d, err := time.ParseDuration(s); err == nil {
		if d <= 0 {
			return 0, fmt.Errorf("--timeout must be positive, got %q", s)
		}
		return d, nil
	}
	secs, err := strconv.Atoi(s)
	if err != nil || secs <= 0 {
		return 0, fmt.Errorf("invalid --timeout value %q: expected seconds (e.g. 300) or a duration (e.g. \"30s\", \"5m\")", s)
	}
	return time.Duration(secs) * time.Second, nil
}

// configuredRegistry returns a registry that knows every MCP of cfg and has
// connected none.
func configuredRegistry(cfg *config.Config) *registry.Registry {
	reg := registry.New()
	for _, mcpCfg := range cfg.MCPs {
		reg.SetConfigured(mcpCfg)
	}
	return reg
}

// plainValue replaces the errors in a value of slop.ValueToGo by their text:
// JSON writes a Go error as {}.
func plainValue(v any) any {
	switch val := v.(type) {
	case error:
		return val.Error()
	case []any:
		for i, elem := range val {
			val[i] = plainValue(elem)
		}
	case map[string]any:
		for k, elem := range val {
			val[k] = plainValue(elem)
		}
	}
	return v
}

func formatAnyValue(v any) string {
	if v == nil {
		return "null"
	}

	switch val := v.(type) {
	case string:
		return val
	case nil:
		return "null"
	default:
		data, err := json.MarshalIndent(val, "", "  ")
		if err != nil {
			return fmt.Sprintf("%v", val)
		}
		return string(data)
	}
}

func printRunUsage() {
	fmt.Print(`slop-mcp run - Execute SLOP scripts

Usage:
  slop-mcp run <script.slop>       Execute a script file
  slop-mcp run -e '<script>'       Execute an inline script

Options:
  -e '<script>'      Execute inline script
  --json             Output as JSON
  --timeout <value>  Execution timeout: seconds or duration like "30s", "5m"
  --timeout=<value>  Same as --timeout <value>
                     (default: 300)
  --help, -h         Show this help

This command executes SLOP scripts with access to all configured MCPs.
MCPs are loaded from user, project, and local config files.

Examples:
  slop-mcp run hello.slop              # Execute script file
  slop-mcp run -e 'emit("hello")'      # Execute inline script
  slop-mcp run -e 'fs.list_files(path: "/tmp")' --json

Notes:
  - An MCP is connected when the script first calls it
  - Script execution is standalone (no running server needed)
  - Use emit(value) in scripts to output values
`)
}
