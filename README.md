# slop-mcp

**Install many MCPs without killing your context.**

slop-mcp is an MCP orchestrator that lets you connect dozens of MCP servers while exposing only 8 meta-tools to your agent. No more context window bloat from loading hundreds of tool definitions upfront.

```
Without slop-mcp:  50 MCPs × 20 tools = 1000 tool definitions in context
With slop-mcp:     50 MCPs × 20 tools = 8 tool definitions in context
```

## Documentation

- **[Quick Start Guide](https://dev.standardbeagle.com/slop-mcp/docs/getting-started/quick-start)** - Get running in 5 minutes
- **[Full Documentation](https://dev.standardbeagle.com/slop-mcp/)** - Complete guides and reference
- **[KDL Configuration](https://dev.standardbeagle.com/slop-mcp/docs/reference/kdl-config)** - Configuration reference
- **[CLI Reference](https://dev.standardbeagle.com/slop-mcp/docs/reference/cli)** - Command-line options

## Event Monitoring

slop-mcp integrates with [Claude Code's Monitor tool](https://docs.claude.ai/en/docs/claude-code/cli-usage#monitor) to stream events from any source — git hooks, build tools, CI pipelines, file watchers, or MCP servers.

![slop-mcp monitor demo](demo/monitor-demo.gif)

```bash
# Start watching for events (runs until killed)
slop-mcp monitor &

# Send events from anywhere — shell scripts, git hooks, CI, cron
slop-mcp message "commit a1b2c3f: fix auth token refresh"
slop-mcp message "build failed: src/auth.ts(42): TypeError"
slop-mcp message "tests: 43 passed in 1.2s"
slop-mcp message "deploy v0.14.0 → staging (healthy)"

# Or poll MCPs with a SLOP script
slop-mcp monitor watch-deploy.slop
```

Use with Claude Code:
```javascript
Monitor({
  command: "slop-mcp monitor",
  description: "build events",
  persistent: true
})
```

See the [Monitoring Guide](https://dev.standardbeagle.com/slop-mcp/docs/concepts/monitoring) for git hook templates, build wrappers, and SLOP polling scripts.

## Caveman Your MCPs

Third-party MCPs are written for everybody. They ship 400-token marketing-prose descriptions, deprecation caveats, twelve optional parameters you'll never set, and SDK history nobody asked for. Multiply across a dozen MCPs and that's your whole context budget — burned before the first user turn.

slop-mcp lets you **rewrite any MCP's metadata** to match what your project actually needs:

```
Before:  generate_image  →  420-token description, 14 params, 6 enums
After:   generate_image  →   30-token description, "use defaults" hints
Custom:  thumbnail       →   12-token description, 1 param (prompt)
```

Three progression levels:

1. **Caveman the descriptions** — replace verbose vendor prose with terse agent-friendly text. Original tool unchanged, agent sees only your version.
2. **Document hardcoded values** — for params your project never varies, the override description says "always pass X" instead of explaining the full enum.
3. **Wrap with a custom SLOP tool** — define a brand-new tool with a minimal schema (e.g. just `prompt`) that calls the underlying MCP with all the boilerplate baked in.

Customizations live at user, project, or local scope and can be exported as portable JSON packs and committed to git — your team gets the same compressed interface on clone.

See the [Customization Guide](https://dev.standardbeagle.com/slop-mcp/docs/concepts/customization) for the full image-MCP walkthrough and the `customize_tools` reference.

## The Problem

As described in Anthropic's article [Code Execution with MCP](https://www.anthropic.com/engineering/code-execution-with-mcp), current MCP implementations face two critical challenges:

1. **Context Window Overload**: When agents connect to many tools, loading all tool definitions upfront consumes excessive tokens. With thousands of connected tools, agents must process hundreds of thousands of tokens before even reading user requests.

2. **Intermediate Result Duplication**: Tool outputs repeatedly flow through the model's context. Transferring large documents between services forces the same data through the model between operations, potentially doubling token consumption.

The article proposes code execution within MCP as a solution—letting agents discover tools progressively and process data within the execution environment rather than shuttling everything through context.

## How slop-mcp Addresses These Issues

slop-mcp takes a different but complementary approach: instead of code execution, it provides an **orchestration layer** that aggregates multiple MCP servers while maintaining context efficiency.

### Progressive Tool Discovery

Rather than loading all tool definitions upfront, slop-mcp exposes just 8 meta-tools:

| Tool | Purpose |
|------|---------|
| `search_tools` | Find tools across all connected MCPs by name or description |
| `execute_tool` | Execute a specific tool on a specific MCP |
| `get_metadata` | Get full metadata (tools, prompts, resources) for connected MCPs |
| `run_slop` | Execute SLOP scripts with access to all MCPs |
| `manage_mcps` | Register/unregister MCPs at runtime |
| `auth_mcp` | Handle OAuth authentication for MCPs that require it |
| `slop_reference` | Search SLOP built-in functions by name or category |
| `slop_help` | Get full details for a specific SLOP function |

This means an agent connecting to slop-mcp sees **8 tool definitions** regardless of how many MCPs are connected or how many tools they expose. The agent discovers tools on-demand via `search_tools` and executes them via `execute_tool`.

### Lazy Connection & Async Startup

MCP servers connect asynchronously in the background:

```
Server starts → Immediately ready to serve
                ↓ (background)
                MCP #1 connecting...
                MCP #2 connecting...
                MCP #N connecting...
```

The server doesn't block waiting for all MCPs to connect. Tools become available progressively as their MCPs come online.

### In-Environment Script Execution

The `run_slop` tool allows executing structured scripts that can:
- Call multiple tools across different MCPs
- Process intermediate results without sending them back through the model
- Chain operations efficiently

This keeps large intermediate data within the execution environment, addressing the token duplication problem.

### Stop and Resume a Script

A script that fails can go on from where it stopped, also inside a loop or a function. The calls that worked are not made again. The error of `run_slop` has a `debug_token`, the line, and the `resume_modes` that can work:

```json
{"action": "inspect", "debug_token": "..."}
{"action": "resume", "debug_token": "...", "set": {"limit": 10}}
{"action": "resume", "debug_token": "...", "mode": "retry_call", "call": {"kwargs": {"id": 42}}}
{"action": "resume", "debug_token": "...", "mode": "accept_result", "result": {"id": 42}}
{"action": "abort", "debug_token": "..."}
```

- `inspect` shows the running functions, the start of each variable and the failed call. `"variables": ["name"]` gives those in full, up to 16 kB each.
- A failed call may have had effects, so it is made again only with `retry_call`. `call` changes parts of it. `accept_result` goes on with a result you give.
- `"breakpoints": [{"line": 12, "condition": "total > 100"}]` stops a run before a line, and so does `pause` in a script. Give them with `resume` to replace the old ones, `[]` for none.
- Each stop has a new token. An old one gets an error that names the current one.
- A script whose time is up can be resumed, too, and has its whole time again. The limit on loop rounds counts all runs of a script together.
- The script itself cannot be changed. One with `===SOURCE` sections runs as before, without a token.
- While a script is stopped, others may change what `store_*` and `mem_*` keep.
- A script that stopped inside the function given to `store_update` or `mem_update` can be resumed only if the stored value is a number, text or the like, not a list or map.
- `llm.last()` knows only the calls since the resume.

Stopped scripts are kept for 24 hours, 100 at most, in `debug/sessions` in the user's config directory. Older ones are deleted when slop-mcp starts or the next script stops. **The files hold the script's variables and what its calls were given and returned**, readable only by you. Set `SLOP_MCP_DEBUG_SESSIONS=off` in the environment of slop-mcp to keep none.

### Language Models in Scripts

A script can hand a step to a language model with `llm.call`, so that your agent does not read the raw data:

```python
tickets = helpdesk.list_tickets(state: "open")
llm.call(
    prompt: "Which of these is the most urgent?\n" + str(tickets),
    schema: {id: "int", reason: "string"}
)
```

The model comes from an `llm` block in the config. Any address that answers OpenAI's chat completions requests works, a local one too:

```kdl
llm {
    provider "openai" {
        base_url "https://api.openai.com/v1"
        api_key_env "OPENAI_API_KEY"   // the variable's name, never the key
        model "gpt-4o-mini"
    }
    provider "local" {
        base_url "http://localhost:11434/v1"
        model "llama3.2"
    }
    agent "triage" {
        system "You sort support tickets."
        tools "helpdesk.get_ticket"
    }
}
```

- The first provider that has its key is used. `provider: "local"` in a call or an agent picks one, without a fallback. There is no switch to another provider when a request fails.
- `agent: "triage"` starts from that agent's settings. What the call names itself wins.
- The model can use only the MCP tools in `tools`: `"mcp.tool"`, or `"mcp.*"` for all of one MCP. Whatever the model reads can influence which of them it calls, so name only tools you would let it use unasked. `max_rounds` (default 5) limits how often it is asked.
- With `schema`, an answer of another shape is an error. A name with `?` at its end is optional.
- `llm.last()` returns the provider, model, rounds and tokens of the last call.
- With a provider configured, a script of `run_slop` may take 5 minutes instead of 30 seconds.

What a script puts in a prompt goes to that provider. A project's `.slop-mcp.kdl` can add providers and name environment variables, just as it can start commands, so use only projects you trust.

### Efficient Tool Index

Tools are indexed locally when MCPs connect:
- Fuzzy search by name or description
- Filter by MCP name
- No network calls during search
- Thread-safe concurrent access

## Architecture

```
┌─────────────────────────────────────────────────────┐
│              slop-mcp Server                        │
│  ┌───────────────────────────────────────────────┐  │
│  │  8 Meta-Tools (constant context cost)         │  │
│  │  • search_tools    • execute_tool             │  │
│  │  • get_metadata    • run_slop                 │  │
│  │  • manage_mcps     • auth_mcp                 │  │
│  │  • slop_reference  • slop_help                │  │
│  └───────────────────────────────────────────────┘  │
│                          │                          │
│         ┌────────────────┼────────────────┐         │
│         ▼                ▼                ▼         │
│  ┌────────────┐  ┌────────────┐  ┌────────────┐    │
│  │  Registry  │  │ Tool Index │  │   Auth     │    │
│  │  (async)   │  │  (local)   │  │  (OAuth)   │    │
│  └─────┬──────┘  └────────────┘  └────────────┘    │
└────────┼────────────────────────────────────────────┘
         │
    ┌────┼────┬─────────────┐
    ▼    ▼    ▼             ▼
┌──────┐ ┌──────┐ ┌──────┐ ┌──────┐
│MCP #1│ │MCP #2│ │MCP #3│ │MCP #N│
│stdio │ │ SSE  │ │ HTTP │ │ ...  │
└──────┘ └──────┘ └──────┘ └──────┘
```

## Configuration

slop-mcp uses KDL configuration with three-tier scoping:

| Scope | File | Purpose |
|-------|------|---------|
| User | `~/.config/slop-mcp/config.kdl` | Cross-project defaults |
| Project | `.slop-mcp.kdl` | Git-tracked project config |
| Local | `.slop-mcp.local.kdl` | Git-ignored secrets |

Example configuration:

```kdl
mcp "filesystem" {
    command "npx"
    args "-y" "@anthropic/mcp-filesystem" "/path/to/allowed/dir"
}

mcp "github" {
    type "sse"
    url "https://mcp.github.com/sse"
    // OAuth handled automatically via auth_mcp tool
}
```

Import existing configurations:

```bash
slop-mcp mcp add-from-claude-desktop --user  # from Claude Desktop's config
slop-mcp mcp add-from-claude-code            # from Claude Code's settings
```

## Quick Start

### npm

```bash
npx @standardbeagle/slop-mcp
```

### PyPI

```bash
uvx slop-mcp
```

Or install globally:

```bash
# npm
npm install -g @standardbeagle/slop-mcp

# pip
pip install slop-mcp
```

### From Source

```bash
go install github.com/standardbeagle/slop-mcp/cmd/slop-mcp@latest
```

## Usage

### As an MCP Server (stdio)

```bash
slop-mcp serve
```

### With HTTP/SSE Transport

```bash
slop-mcp serve --port 8080
```

### Claude Desktop Configuration

Add to your Claude Desktop config:

```json
{
  "mcpServers": {
    "slop": {
      "command": "slop-mcp",
      "args": ["serve"]
    }
  }
}
```

## Comparison with Code Execution Approach

| Aspect | Code Execution (Article) | slop-mcp |
|--------|-------------------------|----------|
| Tool Discovery | Filesystem exploration | `search_tools` with fuzzy matching |
| Context Cost | Minimal (code interpreter) | Constant (8 meta-tools) |
| Data Processing | In-sandbox code | SLOP scripts via `run_slop` |
| Infrastructure | Secure sandbox required | Standard MCP servers |
| Flexibility | Full code execution | Structured tool orchestration |

Both approaches solve the same core problems. Code execution offers maximum flexibility but requires sandboxing infrastructure. slop-mcp provides a simpler deployment model while still achieving significant context efficiency gains.

## Related Projects

- [standardbeagle-tools](https://github.com/standardbeagle/standardbeagle-tools) - Claude Code plugin for slop-mcp integration

## License

MIT
