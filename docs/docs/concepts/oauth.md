---
sidebar_position: 3
---

# OAuth Authentication

Many MCPs require authentication to access their services. SLOP MCP provides seamless OAuth support with automatic reconnection.

## Supported MCPs

OAuth works with any MCP that implements the MCP OAuth specification, including:

- **Figma** - Design file access
- **Linear** - Issue tracking
- **Dart** - Project management
- **Notion** - Workspace access
- **Slack** - Channel messaging
- **GitHub** (OAuth apps) - Repository access

## Quick Start

### Login

```bash
slop-mcp mcp auth login figma
```

This will:
1. Open your default browser
2. Redirect to the MCP's OAuth consent page
3. After you authorize, capture the token
4. Store the token

A running slop-mcp uses the new login with its next call to that MCP.

### Check Status

```bash
slop-mcp mcp auth status figma
```

Output:
```
Figma authentication status:
  Authenticated: Yes
  Expires: 2024-01-15T10:30:00Z
  Has refresh token: Yes
```

### Logout

```bash
slop-mcp mcp auth logout figma
```

## Using in Claude Code

With the SLOP MCP plugin, authentication is available via the `auth_mcp` tool:

```
User: I need to access my Figma designs

Claude: Let me authenticate with Figma.

> auth_mcp action="login" name="figma"

Opening browser for OAuth authentication...
Successfully authenticated with figma - connection re-established with new credentials

Now I can access your Figma files. What would you like to do?
```

## Auto-Reconnection

**New in v0.3.0**: After successful authentication, SLOP MCP automatically:

1. Stores the OAuth token securely
2. Disconnects the existing MCP connection
3. Reconnects with the new credentials
4. Re-indexes available tools

No manual reconnection needed!

```
Before v0.3.0:
1. auth login figma
2. (manually) mcp remove figma
3. (manually) mcp add figma ...
4. Now it works

After v0.3.0:
1. auth login figma
2. It just works ✓
```

## Token Storage

Tokens are stored in `auth.json` in slop-mcp's user config directory (`~/.config/slop-mcp/` on Linux). The file is not encrypted; only your user account can read it.

A login belongs to the server it was made for. If you change an MCP's `url` to another server, log in again. After a redirect to another origin (scheme, host or port), neither the login nor the MCP's configured `headers` are sent there: put the final address into the config.

## Token Refresh

SLOP MCP refreshes a token when it is about to expire, and when the server refuses it. If that does not help, the MCP goes to the state `needs_auth`, and calls to it say how to log in. The next call after the login connects.

## Configuration for OAuth MCPs

OAuth MCPs must use HTTP transport (streamable or SSE):

```kdl
mcp "figma" {
    type "streamable"
    url "https://mcp.figma.com/mcp"
}

mcp "linear" {
    type "sse"
    url "https://mcp.linear.app/sse"
}
```

:::warning
OAuth does not work with `stdio` transport MCPs. The MCP must expose an HTTP endpoint.
:::

## Troubleshooting

### "OAuth flow failed"

1. Check your internet connection
2. Verify the MCP URL is correct
3. Ensure the MCP supports OAuth

```bash
# Verify MCP is reachable
curl https://mcp.figma.com/.well-known/oauth-authorization-server
```

### "Authentication required"

Log in again:

```bash
slop-mcp mcp auth login figma
```

If the MCP has an `Authorization` header in its config and no stored login, the server did not accept that header: correct it there and restart slop-mcp.

### Browser doesn't open

The command prints the sign-in URL. Open it in a browser on the same machine: the answer goes to a local address.

### "Connection failed after auth"

Check that the MCP is properly configured:

```bash
slop-mcp mcp list
# Should show: figma (streamable) - connected
```

If disconnected, try:

```bash
slop-mcp mcp remove figma
slop-mcp mcp add figma -t streamable https://mcp.figma.com/mcp
slop-mcp mcp auth login figma
```

## Security Best Practices

1. **Don't share tokens** - Tokens are personal credentials
2. **Use MCP-specific scopes** - Only authorize needed permissions
3. **Rotate periodically** - Logout and re-login monthly
4. **Audit access** - Check MCP provider's connected apps page

## API Reference

### auth_mcp Tool

```json
{
  "action": "login" | "logout" | "status" | "list",
  "name": "mcp-name"  // Required for login/logout/status
}
```

### CLI Commands

```bash
# Authenticate
slop-mcp mcp auth login <name>

# Check status
slop-mcp mcp auth status <name>

# Remove token
slop-mcp mcp auth logout <name>

# List all authenticated MCPs
slop-mcp mcp auth list
```
