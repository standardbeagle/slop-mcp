---
sidebar_position: 1
slug: /intro
---

# Introduction to SLOP MCP

**Install 17 MCPs. Claude won't even notice.**

SLOP MCP is a Model Context Protocol (MCP) orchestration layer that lets you connect unlimited MCP servers to Claude without destroying your context window.

## The Problem

Traditional MCP setups have a fatal flaw: **every tool from every MCP floods your context**. Install 5 MCPs with 20 tools each, and you've just burned 100+ tool schemas before asking your first question.

```
Without SLOP MCP:
┌─────────────────────────────────────────────┐
│ Context Window (200k tokens)                │
├─────────────────────────────────────────────┤
│ 🔧 Tool schemas from MCP 1 (20 tools)       │
│ 🔧 Tool schemas from MCP 2 (15 tools)       │
│ 🔧 Tool schemas from MCP 3 (30 tools)       │
│ 🔧 Tool schemas from MCP 4 (25 tools)       │
│ 🔧 Tool schemas from MCP 5 (10 tools)       │
│ ─────────────────────────────────────────── │
│ 📝 Your actual conversation... (what's left)│
└─────────────────────────────────────────────┘
```

As described in Anthropic's [Code Execution with MCP](https://www.anthropic.com/engineering/code-execution-with-mcp) article, this context overload is a fundamental challenge. SLOP MCP addresses it with progressive tool discovery and in-environment script execution via the [SLOP language](/docs/reference/slop-language).

## The Solution

SLOP MCP exposes **just 8 meta-tools** regardless of how many MCPs you connect. Tool schemas are loaded on-demand when you search for them.

```
With SLOP MCP:
┌─────────────────────────────────────────────┐
│ Context Window (200k tokens)                │
├─────────────────────────────────────────────┤
│ 🔧 search_tools     🔧 execute_tool         │
│ 🔧 manage_mcps      🔧 auth_mcp             │
│ 🔧 get_metadata     🔧 run_slop             │
│ 🔧 slop_reference   🔧 slop_help            │
│ ─────────────────────────────────────────── │
│ 📝 Your entire conversation fits here!      │
│                                             │
│    (Tools loaded only when you need them)   │
└─────────────────────────────────────────────┘
```

## Key Features

### 🚀 Unlimited MCPs, Constant Context

Connect 17 MCPs or 170. Your context overhead stays the same: 8 tool schemas.

### 🔍 On-Demand Tool Discovery

Use `search_tools` to find what you need. Only matching tools get loaded into context.

```bash
# Search across all MCPs
search_tools query="file upload"

# Found 3 tools from 2 MCPs
# Only these 3 schemas hit your context!
```

### ⚡ Custom tools

Define a tool of your own that calls several MCPs. Its schema loads only when a search finds it. For example, with `customize_tools`:

```json
{
  "action": "define_custom",
  "name": "figma_page_names",
  "description": "List all page names in a Figma file.",
  "inputSchema": {
    "type": "object",
    "properties": {
      "file_key": {"type": "string", "description": "Figma file key"}
    },
    "required": ["file_key"]
  },
  "body": "doc = execute_tool(\"figma\", \"get_file\", {file_key: args[\"file_key\"]})\nmap(doc[\"pages\"], (p) -> p[\"name\"])",
  "scope": "project"
}
```

See [Custom Tools](/docs/concepts/customization#custom-tools).

### 🔐 OAuth That Actually Works

Authenticate to MCPs like Figma, Linear, or Dart with browser-based OAuth. Connection auto-reconnects after auth.

```bash
slop-mcp mcp auth login figma
# Browser opens, you authenticate
# MCP reconnects automatically with new credentials
```

### ✂ Caveman Your MCPs

Third-party MCPs ship verbose, generic descriptions written for everybody. [Rewrite any tool's metadata](/docs/concepts/customization) to match what your project actually uses — replace the description, document hardcoded parameter values, or wrap the whole thing in a custom SLOP tool with a minimal schema:

```bash
# Burn 420 tokens just describing one generate_image call?
# Override it with 30. Or wrap it in a custom thumbnail tool with one param.
```

Customizations stay at user, project, or local scope. Export as portable packs, commit to git, share with the team.

### 📡 Event Monitoring

Stream events from git hooks, builds, tests, CI, and MCP polling into Claude Code's [Monitor tool](/docs/concepts/monitoring):

```bash
# Start watching
slop-mcp monitor &

# Any script, hook, or tool can send events
slop-mcp message "commit a1b2c3f: fix auth flow"
slop-mcp message "tests: 43 passed in 1.2s"
make build && slop-mcp message "build ok"
```

### 📦 Flexible Configuration

Define MCPs at project, user, or local scope using KDL config files:

```kdl
mcp "math-mcp" {
    type "stdio"
    command "npx"
    args "@anthropic/math-mcp"
}

mcp "figma" {
    type "streamable"
    url "https://mcp.figma.com/mcp"
}
```

## Quick Example

Here's SLOP MCP in action with Claude Code:

```
User: Calculate 15% tip on $47.50

Claude: Let me search for calculation tools.

> search_tools query="calculate"
Found: math-mcp:calculate, math-mcp:evaluate

> execute_tool mcp_name="math-mcp" tool_name="calculate"
  parameters={"expression": "47.50 * 0.15"}
Result: 7.125

The 15% tip on $47.50 is $7.13.
```

**Only the `calculate` tool schema was loaded** - not the 50+ other tools from your connected MCPs.

## Ready to Start?

import Link from '@docusaurus/Link';

<div style={{display: 'flex', gap: '1rem', marginTop: '2rem'}}>
  <Link className="button button--primary button--lg" to="/docs/getting-started/installation">
    Install SLOP MCP
  </Link>
  <Link className="button button--secondary button--lg" to="/docs/examples/math-calculations">
    See Examples
  </Link>
</div>
