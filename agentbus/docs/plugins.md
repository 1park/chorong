# agentbus transport plugins

`agentbus` supports executable transport adapters using a JSON-over-stdio
protocol (v1). This lets you plug in additional agent backends (such as Paseo,
`tmux`, `zellij`, or `rex`) without modifying or recompiling `agentbus`.

## Configuration

Register custom transport schemes in `$XDG_CONFIG_HOME/agentbus/config.toml`
(or `~/.config/agentbus/config.toml` when `XDG_CONFIG_HOME` is unset):

```toml
# Optional: suppress built-in transports (e.g., on Paseo-only machines)
disabled_transports = ["herdr"]

[transports]
paseo = ["/usr/local/bin/agentbus-paseo-plugin"]
```

Configuration rules enforced when loading `config.toml`:

- Scheme names must be lowercase and match `[a-z0-9][a-z0-9-]*`.
- Reserved schemes (`herdr`, `anon`, `service`, `human`) cannot be shadowed in
  `[transports]`.
- Each value must be a non-empty `argv` array executed directly via
  `exec.CommandContext` (never through a shell).
- A leading `~/` in `argv[0]` expands against `HOME` (consistent with
  `herdr_path`).
- `disabled_transports` accepts known built-in transport names (currently
  `"herdr"`), rejecting unknown names.
- `[transports]` is machine-local and is never exported from a hub to clients.
  Unregistered schemes fail cleanly without searching `PATH`.

## Execution model

For each operation, `agentbus` spawns the configured `argv`, writes a single
JSON object to stdin, closes stdin, and reads a single JSON object from stdout.

- Each invocation runs in its own process group with process-group cleanup on
  timeout or cancellation.
- Default timeout is 10 seconds (`plugin.DefaultTimeout`).
- Stdout and stderr buffers are capped.
- A non-zero exit code, timeout, invalid JSON, or unrecognized `state`/`result`
  fails the operation cleanly.
- Setting `"unreachable": true` in a response maps to a transport unreachable
  error (`*remotecall.UnreachableError`) so mailbox retry and hold semantics
  match `herdr`.

## Protocol (v1)

Every request includes `"version": 1` and `"op": "<name>"`.

### `selftest` (required)

Request:

```json
{ "version": 1, "op": "selftest" }
```

Response:

```json
{
  "ok": true,
  "error": "",
  "capabilities": ["probe"],
  "env_prefixes": ["PASEO_"],
  "env_vars": []
}
```

- `ok`: `true` when the transport is healthy and ready. When `false`, `error`
  explains why (`agentbus doctor` and `agentbus health` report
  `<scheme> transport unreachable: <error>`).
- `capabilities`: optional list of advertised optional ops:
  `"composer_empty"`, `"probe"`, `"submit"`, `"read_screen"`.
- `env_prefixes` / `env_vars`: allowlist of caller environment variable prefixes
  and exact names forwarded to `identify`.

### `inventory` (required)

Request:

```json
{ "version": 1, "op": "inventory" }
```

Response:

```json
{
  "agents": [
    {
      "handle": "paseo:local/ag-1",
      "pane_id": "ag-1",
      "tab_id": "tab-1",
      "tab_label": "worker",
      "kind": "claude",
      "status": "idle",
      "session_id": "sess-1",
      "title": "Agent",
      "state_seq": 1
    }
  ],
  "warnings": []
}
```

- `warnings`: optional partial-inventory warning lines (mapped to
  `*adapter.InventoryWarning`).

### `identify` (required)

Request:

```json
{ "version": 1, "op": "identify", "env": { "PASEO_AGENT_ID": "ag-1" } }
```

Response:

```json
{ "handle": "paseo:local/ag-1" }
```

- An empty `handle` (`""`) means the caller is outside this transport.
- Security: `agentbus` filters caller `env` using `env_prefixes` and `env_vars`
  declared by `selftest`. `ForwardedCaller` (hub socket) and SSH-authenticated
  `AGENTBUS_AS_HANDLE` are validated in Go before invoking the plugin so plugins
  do not re-implement hub trust checks.

### `state` (required)

Request:

```json
{ "version": 1, "op": "state", "handle": "paseo:local/ag-1" }
```

Response:

```json
{ "state": "idle", "unreachable": false, "error": "" }
```

- `state`: required when `unreachable` is `false` and `error` is empty. Must be
  one of `"idle"`, `"working"`, `"blocked"`, `"done"`, `"no-agent"`,
  `"unknown"`, or `"gone"`.

### `deliver` (required)

Request:

```json
{
  "version": 1,
  "op": "deliver",
  "handle": "paseo:local/ag-1",
  "text": "[agentbus m-7f3a ...] ...",
  "msg_id": "m-7f3a"
}
```

Response:

```json
{ "result": "accepted", "unreachable": false, "error": "" }
```

- `result`: required when `unreachable` is `false`. Must be one of
  `"accepted"`, `"refused-retryable"`, or `"failed"`.

### `composer_empty` (optional, capability `"composer_empty"`)

If `"composer_empty"` is not advertised by `selftest`, `agentbus` skips this op
and assumes the composer is empty without invoking the plugin.

Request:

```json
{ "version": 1, "op": "composer_empty", "handle": "paseo:local/ag-1" }
```

Response:

```json
{ "empty": true, "reason": "", "unreachable": false, "error": "" }
```

### `probe` (optional, capability `"probe"`)

Used after an ambiguous delivery failure to check whether the message already
landed without sending a duplicate.

Request:

```json
{
  "version": 1,
  "op": "probe",
  "handle": "paseo:local/ag-1",
  "needle": "[agentbus m-7f3a"
}
```

Response:

```json
{ "seen": true, "recent": "", "composer": "", "unreadable": false }
```

### `submit` (optional, capability `"submit"`)

Submits an unsubmitted message already sitting in the composer.

Request:

```json
{ "version": 1, "op": "submit", "handle": "paseo:local/ag-1" }
```

Response:

```json
{ "ok": true, "error": "" }
```

### `read_screen` (optional, capability `"read_screen"`)

Reads the agent's visible screen text (for example for `agentbus dialogs`).

Request:

```json
{ "version": 1, "op": "read_screen", "handle": "paseo:local/ag-1" }
```

Response:

```json
{ "screen": "", "error": "" }
```

## Paseo (`agentbus-paseo-plugin`)

`agentbus-paseo-plugin` adapts [Paseo](https://paseo.sh) (`paseo >= 0.21.1`) to
the v1 JSON-over-stdio transport protocol.

Install the plugin binary alongside `agentbus`:

```bash
go install github.com/chorong-sh/chorong/agentbus/cmd/agentbus-paseo-plugin@latest
# or from a repo checkout:
make install
```

### Side-by-side (`herdr` + `paseo`)

To message both `herdr` panes and Paseo agents from the same daemon, register
`paseo` in `$XDG_CONFIG_HOME/agentbus/config.toml` (or
`~/.config/agentbus/config.toml`):

```toml
[transports]
paseo = ["~/go/bin/agentbus-paseo-plugin"]
```

### Paseo-only (without `herdr`)

On machines without `herdr`, suppress the built-in `herdr` transport so
`agentbus doctor`, `agentbus health`, and caller identification do not require
`herdr`:

```toml
disabled_transports = ["herdr"]

[transports]
paseo = ["~/go/bin/agentbus-paseo-plugin"]
```

### Plugin flags and handles

- `--paseo <path>`: override the `paseo` CLI binary (defaults to `PASEO_CLI`,
  else `paseo` on `PATH`).
- `--home <path>`: pass `--home <path>` to `paseo` for the local daemon.
- `--host <label>=<endpoint>`: repeatable remote Paseo daemon endpoint
  (TCP, socket, `ssh://user@host`, or `wss://...`), exposed as handles of the
  form `paseo:<label>/<agent-id>` alongside local `paseo:local/<agent-id>`.
- `--timeout <duration>`: per-CLI call timeout (default `5s`).

Example with a custom `paseo` home and a remote Paseo host:

```toml
[transports]
paseo = [
  "~/go/bin/agentbus-paseo-plugin",
  "--home", "~/.paseo",
  "--host", "linux2=ssh://me@linux2",
]
```

## Non-pane lifecycle commands

Pane lifecycle commands (`hibernate`, `wake`, `restart`) are specific to `herdr`
panes. Calling them against a non-`herdr` handle (or when `herdr` is disabled
via `disabled_transports = ["herdr"]`) returns an explicit unsupported error.
