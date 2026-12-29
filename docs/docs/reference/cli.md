---
sidebar_position: 1
---

# CLI Reference

Complete reference for the `slop-mcp` command-line interface.

## Global Options

```bash
slop-mcp [command] [options]

Options:
  --version, -v    Show version
  --help, -h       Show help
```

## Commands

### serve

Start the SLOP MCP server (for use with Claude Code):

```bash
slop-mcp serve [options]

Options:
  --port, -p       Port for HTTP transport (default: stdio)
  --direct-tools   List the tools of the MCPs as this server's own
```

#### --direct-tools

For clients that load tool definitions on demand, such as Claude Code. Their own
search finds a tool with its schema, so the second search in slop-mcp falls away.

- Each tool of an MCP is listed as `server__tool`, with its schema, its
  annotations (such as read-only) and your
  [customizations](../concepts/customization.md). Local CLI tools are listed as
  `cli__cli_name`, custom tools as `_custom__name`.
- `search_tools`, `get_metadata` and `execute_tool` are not listed. The other
  tools are, `run_slop` among them.
- The list follows the MCPs: clients are told when tools come, change or go.
- An MCP whose tools are not known, because it never connected or a reconnect
  failed, has nothing listed. `manage_mcps` shows its state and reconnects it.

It is off by default, and you set it for each client. slop-mcp cannot tell whether
a client loads on demand, and one that does not gets every definition at once.

```bash
claude mcp add slop-mcp -- slop-mcp serve --direct-tools
```

### mcp

Manage MCP servers.

#### mcp add

Add an MCP to configuration:

```bash
slop-mcp mcp add <name> <command> [args...]
slop-mcp mcp add <name> [options] -- <command> [args...]

Options:
  -l, --local      Add to local config (.slop-mcp.local.kdl)
  -p, --project    Add to project config (.slop-mcp.kdl) [default]
  -u, --user       Add to user config (~/.config/slop-mcp/config.kdl)
  -s, --scope      Set scope: local, project, or user

  -t, --transport  Transport type: stdio (default), sse, http, streamable
  --url            URL for HTTP transports
  --env            Environment variables (KEY=VALUE)

Examples:
  # Add stdio MCP
  slop-mcp mcp add math-mcp npx @anthropic/math-mcp

  # A command with options that slop-mcp has too: put "--" before it
  slop-mcp mcp add web -- uvx my-server -p 8080

  # Add HTTP MCP
  slop-mcp mcp add figma -t streamable --url https://mcp.figma.com/mcp

  # Add to user config
  slop-mcp mcp add -u my-global npx my-global-mcp

  # With environment variables
  slop-mcp mcp add my-mcp node server.js --env API_KEY=secret
```

#### mcp add-json

Add an MCP from a JSON configuration:

```bash
slop-mcp mcp add-json <name> '<json>'

Options:
  -l, --local      Add to local config
  -p, --project    Add to project config [default]
  -u, --user       Add to user config

Example:
  slop-mcp mcp add-json my-mcp '{"command": "npx", "args": ["my-mcp"]}'
```

#### mcp remove

Remove an MCP from configuration:

```bash
slop-mcp mcp remove <name>

Options:
  -l, --local      Remove from local config
  -p, --project    Remove from project config [default]
  -u, --user       Remove from user config
```

#### mcp list

List all configured MCPs:

```bash
slop-mcp mcp list [options]

Options:
  --json           Output as JSON
  --verbose        Show full configuration

Output:
  MCPs:
    math-mcp (stdio) from project - connected, 8 tools
    figma (streamable) from user - needs auth
    my-local (stdio) from local - connected, 3 tools
```

#### mcp metadata

Show full metadata for all MCPs:

```bash
slop-mcp mcp metadata [options]

Options:
  --mcp <name>     Filter to specific MCP
  --json           Output as JSON
  -o, --output     Write to file

Example:
  slop-mcp mcp metadata --mcp figma --json > figma-tools.json
```

### mcp auth

Manage OAuth authentication.

#### mcp auth login

Authenticate with an MCP:

```bash
slop-mcp mcp auth login <name> [options]

Options:
  --force          Force re-authentication
  --no-browser     Print URL instead of opening browser

Example:
  slop-mcp mcp auth login figma
  # Opens browser, completes OAuth, reconnects automatically
```

#### mcp auth logout

Remove authentication:

```bash
slop-mcp mcp auth logout <name>
```

#### mcp auth status

Check authentication status:

```bash
slop-mcp mcp auth status <name>

Output:
  figma authentication status:
    Authenticated: Yes
    Expires: 2024-01-15T10:30:00Z
    Has refresh token: Yes
```

#### mcp auth list

List all authenticated MCPs:

```bash
slop-mcp mcp auth list

Output:
  Authenticated MCPs:
    figma - expires 2024-01-15
    linear - expires 2024-01-20
    dart - expires 2024-01-18
```

### monitor

Run a SLOP script as a Claude Code Monitor event source. Each `print()` call in the script becomes a Monitor notification. Also watches for messages sent via `slop-mcp message`.

```bash
slop-mcp monitor [script.slop]
slop-mcp monitor -e '<script>'
slop-mcp monitor                   # Watch for messages only

Options:
  -e '<script>'        Execute inline script
  --timeout=<secs>     Stop after N seconds (default: no timeout)
```

Without a script, the monitor just watches for incoming messages — perfect for aggregating events from git hooks, build scripts, and CI pipelines.

**Built-in functions** (in addition to standard SLOP):

| Function | Description |
|----------|-------------|
| `changed(key, value)` | Returns `true` if value differs from last call with same key |
| `mem_save` / `mem_load` | Persistent memory across restarts (standard SLOP) |

**Examples:**

```bash
# Watch for messages only
slop-mcp monitor --timeout=300 &
slop-mcp message "deploy started"

# Poll an MCP for changes
slop-mcp monitor -e '
  for _ in range(999999999):
      health = myapi.get_health()
      if changed("health", health):
          print("health: " + str(health))
      sleep(30)
'

# Use with Claude Code Monitor tool
# Monitor({ command: "slop-mcp monitor", persistent: true })
```

### message

Send a message to a running `slop-mcp monitor`. The message appears as a line on the monitor's stdout, becoming a Claude Code Monitor notification.

```bash
slop-mcp message <text...>

Examples:
  slop-mcp message "deploy started"
  slop-mcp message "build failed: exit code 1"

  # Chain with any command
  make build && slop-mcp message "build ok" || slop-mcp message "build failed"

  # Use in git hooks
  echo 'slop-mcp message "commit $(git log -1 --format=%h): $(git log -1 --format=%s)"' \
    >> .git/hooks/post-commit
```

### run

Execute a SLOP script:

```bash
slop-mcp run <script.slop>
slop-mcp run -e '<script>'

Options:
  -e '<script>'      Execute an inline script
  --json             Output as JSON
  --timeout <value>  Seconds, or a duration like "30s" or "5m" (default: 300)

Example:
  slop-mcp run scripts/deploy.slop --timeout 5m
```

### version

Show version information:

```bash
slop-mcp version

Output:
  slop-mcp v0.3.0
  Built with OAuth support
```

## Environment Variables

| Variable | Description |
|----------|-------------|
| `SLOP_CONFIG` | Path to config file |
| `SLOP_LOG_LEVEL` | Log level (debug, info, warn, error) |
| `BROWSER` | Browser to use for OAuth |
| `NO_COLOR` | Disable colored output |

## Exit Codes

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | General error |
| 2 | Configuration error |
| 3 | Authentication error |
| 4 | MCP connection error |

## Configuration Files

SLOP MCP looks for configuration in this order:

1. `.slop-mcp.local.kdl` (local, gitignored)
2. `.slop-mcp.kdl` (project)
3. `~/.config/slop-mcp/config.kdl` (user)

All configs are merged, with local taking precedence.
