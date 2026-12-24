---
sidebar_position: 3
---

# KDL Configuration Reference

SLOP MCP uses [KDL (KDL Document Language)](https://kdl.dev/) for configuration files.

## File Locations

| File | Scope | Purpose |
|------|-------|---------|
| `.slop-mcp.local.kdl` | Local | Personal overrides, gitignored |
| `.slop-mcp.kdl` | Project | Shared config, committed |
| `~/.config/slop-mcp/config.kdl` | User | Global defaults |

## MCP Definition

### Basic Structure

```kdl
mcp "<name>" {
    type "<type>"
    // ... transport-specific options
}
```

### Transport Types

#### stdio (default)

For command-line MCPs:

```kdl
mcp "my-mcp" {
    type "stdio"
    command "<executable>"
    args "<arg1>" "<arg2>" ...
    env {
        KEY "value"
    }
}
```

| Property | Type | Required | Description |
|----------|------|----------|-------------|
| `type` | string | No | "stdio" (default) |
| `command` | string | Yes | Executable command |
| `args` | strings | No | Command arguments |
| `env` | block | No | Environment variables (merged with system env), passed literally |

Example:

```kdl
mcp "filesystem" {
    type "stdio"
    command "npx"
    args "@anthropic/filesystem-mcp" "./src" "./docs"
}

mcp "custom" {
    command "python"
    args "-m" "my_server"
    env {
        DEBUG "true"
        LOG_LEVEL "info"
    }
}
```

#### streamable (HTTP)

For HTTP MCPs with streaming:

```kdl
mcp "my-mcp" {
    type "streamable"
    url "<endpoint>"
    headers {
        KEY "value"
    }
}
```

| Property | Type | Required | Description |
|----------|------|----------|-------------|
| `type` | string | Yes | "streamable" or "http" |
| `url` | string | Yes | HTTP endpoint URL |
| `headers` | block | No | HTTP headers |

Example:

```kdl
mcp "figma" {
    type "streamable"
    url "https://mcp.figma.com/mcp"
}

mcp "custom-api" {
    type "http"
    url "https://api.example.com/mcp"
    headers {
        X-API-Key "literal-value"
    }
}
```

#### sse (Server-Sent Events)

For SSE-based MCPs:

```kdl
mcp "my-mcp" {
    type "sse"
    url "<endpoint>"
    headers {
        KEY "value"
    }
}
```

| Property | Type | Required | Description |
|----------|------|----------|-------------|
| `type` | string | Yes | "sse" |
| `url` | string | Yes | SSE endpoint URL |
| `headers` | block | No | HTTP headers |

## Environment Variables

### Values are literal

`env` and `headers` values are passed to the server exactly as written. There is
no `${VAR}` expansion. Writing `API_KEY "${MY_API_KEY}"` sends the server the
thirteen characters `${MY_API_KEY}`, not the value of that variable.

Expansion does exist for CLI tools declared with `tool`, where it is opt-in per
tool via `expand_env true`. It has never applied to `mcp` blocks.

### Shell Expansion

To compute a value, run the server under a shell and let the shell do it:

```kdl
mcp "my-mcp" {
    command "sh"
    args "-c" "MY_VAR=$(cat /path/to/file) exec node server.js"
}
```

### Secrets: use a secret store, not `env`

A token written into `env` is a plaintext secret in a config file. It survives
in backups, in anything that syncs the file, and in the output of any command
that prints the config while debugging.

Instead, start the server through a secret store's runner, so the value goes
straight into the server's environment and never into slop-mcp's config or logs.
With BeagleTerm's secrets:

```kdl
mcp "figma-query" {
    command "beaglectl"
    args "secret" "run" "FIGMA_ACCESS_TOKEN" "--" "figma-query"
}
```

Any runner of the form `<tool> run … -- <command>` works the same way. Give its
full path if agents start from a shell whose `PATH` omits it, and keep using
`env` for everything that is not a secret.

## Comments

KDL supports two comment styles:

```kdl
// Single-line comment

/*
 * Multi-line
 * comment
 */

mcp "example" {
    type "stdio"
    command "npx"
    // This MCP is for development only
    args "dev-mcp"
}
```

## Complete Example

```kdl
// ===========================================
// SLOP MCP Configuration
// ===========================================

// -----------------------------
// Development Tools
// -----------------------------

mcp "filesystem" {
    type "stdio"
    command "npx"
    args "@anthropic/filesystem-mcp" "./src" "./tests" "./docs"
}

mcp "git" {
    type "stdio"
    command "npx"
    args "@anthropic/git-mcp"
}

// -----------------------------
// Math & Computation
// -----------------------------

mcp "math-mcp" {
    type "stdio"
    command "npx"
    args "@andylbrummer/math-mcp"
}

// -----------------------------
// Cloud Services (OAuth)
// -----------------------------

mcp "figma" {
    type "streamable"
    url "https://mcp.figma.com/mcp"
}

mcp "linear" {
    type "streamable"
    url "https://mcp.linear.app/mcp"
}

mcp "github" {
    type "streamable"
    url "https://mcp.github.com/mcp"
}

// -----------------------------
// Custom MCPs
// -----------------------------

mcp "my-analyzer" {
    type "stdio"
    command "python"
    args "-m" "analyzer.server"
    env {
        PYTHONPATH "/home/me/projects/analyzer"
        LOG_LEVEL "info"
    }
}

mcp "internal-api" {
    type "http"
    url "https://internal.company.com/mcp"
    headers {
        Authorization "Bearer <token>"
        X-Team "engineering"
    }
}
```

## Validation

Check your configuration:

```bash
slop-mcp mcp list
```

If there are syntax errors, you'll see:

```
Error loading config: .slop-mcp.kdl:15:3 - unexpected token
```

## Tips

### 1. Use Quotes for Values with Spaces

```kdl
mcp "my-mcp" {
    args "path with spaces" "another arg"
}
```

### 2. Escape Special Characters

```kdl
mcp "my-mcp" {
    env {
        QUERY "SELECT * FROM \"users\""
    }
}
```

### 3. Multi-line Strings

```kdl
mcp "my-mcp" {
    env {
        LONG_VALUE r#"
            This is a
            multi-line
            value
        "#
    }
}
```

### 4. Organize with Comments

Group related MCPs with comment headers for clarity.

### 5. Keep Secrets Out of Config Entirely

Prefer a secret store over a literal in any file, local or not. Gitignoring a config
keeps it off the remote; it does not keep it out of backups, out of a synced
home directory, or out of a terminal that printed the file while debugging.

```kdl
mcp "secret-mcp" {
    command "beaglectl"
    args "secret" "run" "MY_SERVICE_KEY" "--" "secret-server"
}
```

## Migration from JSON

If you have JSON MCP configs, convert them:

```bash
# From Claude Desktop config
slop-mcp mcp add-from-claude-desktop

# From JSON string
slop-mcp mcp add-json my-mcp '{"command": "npx", "args": ["my-mcp"]}'
```
