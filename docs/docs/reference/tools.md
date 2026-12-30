---
sidebar_position: 2
---

# Tools Reference

SLOP MCP exposes 8 meta-tools that provide access to all connected MCPs.

At start the server also sends instructions: the MCPs behind it, up to six tool names
of each, and how to call one.

## search_tools

Search for tools across all connected MCPs.

### Parameters

| Name | Type | Required | Description |
|------|------|----------|-------------|
| `query` | string | No | Search query (fuzzy matched) |
| `mcp_name` | string | No | Filter to specific MCP |
| `limit` | integer | No | Max results (default: 8, max: 100) |
| `offset` | integer | No | Results to skip |

### Response

Each hit has the first line of its description and its arguments, enough to call
`execute_tool` next. Required arguments come first; `?` marks an optional one:

```json
{
  "tools": [
    {
      "name": "calculate",
      "description": "Evaluate mathematical expressions",
      "mcp_name": "math-mcp",
      "args": "(expression: string, precision?: int)"
    }
  ],
  "total": 1,
  "limit": 8,
  "offset": 0,
  "has_more": false
}
```

Use `get_metadata` with `mcp_name` and `tool_name` for the full description and schema
of one tool. When nothing matches, `hint` names the MCPs that were searched, and those
whose tools are not known yet, such as one that is still connecting.

### Examples

```bash
# Search all MCPs
search_tools query="file upload"

# Search specific MCP
search_tools mcp_name="github" query="issue"

# List all tools from an MCP
search_tools mcp_name="math-mcp"
```

---

## execute_tool

Execute a tool on a specific MCP.

### Parameters

| Name | Type | Required | Description |
|------|------|----------|-------------|
| `mcp_name` | string | Yes | Target MCP name |
| `tool_name` | string | Yes | Tool to execute |
| `parameters` | object | No | Tool parameters |
| `fields` | array of strings | No | Return only these fields of a JSON answer |

### Response

Returns the tool's response, unchanged unless `fields` is given:

```json
{
  "content": [
    {
      "type": "text",
      "text": "Result: 42"
    }
  ]
}
```

### Examples

```bash
# Simple execution
execute_tool mcp_name="math-mcp" tool_name="calculate" \
  parameters={"expression": "2 + 2"}

# With complex parameters
execute_tool mcp_name="github" tool_name="create_issue" \
  parameters={
    "repo": "owner/repo",
    "title": "Bug report",
    "body": "Description here",
    "labels": ["bug", "priority-high"]
  }

# Only some fields of a long answer
execute_tool mcp_name="github" tool_name="search_issues" \
  parameters={"query": "is:open"} fields=["total_count", "items.number", "items.title"]
```

### Choosing fields

A field is a path with dots. It goes through lists, so `items.title` gives the title of
every item: `{"items": [{"title": "..."}, {"title": "..."}]}`. This applies to structured
content and to text that is JSON.

- A field that matches nothing is named in a note after the answer, with the fields the
  answer has. The answer then comes as text only, without structured content.
- An answer that is not a JSON object or list comes back whole, with a note.
- An error comes back whole.
- With `serve --direct-tools`, `execute_tool` is not listed, and the tools have no
  `fields`: they take the arguments of their own MCP. Use `run_slop` to shorten an
  answer there.

---

## manage_mcps

Manage MCP server connections.

### Parameters

| Name | Type | Required | Description |
|------|------|----------|-------------|
| `action` | string | Yes | Action: register, unregister, list, status |
| `name` | string | Conditional | MCP name (required for register/unregister) |
| `type` | string | No | Transport type (for register) |
| `command` | string | No | Command (for stdio) |
| `args` | array | No | Command arguments |
| `url` | string | No | URL (for http/sse/streamable) |
| `env` | object | No | Environment variables |
| `headers` | object | No | HTTP headers |

### Actions

#### register

Register a new MCP:

```bash
manage_mcps action="register" name="my-mcp" \
  type="stdio" command="npx" args=["my-mcp-package"]

manage_mcps action="register" name="figma" \
  type="streamable" url="https://mcp.figma.com/mcp"
```

#### unregister

Remove an MCP:

```bash
manage_mcps action="unregister" name="my-mcp"
```

#### list

List all MCPs:

```bash
manage_mcps action="list"
```

Response:

```json
{
  "mcps": [
    {
      "name": "math-mcp",
      "type": "stdio",
      "connected": true,
      "tool_count": 8
    }
  ]
}
```

#### status

Get detailed status:

```bash
manage_mcps action="status" name="figma"
```

---

## auth_mcp

Manage OAuth authentication for MCPs.

### Parameters

| Name | Type | Required | Description |
|------|------|----------|-------------|
| `action` | string | Yes | Action: login, logout, status, list |
| `name` | string | Conditional | MCP name (required for login/logout/status) |

### Actions

#### login

Initiate OAuth flow:

```bash
auth_mcp action="login" name="figma"
```

Opens browser for authentication. After completion:

```json
{
  "message": "Successfully authenticated with figma - connection re-established with new credentials",
  "status": {
    "server_name": "figma",
    "is_authenticated": true,
    "expires_at": "2024-01-15T10:30:00Z",
    "has_refresh_token": true
  }
}
```

#### logout

Remove authentication:

```bash
auth_mcp action="logout" name="figma"
```

#### status

Check auth status:

```bash
auth_mcp action="status" name="figma"
```

#### list

List authenticated MCPs:

```bash
auth_mcp action="list"
```

---

## get_metadata

Get full metadata for connected MCPs.

### Parameters

| Name | Type | Required | Description |
|------|------|----------|-------------|
| `mcp_name` | string | No | Filter to specific MCP |
| `tool_name` | string | No | One tool in full (use with `mcp_name`) |
| `verbose` | boolean | No | Full descriptions and schemas for every tool |
| `file_path` | string | No | Write full metadata to file |

### Response

Each tool is listed with the first line of its description and its arguments. With
`mcp_name` and `tool_name`, or `verbose`, it has the full description and
`input_schema` instead of `args`:

```json
{
  "metadata": [
    {
      "name": "math-mcp",
      "type": "stdio",
      "state": "connected",
      "tools": [
        {
          "name": "calculate",
          "description": "...",
          "args": "(expression: string, precision?: int)"
        }
      ],
      "prompts": [],
      "resources": [],
      "resource_templates": []
    }
  ]
}
```

### Examples

```bash
# Get all metadata
get_metadata

# Get specific MCP
get_metadata mcp_name="github"

# Write to file
get_metadata file_path="metadata.json"
```

---

## run_slop

Execute a SLOP script.

### Parameters

| Name | Type | Required | Description |
|------|------|----------|-------------|
| `script` | string | Conditional | Inline SLOP script |
| `file_path` | string | Conditional | Path to .slop file |

One of `script` or `file_path` is required.

### Examples

#### Inline Script

```bash
run_slop script='
result = math.calculate(expression: "100 * 1.15")
emit(result)
'
```

#### File Script

```bash
run_slop file_path="scripts/deploy.slop"
```

#### Recipes

```bash
run_slop recipe="list"
run_slop recipe="batch_collect"
```

### SLOP Script Syntax

```python
# Variables
tax_rate = 0.08

# MCP calls
result = math.calculate(expression: format("100 * (1 + {})", tax_rate))

# Conditionals
if result > 100:
    slack.post_message(channel: "#alerts", text: format("High value: {}", result))

# Loops
for item in items:
    processor.process(data: item)

# Pipes
[1, 2, 3, 4, 5] | filter((x) -> x > 2) | map((x) -> x * 10)
```

See the [SLOP Language Reference](/docs/reference/slop-language) for full syntax documentation.

---

## Error Handling

All tools return errors in a consistent format:

```json
{
  "error": {
    "code": "MCP_NOT_FOUND",
    "message": "MCP 'unknown' not found",
    "details": {
      "available_mcps": ["math-mcp", "github", "figma"]
    }
  }
}
```

---

## slop_reference

Search SLOP built-in functions by name, category, or description.

### Parameters

| Name | Type | Required | Description |
|------|------|----------|-------------|
| `query` | string | No | Search query for function names and descriptions |
| `category` | string | No | Filter by category (math, string, list, map, etc.) |
| `limit` | integer | No | Max results (default: 10) |
| `verbose` | boolean | No | Include full details (default: false, compact mode) |
| `list_categories` | boolean | No | Return category counts instead of functions |

### Examples

```bash
# Search for string functions
slop_reference query="string"

# List all categories
slop_reference list_categories=true

# Get verbose details for math functions
slop_reference category="math" verbose=true
```

---

## slop_help

Get full details for a specific SLOP built-in function.

### Parameters

| Name | Type | Required | Description |
|------|------|----------|-------------|
| `name` | string | Yes | Function name |

### Examples

```bash
# Get help for the map function
slop_help name="map"

# Get help for mem_save
slop_help name="mem_save"
```

---

## Error Handling

All tools return errors in a consistent format:

```json
{
  "error": {
    "code": "MCP_NOT_FOUND",
    "message": "MCP 'unknown' not found",
    "details": {
      "available_mcps": ["math-mcp", "github", "figma"]
    }
  }
}
```

### Error Codes

| Code | Description |
|------|-------------|
| `MCP_NOT_FOUND` | MCP not registered |
| `TOOL_NOT_FOUND` | Tool not found in MCP |
| `AUTH_REQUIRED` | MCP requires authentication |
| `AUTH_EXPIRED` | Token expired, re-auth needed |
| `CONNECTION_FAILED` | Failed to connect to MCP |
| `EXECUTION_FAILED` | Tool execution failed |
| `INVALID_PARAMS` | Invalid parameters provided |
