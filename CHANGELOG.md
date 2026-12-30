# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- **Tool annotations.** `search_tools`, `slop_reference`, `slop_help` and `agnt_watch` are marked as read-only, so a client that asks before a tool may change something need not ask for them. `get_metadata` is not marked, as its `file_path` writes a file. With `serve --direct-tools` each tool has the annotations its MCP gives it, and `get_metadata` shows them for one tool or with `verbose`. For an MCP whose tools are cached already, they appear when its list is next refreshed.
- **`execute_tool` returns only the fields you name.** `fields: ["total", "items.title"]` cuts a JSON answer down to these, also through lists, in structured content and in text. A field that matches nothing is named in a note. Errors and answers that are not JSON come back whole, and without `fields` nothing changes.

## [0.19.0] - 2026-12-30

### Added

- **`serve --direct-tools` for clients that load tool definitions on demand.** The tools of the MCPs are listed as this server's own, as `server__tool`, in place of `search_tools`, `get_metadata` and `execute_tool`, so the client's own search finds them. Configuration, sign-in, reconnection, changed descriptions and `run_slop` work as before. Off by default: a client that does not load on demand would get every definition at once.

- **A script that fails can be resumed where it stopped.** Also inside loops and functions, and without repeating the calls that worked. The error of `run_slop` now has the line and a `debug_token`; `action: "inspect"` shows the variables, `"resume"` goes on, with changed variables, a changed call or a result in place of the failed one, and `"abort"` ends it. `breakpoints` stop a script before a line. Stopped scripts are kept for 24 hours in files that hold their variables and what their calls were given and returned; `SLOP_MCP_DEBUG_SESSIONS=off` switches that off.
- **A server card.** The docs site serves `server-card.json`, which describes slop-mcp in the format of [MCP Server Cards](https://modelcontextprotocol.io/seps/2127-mcp-server-cards), and its pages point to the site's catalogue for [Agentic Resource Discovery](https://agenticresourcediscovery.org/spec/), so that indexes can list slop-mcp.
- **Scripts can call a language model.** Add an `llm` block with a `provider` to the config, and `llm.call(prompt: "...")` in a script returns the model's text, or with `schema` a checked value of that shape. Any address that answers OpenAI's chat completions requests works, a local one too. The model can use the MCP tools that the call names in `tools`, and no others. An `agent` in the config is a named set of defaults, and `llm.last()` tells what a call used. While a model is configured, a script of `run_slop` may take 5 minutes instead of 30 seconds.
- **Releases carry `memory-cli` and checksums.** `memory-cli` is built for the same six platforms as `slop-mcp`, and `SHA256SUMS` lists the checksum of every file. Until now `memory-cli` had to be built from a checkout. Check a download with `sha256sum --ignore-missing -c SHA256SUMS`.
- **A search without a hit says what was searched.** `search_tools` answered an empty list also while an MCP was still connecting. `hint` now names the MCPs with their tool counts, and those whose tools are not known yet.
- **The first search waits for servers that are still connecting.** When nothing matches, `search_tools` waits up to 3 seconds for them and answers as soon as one of them has a match. Until now the first search of a session often found nothing and had to be repeated.
- **Start-up instructions.** The server tells a client which MCPs are behind it, with up to six tool names each, and how to call one. Clients that load tool definitions on demand showed a model only names such as `search_tools`, which say nothing of what can be found there.

### Changed

- **`pause` in a script of `run_slop` stops it until it is resumed.** The answer says where, with a `debug_token`, and still has the values emitted so far.
- **A CLI tool stopped by the script's time limit is an error of the script.** `cli.*` gave the script an error value, with which it could go on.
- **SLOP is upgraded to 0.5.1.** `sorted(list, key)` and `list.sort(key)` sort by the key function, which they ignored, and errors name the right column. Named arguments are evaluated in the order of their names.
- **The descriptions of `search_tools`, `get_metadata`, `execute_tool` and `run_slop` say when to use them.**

- **`search_tools` and the lists of `get_metadata` give one line and the arguments per tool.** They gave the whole description, which some servers use for a manual, and left the arguments out, so that every call needed another step. Each tool now has `args`, such as `(limit: int, text?: string)`, and the first line of its description, 200 characters at most. `get_metadata` with `mcp_name` and `tool_name`, or with `verbose`, gives the full description and schema as before. Command-line and custom tools keep their whole description, as `get_metadata` does not list them. `slop-mcp mcp metadata` prints full descriptions and the schemas, which it left out until now.
- **`search_tools` returns 8 hits by default instead of 20.** Use `limit` and `offset` for more.

### Fixed

- **`llm.call` no longer makes up its answer.** SLOP's own `llm.call` was reachable in every script without a model behind it, and returned values such as `"mock_string"` and `42`. Without a configured model it is an error now.
- **A script stopped by its time limit saves nothing to a memory bank afterwards.** While another process held a memory bank, `mem_save`, `mem_update` and `mem_delete` waited for it without an end. The script was reported as timed out and its change was still made once the bank was free, so that a second try counted twice. The wait ends with the script now. Reading a bank no longer waits behind such a save.
- **A stopped script no longer changes session values.** A script that the client cancelled was reported as stopped, but went on for up to 30 seconds, and its `store_set`, `store_update` and `store_delete` still took effect. They fail now once the script is stopped.
- **A server that is just being closed no longer stays behind.** When slop-mcp ended while it was still closing a server that had been disconnected, unregistered, reconnected or replaced, it did not wait for it. A server that ignores the end of its input then went on running. The shutdown waits for it now, and ends it after the usual limit.
- **Importing from Claude Desktop or Claude Code also leaves out a slop-mcp that is started by `go run`, `env` or a shell's `-c`.** It was imported, and slop-mcp then started copies of itself. A wrapper script is still not recognised; leave its name out of the names to import.

## [0.18.0] - 2026-12-26

### Added

- **`mem_update(bank, key, fn, default)` and `store_update(key, fn, default)` change a stored value in one step.** With `mem_load` and `mem_save`, two sessions that change the same value at the same time lose one of the changes without a word, as each has a slop-mcp process of its own. `mem_update("notes", "visits", (n) -> n + 1, 0)` counts every visit. The function runs again if the value was changed meanwhile, so it should only compute.

### Changed

- **SLOP 0.4.2.** Lists and maps can be built with comprehensions: `[x * 2 for x in items if x > 0]` and `{k: v for k, v in pairs}`. Lists, maps, sets, indexes and expressions in parentheses can be written over several lines, with comments between them and a comma after the last item. `for` and `list` go through a text by its characters; a letter outside ASCII gave empty values between them.
- **Scripts run side by side.** One script ran at a time in a slop-mcp process, so one that waited for a slow server held up every other `run_slop` call and custom tool. Only a script that uses `store_set`, `store_delete`, `mem_save` or `mem_delete`, that renders a template, or that calls `store_update` or `mem_update` beside any other store or memory function, still runs alone: between its load and its save no other script may change the value. A script whose only such call is one `store_update` or `mem_update` need not wait. A script that reads several stored values can now see a change that another one makes between two reads.

### Fixed

- **Stored numbers keep their digits.** In 0.17.0 and earlier, every save into a memory bank wrote the whole bank anew and rounded the integers above 2^53 in all its entries, such as IDs, also in those it did not touch. `mem_load`, `mem_search` and `memory-cli` gave them rounded too. Scripts get signed 64-bit integers exactly; a longer one stays as it is in the file until a script itself saves it. Numbers that an earlier version has already rounded cannot be restored, as the file no longer holds their digits: save them again from their source.
- **`slop-mcp run` prints emitted values as they are.** Whole numbers above 2^53 were rounded in emitted values, and with `--json` in the result too. Lists, maps and text came out in SLOP's inner form, `{"Elements": [{"Value": 1}]}`; they are plain JSON now, as in `run_slop`. If you parse that inner form, read the plain values instead. A script without a result prints no `{}` for it any more, and a value JSON cannot hold, such as NaN, is reported as an error.
- **The examples in `slop-mcp run --help` are valid SLOP.**

## [0.17.0] - 2026-12-26

### Fixed

- **New tools of a remote, `npx` or `uvx` server are found within a day.** The tool cache had no maximum age, and only a local binary shows that it was upgraded, so such a server's old list stayed until something connected to it. At startup a list older than 24 hours is now read again in the background. The old one is served meanwhile, and kept if the server does not answer.
- **An invalid `timeout` or `health_check_interval` stops its own server only, and the server list says why.** A bad interval kept slop-mcp from starting at all. A bad timeout, such as `"30"` without a unit, was ignored without a word and the default used: a server with one does not connect now until the value is corrected, for example to `"30s"`.
- **A script passes large IDs on with the same digits.** Integers above 2^53 in a tool's answer were rounded in `run_slop` and custom tools, and by `fromJson` in templates. In structured content, `execute_tool` rounded them too; there they are restored from the text copy that servers send with it, and stay rounded if a server sends none. SLOP's own `json_parse` keeps them exact too.
- **`sleep()` is described in seconds, which is what it takes.** The built-in reference and the demos said milliseconds, and the recipes `monitor_poll_delta` and `monitor_multi_check` waited 8 and 16 hours by default. They wait 30 and 60 seconds now. If you set `interval` for one of them, give it in seconds.
- **The built-in recipes run.** None of the five did: three had comments SLOP cannot parse, three called a function that did not exist, and two wrote inline functions in a form SLOP does not have. `__mcp_call__(server, tool, params)`, which the docs describe, exists now, for scripts that have the server's or the tool's name in a variable. The two monitor recipes run with `slop-mcp monitor --recipe <name>`, and `run_slop` says so instead of timing out. `batch_collect` no longer returns `errors`, a list that was always empty: a failing call stops it. `search_and_inspect` searches the function reference and returns `functions`, not `tools`.
- **The examples agents copy are valid SLOP.** The description of `run_slop` and the function reference wrote inline functions as `|x| x * 2`, which SLOP refuses; it is `(x) -> x * 2`. They also gave the arguments of `join` and `reduce` in the wrong order (`join(sep, list)`, `reduce(list, fn, init)` are right) and comments as `//` instead of `#`.
- **`monitor_multi_check` reports only real changes.** It compared a text in which the keys of an answer came in another order each time, so the same answer counted as new. Both monitor recipes print answers as JSON now.
- **More examples in the function reference are right.** `take`, `drop`, `chunk` and `window` take the number first; `find`, `index` and `partition` work on lists, not on text; `range` gives a sequence for a loop, not a list; `dedup` removes all duplicates; `url_encode` writes a space as `+`. `match` is a keyword and cannot be called: use `regex_match`.
- **The scripts on the npm and PyPI pages run.** All three used syntax SLOP refuses. A test runs them now.
- **A server behind `npx`, `uvx` or `sh -c` leaves no processes behind (Linux, macOS).** Closing it ended only the process slop-mcp had started. Each server now runs in a process group of its own; what is left of it after a close is asked to end, and killed after two seconds. A daemon that puts itself into its own group or session, as agnt's and lci's do, stays. `serve` and `monitor` also end in order when their terminal closes, unless started with `nohup`. A server can no longer ask for a password on the terminal slop-mcp runs in.
- **Endless recursion in a script is an error.** It used up the stack and ended slop-mcp with every session; it stops at 5000 nested calls now, with "call depth limit exceeded". A loop that computes on is stopped at the script's time limit, also in `slop-mcp run`. So is a function that calls itself twice or more without a loop.
- **`slop-mcp run` and `monitor` reach the same servers as `serve`.** They had a client of their own: a server with an `env` block got only that block, without `PATH` or `HOME`, and logins and configured headers were not sent. They also started every configured server before the script; now one starts when the script first calls it, and a server that cannot start no longer prints a warning to scripts that do not use it. As with `serve`, a server has 30 seconds to start; one that downloads itself first may need a longer `timeout`.
- **A server that is still starting when slop-mcp ends does not stay behind.** Only connected servers were ended. That also covers a script stopped by its time limit or Ctrl-C, and `slop-mcp run` when its terminal closes.
- **Adding or removing a server keeps the rest of your config file.** `slop-mcp mcp add`, the imports, `mcp remove` and `manage_mcps` wrote the whole file anew: comments, blocks commented out with `/-` and your own order and layout were lost, and a config that is a symbolic link, as dotfile managers make them, was replaced by a plain file. Now only the block of that server changes, a new one goes to the end, and the file behind a link is written; like every config slop-mcp writes, only you can read it then. Comments inside a block go when that block is replaced by different settings.
- **The keys and values of a map come in a fixed order.** `values()` gave them in a random one. `take`, `drop`, `chunk` and `window` work in a pipe, as documented: `[1, 2, 3] | take(2)`.

### Changed

- **BREAKING: scripts no longer see the program's environment.** `env_get`, `env_mode` and `env_debug` are gone; a call says so. Pass the value to the script or custom tool as an argument. A key for an MCP server belongs in that server's configuration.
- **SLOP 0.4.1.** `x = 1` inside a function sets a variable of that function; it changed one of the same name outside it before. `x += 1` still changes the outer one. The limit of 100,000 iterations per script counts the items of `map`, `filter` and list comprehensions too. `for` with `parallel` is refused; it ran one after another before. Each round of a `for` loop has variables of its own: set one before the loop if the next round needs it. Lists, maps and sets are equal if their content is; two separate ones never were. `%` and `**` calculate with decimals: `7.5 % 2` is 1.5, not 1.

## [0.16.0] - 2026-12-25

### Fixed

- **An upgraded server's tools are found again.** The tool cache was keyed on a server's configuration only, so replacing its binary in place left `search_tools`, `get_metadata` and the `execute_tool` preflight answering from the old version's list (agnt 0.18 served as 0.15.1's 22 tools, for months). Entries now also record the executable's resolved path, size and modification time; a mismatch relists the server in the background at startup, serving the old list until the new one arrives (and keeping it if the server cannot start there). Entries from earlier versions are refreshed once. Servers behind a wrapper (`npx`, `uv`) are stamped by the wrapper, so use `dynamic` for one that upgrades itself.
- **One slow server no longer holds up the others at startup.** Servers without a cached list connect four at a time instead of one after another.
- **An `sse` server stays usable after it connects.** Its event stream was closed as soon as the connect returned, so it listed its tools and failed the first call.
- **A lost connection comes back on the next call.** After a server restarted or crashed, calls failed for 30 seconds and its tools disappeared from `search_tools`. A call whose connection was lost is not sent again.
- **A hung or busy server no longer blocks the rest.** `get_metadata` asks only the server you name and gives each one 10 seconds. A connect, a disconnect or a shutdown no longer waits without limit for a server that does not answer. A server that is working on a long call is not closed because it misses a health check.
- **Calls go on during a background reconnect**, unless an attempt failed in the last 30 seconds, and a call given up while a server starts is not counted as that server's failure.
- **A config that does not connect leaves the working server alone.** Registering over a name in use replaced the old connection first.
- **What a server printed is part of its error.** The last 2 KB of its stderr are shown when it fails to start or crashes, with known secrets masked.
- **Config errors name the file and the MCP, and most name the fix**; a syntax error names the line. Every config in the READMEs and on the documentation site is one that slop-mcp accepts.
- **Login works with more servers.** OAuth metadata is also looked for at the server's origin, the sign-in URL is always printed, and a token that lives five minutes or less is used instead of being refreshed on every call, and a sign-in address with a query of its own works.
- **Several slop-mcp processes keep each other's changes** to the tool cache, the logins and the config files.
- **`mcp add NAME -- COMMAND ...` passes on the command's own options.** The `--` itself was saved as the command. Without it, options that slop-mcp has too, such as `-p`, are still read as slop-mcp's.
- **Importing from Claude Desktop or Claude Code leaves out slop-mcp itself**, whatever name it has there.
- **A CLI tool's timeout ends the processes it started too** (Linux and macOS), and running tools end when slop-mcp stops.
- **A second `monitor` takes no messages from the first.**
- **A script's 30 seconds start when it runs**, not while it waits for another script, and the wait can be cancelled.
- **A server's own error no longer ends its session.** An error that mentions EOF or a refused connection, for example of the server's database, was taken for a lost connection. The server's text is now always passed on, "tool not found" is reported only for a tool the server did not list, and a server that does not know the ping method passes its health checks.
- **All tools of a server with a long list are found.** Only the first page of its tools, prompts, resources and resource templates was read. Cached lists from earlier versions are read again once.
- **A server that announces a change of its tools is listed again.** The old list stayed until the next reconnect.
- **A login is used only for the server it was made for.** Logins were found by the MCP's name alone. The address counts too now, and neither a login nor configured headers follow a redirect to another origin. After changing an MCP's `url`, log in again; if a server redirects, configure the address it redirects to.
- **A login the server refuses is renewed.** That includes one revoked early and one that came without an expiry; both failed every call until a new login and a reconnect. It needs a login that came with a refresh token.
- **An MCP that needs a login says how to get one, and notices it.** After `slop-mcp mcp auth login` in a terminal the next call connects, without `manage_mcps reconnect`.
- **Only a server's own refusal asks for a login.** A "401" in a port or a path of a failed connect did too.
- **A null among a prompt's arguments no longer ends slop-mcp.**
- **`mcp status` and `mcp metadata` work with a server that wants a bearer token.** They send the one in `SLOP_MCP_HTTP_TOKEN`.

### Removed

- **The `devkey` property and `SLOP_DEVKEY_BINARY`.** Start a server that needs a secret through your secret store's runner instead, e.g. `command "beaglectl"` with `args "secret" "run" "NAME" "--" "server"`. A config that still has the property is refused.

## [0.15.0] - 2026-09-05

### Added

- **A server can name a devkey key instead of carrying its token.** A registry entry may reference a key by NAME and have the value brokered at launch, so a server definition no longer stores the secret it needs. The token never enters the config file, the repo, or a transcript.
- **A devkey-backed server is launched through the broker.** The value is handed to the process at spawn rather than written into its environment ahead of time, keeping it out of anything that reads config or `/proc`.
- **`execute_tool` preflights parameters against the target tool's schema.** A call that cannot succeed as written is now answered from the cached schema before dispatch, with the valid parameter names and a did-you-mean mapping, instead of costing a round-trip and returning whatever prose the target server chose. It is conservative on purpose: missing *required* parameters always block; an unknown name blocks only when a fix can be named for it (a near match, or a required name it contains — `taskId` → `id`); an unrecognized-but-unrelated name is forwarded, since JSON Schema allows additional properties and the target server is the authority. No schema, no properties, or unparseable input means no opinion. Parameters are never rewritten — a mistyped call is corrected by the caller, not silently reshaped. `SLOP_MCP_PREFLIGHT=off` disables the check for the one case it cannot detect: a cached schema that has drifted from the running server.

### Fixed

- **The npm install now fails when the shipped binary cannot run.** postinstall only chmod'ed the binaries, so a present-but-unrunnable binary still reported a successful install and surfaced later as an MCP server that silently did nothing. It is cold-started once and the install fails with the real path and exit status. Complements the v0.14.5 executable-bit fix: that made the bit get set, this proves the result executes.
- **Enriched parameter diagnostics never fired for `execute_tool`.** The did-you-mean machinery lived in `ExecuteTool`, but `execute_tool` dispatches through `ExecuteToolRawJSON` (raw JSON, to preserve integers above 2^53), so the one path agents actually use returned unenriched server errors. Parameter rejections on the raw path now get the schema attached too. Neither path decodes parameter *values*, so integer precision is unaffected.

## [0.14.5] - 2026-07-16

### Fixed

- **`EACCES` on spawn when the consumer sets npm `ignore-scripts=true`**: the platform binary was made executable only by the `postinstall` chmod (`install.js`), which npm skips under `ignore-scripts`, leaving it `0644`. The binary is now chmod'd to `0755` at resolve time on every run (`getBinaryPath`), so the spawn works regardless of install-script policy. The release workflow also restores the exec bit after `download-artifact` (which strips unix permissions) so the published tarball ships the binaries executable.

## [0.14.4] - 2026-07-08

### Fixed

- **`run_slop` returned internal evaluator structs**: results and emitted values were JSON-marshaled without conversion, so agents received `{"Value":3}` / `{"Elements":[…]}` instead of plain values. Output now matches the custom-tool path (native Go via `ValueToGo`); SLOP integers stay integers.
- **Dead MCP connections never recovered**: a crashed stdio subprocess or dropped socket left the MCP in `connected` forever. Transport failures on tool calls and health-check pings now demote the MCP to `error` and tear down the dead session, and the background health loop drives real exponential-backoff auto-reconnect.
- **Concurrent `run_slop` raced and misrouted pipeline callbacks**: slop v0.3.0 reads its pipeline-caller global unsynchronized during `map`/`filter`/`reduce`, so serializing only construction was insufficient. Construction *and* execution are now serialized process-wide; evaluator panics are recovered into errors instead of crashing the server.
- **Lost updates across processes**: memory banks and OAuth tokens are written by multiple slop-mcp processes (and memory-cli). A new cross-process file lock (`flock`/`LockFileEx`) now guards each load-modify-write, so concurrent writers no longer clobber each other and a rotating OAuth refresh token is not double-spent (which some providers revoke the whole token family for). `memory-cli` and the server now agree on the user memory directory and preserve entry TTLs across re-save.
- **Customizations could silently fail to persist**: `customize_tools` reported success while the override/custom-tool write was fire-and-forget; a failed disk write only surfaced at shutdown. Writes are now synchronous and their errors are returned to the caller.
- **`execute_tool` had no timeout**: a hung MCP tool blocked the calling agent indefinitely. Calls are now bounded by a generous, `SLOP_MCP_EXECUTE_TIMEOUT`-overridable deadline (any shorter client deadline still wins).
- **OAuth tokens were not refreshed mid-session**: the bearer token was baked into the transport at connect and never re-evaluated, so an expiry mid-session 401'd until reconnect. HTTP/SSE MCPs now refresh per request. `generateState` fails fast on RNG failure instead of a predictable fallback, and token-endpoint calls have a timeout.
- **CLI `run`/`monitor` ignored context**: `--timeout` and Ctrl-C did not stop a running script. Both now execute under the context, and `monitor`'s message tailer consumes only complete lines (no duplicated or truncated events).
- **Custom-tool integer parameters lost precision**: the `_custom`/CLI route decoded params through float64. It now preserves large integers via `json.Number`.
- **Duplicate `mcp` blocks in one KDL file** silently last-wins-overwrote; now a parse error.
- Config files are written `0600` (they embed API keys / auth headers); atomic writes now fsync for crash durability; `search_tools`/`get_metadata` withhold full schemas per the progressive-disclosure design; per-MCP `health_check_interval` is honored instead of collapsing to the shortest; the monitor message file is scoped per project; memory nil-map panics, unbiased crypto RNG, time-aware `jwt_verify`, session-store deep-copy, and dynamic reserved-builtin detection.

### Added

- Optional HTTP bearer-token auth (`SLOP_MCP_HTTP_TOKEN`) gating all HTTP/SSE routes, which were previously unauthenticated.
- `internal/filelock` cross-process advisory locking (unix `flock`, Windows `LockFileEx`).
- CLI tool command/`workdir` paths now expand a leading `~`.

### Fixed (earlier in this cycle)

- **Custom tools were unexecutable over the real MCP protocol**: `execute_tool` only routed `_custom` tools in the test-helper path, so real clients got `MCPNotFoundError` for tools that `search_tools` had just listed. The protocol path now routes them.
- **Overridden tools were permanently flagged stale**: the search index substitutes override descriptions, and staleness checks then hashed the override text as if it were the upstream description (re-saving corrupted the baseline, and the tool cache persisted override text as server descriptions). The index now retains the upstream description and all staleness hashes use it; compact and verbose `get_metadata` now agree.
- **Command injection**: `agnt_watch` command strings and CLI-tool shell mode passed caller-controlled values to the shell unquoted; both now strictly single-quote non-trivial arguments.
- **Path traversal in memory banks**: `mem_*` builtins accepted bank names containing path separators, escaping `~/.config/slop-mcp/memory`. Bank names are now validated everywhere (shared with memory-cli), and reserved `_slop.*` banks are rejected on read entry points too.
- **ES256/384/512 JWT signing panicked**: `signECDSA` passed a nil randomness source to `ecdsa.Sign`.
- **KDL config writing corrupted on special characters**: emitted values (command, args, env, headers) are now escaped, and env/header keys quoted.
- **CLI tool failures were swallowed in SLOP**: a failing CLI tool returned its partial stdout to scripts as success; failures now surface as errors.
- **OAuth**: auth-server metadata discovery no longer nil-panics on 4xx and falls back to `openid-configuration`; refresh responses without `expires_in` no longer mark tokens instantly expired; dynamic client registration registers the real loopback callback URI instead of `localhost:0`; token writes are atomic and serialized; `auth_mcp` timestamps are real UTC.
- **Registry**: connecting no longer holds the registry lock across network I/O (one slow MCP stalled every request); lifecycle operations are serialized per MCP; disconnect/reconnect races and a leaked session on connect-overwrite fixed; a transient tool-listing failure can no longer persist an empty tool cache; `manage_mcps unregister` removes the entry instead of leaving a phantom "disconnected" one, and a failed `register` no longer persists the broken config to the KDL file.
- **`run_slop` with both `recipe` and `file_path` silently discarded the recipe**; now rejected as mutually exclusive.
- Concurrent SLOP runtime construction was a data race (upstream slop v0.3.0 package-level hook); construction is now serialized.

### Changed

- **`run_slop` and custom tools no longer eagerly connect every registered MCP**: SLOP runtimes get one lazy registry-backed service per MCP, so scripts only connect (via the shared registry session) to servers they actually call. Previously every execution spawned and tore down one subprocess per command-transport MCP, even for pure scripts. `customize_tools` listings no longer trigger connections either: staleness for unconnected dependencies reports `stale_status: "unknown"`.
- **Upgraded `modelcontextprotocol/go-sdk` from v1.2.0 to v1.6.1**. This raises the minimum Go toolchain to 1.25.0 (the SDK's new floor). The OAuth discovery flow was migrated to the SDK's revised `oauthex` API: `GetProtectedResourceMetadataFromID` is gone, so the RFC 9728 / RFC 8414 well-known metadata URLs are now derived locally and passed to `GetProtectedResourceMetadata`/`GetAuthServerMeta` alongside the resource/issuer for validation.

## [0.14.3] - 2026-05-31

### Fixed

- **`execute_tool` silently corrupted large integers in `parameters`**: parameters were decoded into `map[string]any`, which coerces every JSON number to `float64`. Integers above 2^53 — lease tokens, snowflake IDs, nanosecond timestamps — were rounded before being forwarded to the target MCP. Tools taking string ids (reads) were unaffected, but any mutation carrying a large integer was silently mangled, making writes appear to "fail silently" through slop while working when the MCP was driven directly. Parameters are now forwarded as verbatim `json.RawMessage`, so the target MCP receives exactly what the caller sent.

## [0.14.2] - 2026-05-06

### Added

- **Wrong-key detection in `execute_tool`**: passing `arguments`, `args`, or `input` instead of the canonical `parameters` field now returns a helpful error naming both the wrong key and the correct one with an example payload, instead of silently running the tool with an empty parameter map.
- **`Notes` field on SLOP function reference**: `slop_help` and `slop_reference --verbose` now surface caveats and cross-refs. Every `mem_*` entry gained notes documenting semantics (default behaviour, glob syntax, case-insensitive match, bank scope).
- **`mem_save` multiline-map warning**: notes explicitly call out that SLOP's parser does not skip newlines between map literal pairs, so maps must stay on a single line. Examples updated to inline literals (`{"task": "review", "done": false}`) so agents copy a working pattern.

### Fixed

- **CLI executor dropped `Env` and `Stdin`**: `Execute()` rebuilt `cmd` to apply the timeout context but restored fields with `cmd.Env = cmd.Env` (self-assignment on the freshly constructed cmd). Environment variables and stdin readers configured upstream were silently lost. Saved and restored via local variables.
- **OAuth `generateState` rand.Read failure**: now falls back to a time-based string on `crypto/rand` failure instead of returning data from a partially-initialised buffer.
- **Monitor tail-loop `f.Seek` failure**: closes the file and skips the cycle instead of reading from the wrong offset.

### Changed

- **`strings.Title` replaced with a local ASCII `titleCase`** helper in template builtins (avoids deprecated stdlib symbol without pulling in `golang.org/x/text` and bumping the Go toolchain requirement).
- **Lint sweep**: cleared all remaining errcheck, staticcheck, gosimple, and unused-symbol findings across the codebase.

## [0.14.1] - 2026-04-17

### Added

- **`monitor` subcommand**: runs a SLOP script as a Claude Code Monitor event source. Each `print()` call becomes a notification line on stdout. Supports inline scripts (`-e`), script files, and `--timeout`. Includes a `changed(key, value)` builtin for delta detection across poll cycles.
- **`message` subcommand**: appends a one-line event to a shared file the running monitor tails. Lets git hooks, build scripts, CI, and file watchers push events into a live monitor session.
- **Recipe scripts**: `monitor_poll_delta` (single-tool polling with delta detection) and `monitor_multi_check` (multi-MCP polling with persistent state via `mem_save`).
- **Monitoring docs**: full concepts page with git hook templates, build wrappers, file watcher patterns, and SLOP polling examples.
- **Image-MCP customization walkthrough**: three-stage compression example in the customization docs (caveman descriptions → hardcoded-value param docs → custom SLOP wrapper with minimal schema).

### Changed

- **Recipe descriptions**: `extractDescription` now parses `#` comment headers in addition to `//`, so SLOP-comment-style recipes pick up their first-line description.
- **Marketing surface**: README, intro, and feature grid now promote tool customization (`customize_tools`) and event monitoring as top-line selling points.

## [0.14.0] - 2026-04-16

### Added

- **`customize_tools` meta-tool (9th meta-tool)**: Actions `set_override`, `remove_override`, `list_overrides`, `define_custom`, `remove_custom`, `list_custom`, `export`, `import`. Lets agents override tool descriptions and param docs, and define SLOP-backed custom tools.

- **Three storage scopes for reserved `_slop.*` memory banks**: user (`~/.config/slop-mcp/memory/_slop/`), project (`<repo>/.slop-mcp/memory/_slop/`, committable), local (`<repo>/.slop-mcp/memory.local/_slop/`, gitignored). Merge precedence: local > project > user.

- **Hash-tied staleness detection**: overrides flag `stale: true` when upstream descriptions change. `list_overrides stale_only:true` returns only mismatches; `manage_mcps list_stale_overrides` is an ergonomic shortcut.

- **Custom tool execution through the SLOP runtime**: arg validation, `$args` + scalar shorthand bindings, recursion depth guard (default 16), and body size limit (`SLOP_MAX_CUSTOM_BODY`, default 64 KB).

- **Pack-based import/export** (`schema_version: 1`) for sharing customizations across machines and teams.

### Changed

- **Meta-tool descriptions**: rewritten in caveman-style for token efficiency. See `docs/internal/description-style.md`.

- **Registry ranking index**: now uses `atomic.Pointer` for lock-free reads during rebuilds.

- **Memory access control**: `mem_save`, `mem_delete`, and `memory-cli` reject writes to banks prefixed with `_slop.`.

- **Custom tool execution**: whole-number `float64` args now pass JSON Schema `"integer"` type checks (fixes the JSON-decoded-integer edge case).

### Internal

- **New `internal/overrides/` package**: entry types, canonical JSON + SHA-256 truncated hashing, scope resolution, scope-aware store, single-slot coalescing bank flusher (no locks held over I/O), and pack import/export.

- **`registry.OverrideProvider` interface**: for injecting descriptions and custom tools into the ranking index.

## [0.13.1] - 2026-03-06

### Fixed

- **CI**: updated Go version from 1.23 to 1.24 in release workflow, fixing broken npm/PyPI binary builds.
- **CI**: added `windows/arm64` to the build matrix.

## [0.13.0] - 2026-03-01

### Changed

- **SLOP language**: upgraded to slop v0.3.0 with context-aware hyphenated identifiers.
  MCP server names with hyphens (e.g., `dart-query.search()`) now work naturally in
  SLOP scripts without needing `execute_tool` workaround.

## [0.12.2] - 2026-02-25

### Changed

- **npm and PyPI READMEs**: replaced generic examples with MCP-focused orchestration
  patterns — creating Jira tasks from email queries, indexing codebase structure into
  persistent memory via LCI, generating visual reports with Nano Banana MCP.

- **PyPI README**: now uses a dedicated `PYPI_README.md` with uvx-focused install
  instructions instead of the marketing-heavy root README.

## [0.12.1] - 2026-02-25

### Added

- **SLOP Language Reference** in docusaurus docs: full syntax documentation with pipe
  operator, MCP tool calls, TypeScript/Python comparison, sandboxing model, and recipes.

- **"Why SLOP MCP" concept page**: references Anthropic's "Code Execution with MCP"
  article and explains how slop-mcp implements the code-execution-within-MCP pattern.

### Fixed

- **Windows quick start**: added `cmd /c` wrapper for npx calls to prevent Windows path
  handling from corrupting the `@standardbeagle/slop-mcp` scoped package name.

- **Stale npm references**: fixed `npx slop-mcp` → `npx @standardbeagle/slop-mcp` and
  corrected JSON config args in installation docs.

- **Incorrect SLOP syntax in tools.md**: replaced `@call`/`@let`/`@if`/`@each` pseudo-syntax
  with actual SLOP syntax in the `run_slop` examples.

- **Tool count references**: updated "6 meta-tools" → "8 meta-tools" across all docs,
  README, and CLAUDE.md.

### Changed

- **SEO improvements**: added meta description/keywords to docusaurus config, expanded
  npm/PyPI keywords and descriptions, fixed homepage URLs.

## [0.12.0] - 2026-02-19

### Added

- **Memory metadata and discovery**: `mem_save` now accepts optional `description:` and
  `schema:` kwargs and auto-computes `size` (bytes of serialized value). Metadata is
  preserved across re-saves when kwargs are omitted (non-destructive updates).

- **`mem_info(bank, key)`**: Returns entry metadata map (description, schema, size,
  created_at, updated_at) without loading the value — zero-cost discoverability.

- **`mem_list(bank, pattern: "")`**: Lists all entries in a bank with metadata (no
  values). Optional glob `pattern` kwarg filters by key name. Output is sorted by key
  for stable results.

- **`mem_search(query, bank: "", include_values: false)`**: Case-insensitive substring
  search across key names and descriptions in all banks (or a single `bank`). Set
  `include_values: true` to also search serialized value content and include values in
  results.

- **memory-cli interoperability**: `Entry`, `KeyInfo`, and `SearchMatch` structs updated
  with `description`, `schema`, and `size` fields. `cmdWrite` auto-computes size and
  preserves metadata on update. `cmdSearch` now matches on description text in addition
  to key names.

## [0.11.0] - 2026-02-18

### Added

- **Session-level memory**: Thread-safe `store_set`/`store_get`/`store_delete`/
  `store_exists`/`store_keys` that persist across `run_slop` calls within a
  server session. Overrides SLOP's unsynchronized built-in store with
  `sync.RWMutex`-backed implementation safe for concurrent access.

- **Persistent memory**: Disk-backed `mem_save`/`mem_load`/`mem_delete`/
  `mem_keys`/`mem_banks` functions that survive server restarts. Data stored as
  JSON in `~/.config/slop-mcp/memory/<bank>.json`, compatible with memory-cli
  format. Atomic writes via temp file + rename.

- **Structured SLOP errors**: Script execution errors now return structured JSON
  with `type` ("parse"/"runtime"), `message`, and `errors` array containing
  `line`, `column`, `message`, and `source_line` for agent self-correction.

- **Embedded recipe templates**: `recipe` parameter on `run_slop` loads built-in
  `.slop` templates. Use `recipe: "list"` to see available recipes. Ships with
  `batch_collect`, `search_and_inspect`, and `transform_pipeline`.

- **Pipe syntax examples**: Updated `run_slop` tool description with pipe
  chaining, session memory, persistent memory, and recipe usage examples.

## [0.10.0] - 2026-02-14

### Added

- **Tool metadata cache and lazy loading**: MCP tool metadata is cached to
  `~/.config/slop-mcp/cache/tools.json` for faster startup. Cached MCPs
  connect lazily on first `execute_tool` or specific `get_metadata` call.
  Use `dynamic true` in MCP config to skip caching and always connect eagerly.

### Fixed

- **Documentation**: Corrected tool count from 5/6 to 8 across README and
  CLAUDE.md to reflect `slop_reference` and `slop_help` tools added in v0.8.0.
- **README**: Removed non-existent `--transport` flag from `serve` command
  examples (use `--port` instead).
- **serve --help**: Added missing local config tier to configuration
  description.

## [0.9.3] - 2026-01-24

### Fixed

- **Nil parameters handling**: Convert null/nil parameters to empty object `{}` before
  calling downstream MCPs, preventing "expected record, received null" validation errors.

- **Improved error messages**: Added `MCPProtocolError` type with human-readable messages
  and actionable fix suggestions for common MCP protocol errors (Zod validation errors,
  JSON-RPC -32602/-32601 errors).

## [0.9.2] - 2026-01-24

### Fixed

- **MCP protocol compliance**: Removed `outputSchema` from all 8 tools to fix error
  -32600 "Tool has an output schema but did not return structured content". Tools now
  return unstructured `Content` with `TextContent` as designed.

### Changed

- **execute_tool passthrough**: Now returns the underlying MCP tool's response directly
  without re-serializing. This preserves the original response format from connected MCPs.

- **Tool descriptions updated**: Each tool now documents its output format in the
  description for clarity.

## [0.9.1] - 2026-01-24

### Changed

- **Quieter operation**: Connection, shutdown, and health check errors are now
  logged at DEBUG level instead of WARN. These errors are stored in registry
  state and can be queried via `mcp status`. Only tool indexing failures remain
  at WARN level as they indicate actual operational issues.

## [0.9.0] - 2026-01-24

### Added

- **JWT built-in functions for SLOP scripts**:
  - `jwt_decode(token)`: Decode JWT without verification (inspect claims)
  - `jwt_verify(token, key, alg)`: Verify JWT signature with key
  - `jwt_sign(claims, key, alg)`: Create signed JWT token
  - `jwt_expired(token)`: Check if JWT exp claim has passed
  - Supports HS256/384/512, RS256/384/512, ES256/384/512, EdDSA

- **Go template built-in functions for SLOP scripts**:
  - `template_render(template, data)`: Render Go template with data
  - `template_render_file(path, data)`: Render template from file
  - `indent(text, spaces)`: Indent all lines by N spaces
  - `dedent(text)`: Remove common leading whitespace
  - `wrap(text, width)`: Word-wrap text at width
  - Templates support SLOP callbacks via `{{ slop "expression" }}`
  - Rich template functions: upper, lower, trim, split, join, toJson, etc.

### Fixed

- **Stdio transport stdout corruption**: Removed all `fmt.Printf` calls that wrote
  to stdout during MCP serve mode, corrupting the JSON-RPC protocol stream
- **Default to serve mode**: Running the binary without a subcommand now defaults
  to stdio MCP server mode instead of printing usage and exiting
- **MCP-compliant error responses**: Tool parameter validation errors now return
  proper `isError: true` tool results instead of JSON-RPC protocol errors
- **OAuth flow output**: Auth flow messages (browser URL, status) now write to
  stderr instead of stdout to avoid protocol interference
- **Clean signal shutdown**: SIGINT/SIGTERM no longer reports "Server error:
  context canceled" on normal shutdown

## [0.8.0] - 2026-01-15

### Added

- **SLOP language reference MCP tools**:
  - `slop_reference`: Search SLOP built-in functions with progressive disclosure
    - Compact mode (default): signature only, 10 results
    - `verbose=true`: adds category, description, example
    - `list_categories=true`: returns category counts
  - `slop_help`: Get full details for a specific function by name
  - Text output format for token efficiency

- **Crypto built-in functions for SLOP scripts**:
  - `crypto_password(length)`: Generate secure random password
  - `crypto_passphrase(words)`: Generate word-based passphrase
  - `crypto_ed25519_keygen()`: Generate Ed25519 keypair
  - `crypto_rsa_keygen(bits)`: Generate RSA keypair
  - `crypto_x25519_keygen()`: Generate X25519 key exchange keypair
  - `crypto_sha256(data)`, `crypto_sha512(data)`: Hash functions
  - `crypto_random_bytes(n)`, `crypto_random_base64(n)`: Random data generation

- **SLOP language search functions** (accessible in scripts):
  - `slop_search(query, limit)`: Search function reference
  - `slop_categories()`: List all function categories
  - `slop_help(name)`: Get function details

- **Comprehensive test coverage**:
  - Handler unit tests for all meta-tools
  - Config tests for KDL parsing and three-tier merge
  - Auth tests for OAuth flow, token refresh, expiry detection

- **Configurable timeouts**: `SLOP_MCP_TIMEOUT` env var or per-MCP `timeout` config

- **MCP reconnection**: Automatic reconnect with exponential backoff, `manage_mcps reconnect` action

- **Health checks**: `manage_mcps health_check` action to detect stale connections

- **Structured logging**: Optional JSON logging via `SLOP_MCP_LOG_FORMAT=json`

### Changed

- SLOP reference tools output formatted text instead of JSON for better readability and token efficiency

## [0.7.0] - 2026-01-15

### Added

- **CLI tools accessible from SLOP scripts**: CLI tools are now available as `cli.tool_name()` in SLOP scripts
- Memory tools can be used for persistent storage in scripts:
  ```slop
  cli.memory_write(bank: "session", key: "context", value: '{"topic": "testing"}')
  data = cli.memory_read(bank: "session", key: "context")
  ```
- Example CLI tool definitions in `examples/cli/memory-tools.kdl`
- Upgraded to slop v0.2.0 with external service API

## [0.6.1] - 2026-01-15

### Fixed

- `search_tools` now paginates results (default: 20, max: 100) to prevent large responses from filling context
- Response includes `total`, `limit`, `offset`, and `has_more` for pagination control

### Added

- CLAUDE.md documentation for Claude Code integration

## [0.6.0] - 2026-01-14

### Added

- Ranked multi-term search: queries like "lci code insight" now find `code_insight` from `lci` MCP
- Results ranked by relevance: exact match > MCP name match > prefix > term matches > fuzzy
- `get_metadata` now supports `verbose` flag for full schema output
- ToolNotFoundError now suggests similar tools using fuzzy matching
- InvalidParameterError now shows ALL issues exhaustively:
  - Missing required parameters with descriptions
  - Unknown parameters with "did you mean" suggestions
  - Full expected parameter list for reference

### Changed

- `get_metadata` default output is now compact (tool names + descriptions only)
- Full schemas only included when `verbose=true` or querying specific `mcp_name + tool_name`
- Reduces token usage significantly when browsing MCP capabilities

## [0.5.0] - 2026-01-12

### Added

- `get_metadata` tool now supports `tool_name` filter to retrieve metadata for a specific tool
- Enhanced error messages for invalid tool parameters with "Did you mean?" suggestions
- Parameter error messages now include full expected parameter list with types and descriptions

### Changed

- Tool indexing now stores input schemas for better parameter validation error messages

## [0.4.1] - 2026-01-11

### Fixed

- Version reporting now correctly shows release version instead of hardcoded value

## [0.4.0] - 2026-01-11

### Added

- Fuzzy matching for tool search - now matches tools even with typos or partial names

## [0.3.2] - 2026-01-10

### Fixed

- Automatic OAuth token refresh for expired tokens

## [0.3.1] - 2026-01-09

### Changed

- README now leads with value proposition: "Install many MCPs without killing your context"
- Added documentation links to Quick Start, full docs, KDL config, and CLI reference

## [0.3.0] - 2026-01-09

### Added

- HTTP headers support for SSE and streamable transports in KDL config
- Custom headers now work with `headers { }` block in MCP config

### Fixed

- Environment variables now properly inherited when custom env vars are set for command MCPs
- Previously, setting custom env vars would replace the entire environment instead of extending it

## [0.2.1] - 2026-01-08

### Fixed

- Enable OAuth support in release builds by adding `-tags mcp_go_client_oauth` to build command

## [0.2.0] - 2026-01-08

### Added

- `mcp metadata` command to dump full MCP metadata

### Fixed

- Use manual JSON schemas for Claude Code MCP compatibility

## [0.1.1] - 2026-01-08

### Fixed

- Don't download binaries in PyPI job
- Migrate module to github.com/standardbeagle

### Added

- CI release workflow for PyPI and npm publishing

[0.10.0]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.10.0
[0.9.3]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.9.3
[0.7.0]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.7.0
[0.6.1]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.6.1
[0.6.0]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.6.0
[0.5.0]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.5.0
[0.4.1]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.4.1
[0.4.0]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.4.0
[0.3.2]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.3.2
[0.3.1]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.3.1
[0.3.0]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.3.0
[0.2.1]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.2.1
[0.2.0]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.2.0
[0.1.1]: https://github.com/standardbeagle/slop-mcp/releases/tag/v0.1.1
