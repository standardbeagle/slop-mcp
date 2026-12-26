package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/builtins"
	"github.com/standardbeagle/slop/pkg/slop"
)

func TestParseMonitorArgs(t *testing.T) {
	tests := []struct {
		name        string
		args        []string
		wantFile    string
		wantInline  string
		wantRecipe  string
		wantHelp    bool
		wantTimeout time.Duration
		wantErr     bool
	}{
		{name: "watch messages only", args: nil},
		{name: "script file", args: []string{"watch.slop"}, wantFile: "watch.slop"},
		{name: "inline script", args: []string{"-e", `print("ok")`}, wantInline: `print("ok")`},
		{name: "timeout equals", args: []string{"--timeout=30s"}, wantTimeout: 30 * time.Second},
		{name: "timeout separate", args: []string{"--timeout", "2m"}, wantTimeout: 2 * time.Minute},
		{name: "help", args: []string{"-h"}, wantHelp: true},
		{name: "missing inline", args: []string{"-e"}, wantErr: true},
		{name: "missing timeout", args: []string{"--timeout"}, wantErr: true},
		{name: "bad timeout", args: []string{"--timeout=0"}, wantErr: true},
		{name: "unknown option", args: []string{"--verbose"}, wantErr: true},
		{name: "extra positional", args: []string{"a.slop", "b.slop"}, wantErr: true},
		{name: "recipe with parameters", args: []string{"--recipe", "monitor_poll_delta", "-e", "1"}, wantInline: "1", wantRecipe: "monitor_poll_delta"},
		{name: "recipe equals", args: []string{"--recipe=monitor_poll_delta"}, wantRecipe: "monitor_poll_delta"},
		{name: "missing recipe", args: []string{"--recipe"}, wantErr: true},
		{name: "file and recipe", args: []string{"a.slop", "--recipe", "monitor_poll_delta"}, wantErr: true},
		{name: "file and inline", args: []string{"a.slop", "-e", "1"}, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseMonitorArgs(tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got options %#v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseMonitorArgs: %v", err)
			}
			if got.scriptFile != tt.wantFile {
				t.Fatalf("scriptFile = %q, want %q", got.scriptFile, tt.wantFile)
			}
			if got.inlineScript != tt.wantInline {
				t.Fatalf("inlineScript = %q, want %q", got.inlineScript, tt.wantInline)
			}
			if got.recipe != tt.wantRecipe {
				t.Fatalf("recipe = %q, want %q", got.recipe, tt.wantRecipe)
			}
			if got.showHelp != tt.wantHelp {
				t.Fatalf("showHelp = %v, want %v", got.showHelp, tt.wantHelp)
			}
			if got.timeout != tt.wantTimeout {
				t.Fatalf("timeout = %v, want %v", got.timeout, tt.wantTimeout)
			}
		})
	}
}

// The recipe runs in the monitor's own runtime: only it has changed().
func TestMonitorScript_RecipeAfterItsParameters(t *testing.T) {
	script, err := monitorScript(monitorOptions{
		recipe:       "monitor_poll_delta",
		inlineScript: `store_set("mcp_name", "m")` + "\n" + `store_set("tool_name", "t")` + "\n" + `store_set("interval", 7)`,
	})
	if err != nil {
		t.Fatal(err)
	}

	rt := builtins.NewRuntime()
	defer rt.Close()
	registerMonitorBuiltins(rt)
	rt.RegisterExternalService("m", answerOK{})
	var slept any
	rt.RegisterBuiltin("sleep", func(args []slop.Value, _ map[string]slop.Value) (slop.Value, error) {
		slept = slop.ValueToGo(args[0])
		return nil, errors.New("one poll is enough")
	})

	if _, err := builtins.RunScriptContext(t.Context(), rt, script); err == nil || !strings.Contains(err.Error(), "one poll is enough") {
		t.Fatalf("the recipe did not reach its first pause: %v", err)
	}
	if slept != int64(7) {
		t.Fatalf("slept %v, want 7", slept)
	}

	if _, err := monitorScript(monitorOptions{recipe: "nope"}); err == nil {
		t.Fatal("an unknown recipe must be refused")
	}
}

type answerOK struct{}

func (answerOK) Call(string, []slop.Value, map[string]slop.Value) (slop.Value, error) {
	return slop.NewStringValue("ok"), nil
}
