# AGENTS.md — loomos development guide

This file is for AI coding agents working in this repository. Read it before
changing code, then run the verification commands at the end.

## What this project is

`loomos` is a plugin-first desktop application platform for building an
extensible AI agent. The host provides a cordis-go lifecycle kernel, a stable
host API, a declarative UI description protocol (`uidesc`), a MyGo native UI
renderer and a plugin store/CLI. Business UI and behavior live in plugins.

Do not treat the project as a demo/skeleton: keep the host generic and put
application features into plugins. The current `agent` + `model-echo` plugins
are a working slice, not a hardcoded app boundary; future model adapters,
tools and agent capabilities should follow the plugin model.

## Hard architectural invariants

1. **Use cordis-go (`github.com/chenjunqian/cordis-go`) for plugin lifecycles.**
   - Do not reimplement Cordis in `internal/`.
   - Every host API registration must be tied to the plugin's cordis context
     (use `Host.Scope(ctx, pluginID)` and register disposers through
     `ctx.OnDispose`/cordis effects).
   - Unloading must unwind in reverse registration order. Never leave pages,
     slots, signals, commands or event listeners behind after unload.
   - `cordis-go` is a lifecycle/context kernel, unrelated to the Go web
     framework Fiber (`gofiber`).

2. **Plugins are Yaegi-interpreted Go source.**
   - Never use `go build -buildmode=plugin`, `plugin.Open`, `.so` files,
     WebView or Fiber for plugin execution/UI.
   - One Yaegi interpreter per plugin; inject `stdlib.Symbols` and
     `internal/pluginapi/symbols.Symbols`.
   - Plugin entrypoint contract:
     `func Init(api pluginapi.HostAPI) error`.

3. **Plugins never import MyGo or render widgets directly.**
   - Plugins return `uidesc.DescNode` trees from page/slot providers.
   - The host renderer in `internal/renderer/mygo` is the only place that
     translates descriptors into MyGo UI.
   - Supported plugin imports are the Go standard library plus generated
     loomos symbols (`loomos/internal/pluginapi`, `loomos/internal/uidesc`).

4. **`internal/pluginapi` and `internal/uidesc` must not use Go generics.**
   - They are extracted into Yaegi's symbol table with `go generate`.
   - If you add/change exported API or descriptor constants/types, regenerate:
     ```bash
     PATH="$(go env GOPATH)/bin:$PATH" go generate ./internal/pluginapi/symbols
     ```
     (`yaegi extract` must be installed; current version is v0.16.3.)
   - Do not hand-edit generated `loomos-internal-*.go` files.
   - Keep the plugin API backward-compatible where possible; plugins are
     interpreted source and API breaks must be intentional and tested.

5. **Every plugin entry/callback is guarded.**
   - Keep panic recovery and context timeout protection around `Init`, page
     providers, slot providers, command handlers and event listeners.
   - New host API callbacks must go through the scoped/guarded mechanism in
     `internal/host/scope.go`; do not call interpreted functions directly.
   - Errors must be handled explicitly (returned, recovered, logged or turned
     into error UI nodes). Do not silently `_ = err` unless intentionally
     discarding a secondary cleanup error.

6. **Renderer hot-path rule: never call Yaegi on keystrokes.**
   - Page/slot providers run only when `Host.StructureVersion()` changes
     (registration, unload, navigation).
   - Signal-only updates must not bump the structure version and must not
     re-run page/slot providers.
   - `TextInput` bindings update host signals locally; keep stable element keys
     (`Context.Key`) so focus is preserved across frames.
   - `Text`, `Show` and `For` bindings are evaluated host-side from the cached
     description tree and live signals.
   - Slot merge order is fixed and tested: highest-priority replace/default →
     append ascending priority → wrap ascending priority.

7. **Validate every description tree before rendering.**
   - Node whitelist, max depth 32, max node count 1000, max text length 64 KiB.
   - Invalid/failed trees fall back to `uidesc.ErrorNode`.
   - If adding a node type or binding, update `internal/uidesc` validator,
     renderer, tests and README conventions.

8. **Use English for all generated code comments and docs.**
   - Run `gofmt -w` on changed Go files.
   - Keep dependencies on latest stable versions; do not introduce legacy
     workarounds or stack debt.

9. **Only update `README.md` when the user explicitly asks to.**
   - Do not modify `README.md` as part of code changes unless requested.

## Repository map

- `cmd/loomos/main.go` — host entry, startup loading order, unload hook,
  MyGo window wiring, `loomos plugin ...` CLI.
- `internal/pluginapi/api.go` — stable `HostAPI`, `PageProvider`,
  `SlotProvider`, `Signal`, `CommandHandler`, slot modes. No generics.
- `internal/pluginapi/symbols/` — `gen.go`, `symbols.go` and generated Yaegi
  symbol files.
- `internal/uidesc/` — `DescNode`, `CommandRef`, node constants and validator.
- `internal/host/` — registries, signal implementation, event bus,
  `Host.Scope` (cordis-scoped HostAPI), guarded callback execution.
- `internal/loader/yaegi/` — core/user plugin loading, Yaegi setup, cordis
  fiber creation, timeout/recover around `Init`, unload/lookup.
- `internal/renderer/mygo/` — descriptor renderer, structural cache, slot
  resolution, local signal/Show/For/TextInput bindings, dynamic `CommandRef.Args`
  resolution, style props and bound theme tokens.
- `internal/sessionstore/` — local session ledger (`index.json`,
  `events.jsonl`, `blobs/`), atomic writes and pluggable storage/search
  providers.
- `internal/agentrt/` — adapter registry, warm LRU session pool, normalized
  event ingestion, coalesced timeline projection, text segmentation, tool
  output folding/spilling and runtime middleware/handoff.
- `internal/procmgr/` — managed subprocesses with process-group teardown,
  bounded line readers and batched `OnLines` callbacks bound to `cordis-go`.
- `internal/pluginid/` — canonical IDs and store paths:
  `loomos/<name>` (core), `local/<name>`, `github.com/<org>/<name>`.
- `internal/pluginmanifest/` — `plugin.json` schema/parser.
- `internal/pluginmgr/` — user store manager, registry `installed.json`, git
  clone/ref checkout, atomic installs, local installs, update/uninstall/list.
- `internal/logging/` — daily JSONL host/plugin log writer under
  `~/.loomos/logs/`; `HostAPI.Logger()` tags plugin records, and plugin
  `log` package output is captured into the same file.
- `plugins/embed.go` — embeds core plugin source directories via `//go:embed`.
- `plugins/shell/` — layout and default header/sidebar/content slots.
- `plugins/agent/` — AI agent chat page, signals, commands and slot entries.
- `plugins/explorer/` — workspace file explorer right panel with collapsed
  folder tree, git status colors, file viewer tabs and file content preview.
- `plugins/model-echo/` — deterministic `model.complete` provider and
  in-process `AgentAdapter` reference plugin.
- `plugins/adapter-acp/` — generic ACP adapter profiles (Antigravity, Claude
  Code, Codex) over `HostAPI.SpawnProcess`.
- `plugins/adapter-pi/` — default core Pi Coding Agent adapter speaking
  `pi --mode rpc` directly, with streaming, steering, options, extension UI
  and optional `HostAPI.AgentControl` actions.

## Plugin model rules

- Core plugins use reserved IDs `loomos/<name>`, are loaded first, and are
  embedded via `plugins/embed.go`. When adding a core plugin directory, add it
  to the `//go:embed` list in `plugins/embed.go`.
- Third-party plugins live in the user store (`~/.loomos/plugins/` by default,
  override with `LOOMOS_HOME` or `-user-plugins`):
  - git installs: `<host>/<org>/<manifest-name>/` → ID `<host>/<org>/<manifest-name>`
  - local installs: `local/<manifest-name>/` → ID `local/<manifest-name>`
- `plugin.json` `name` is unqualified and must match the final directory
  segment for third-party plugins.
- The store contains real plugin files, not references. `installed.json`
  stores provenance for update/list/uninstall.
- Installer must reject duplicate IDs, reserved `loomos` namespace, path
  traversal, symlinks, nested git groups (MVP) and invalid segments.
- Third-party plugin IDs are lowercase `[a-z0-9][a-z0-9._-]*` segments.

## How to make common changes

### Add a core plugin

1. Create `plugins/<name>/plugin.json` and `plugins/<name>/main.go` with
   `func Init(api pluginapi.HostAPI) error`.
2. Register pages/slots/signals/commands via `HostAPI` only.
3. Add `<name>` to `//go:embed ...` in `plugins/embed.go`.
4. Add/extend loader or renderer tests using the plugin.
5. Run tests and build.

### Add or change a HostAPI capability

1. Update `internal/pluginapi/api.go` (no generics; keep `HostAPI` stable).
2. Regenerate symbols:
   `PATH="$(go env GOPATH)/bin:$PATH" go generate ./internal/pluginapi/symbols`.
3. Implement registration/cleanup and guarded invocation in
   `internal/host/host.go` + `scope.go` + extension registries; wrap every
   adapter/middleware/provider/process callback with `callGuard` and bind
   cleanup to the plugin's cordis context (including process-group teardown).
4. Expose read-side methods needed by the renderer/host as appropriate.
5. Add host lifecycle/reverse-disposal tests and loader/renderer tests.
6. Update README/AGENTS if semantics change.

### Add or change a UI node/prop/binding

1. Add node constant/validation in `internal/uidesc` (whitelist, depth/count/text
   rules).
2. Implement rendering in `internal/renderer/mygo/renderer.go`; preserve the
   structural-cache rule and stable keys for stateful controls.
3. Add headless renderer tests (`ui.NewTester`).
4. Regenerate symbols if exported `uidesc` symbols changed.
5. Update README protocol/conventions and AGENTS if needed.

### Change plugin installation/loading

1. Keep ID/path validation centralized in `internal/pluginid`.
2. Keep manifest parsing in `internal/pluginmanifest`.
3. Validate installs atomically in `internal/pluginmgr` (stage then rename;
   rollback registry failures; exclude VCS dirs; reject symlinks).
4. Keep loader core/user separation: embedded `loomos/<name>` first, then
   recursive user store scan deriving IDs from relative paths.
5. Test with `LOOMOS_HOME` temp directories; never write tests into real
   `~/.loomos`.

## Testing and verification

Prefer headless tests: renderer tests use `ui.NewTester`.

Required before finishing any change:

```bash
gofmt -l .   # must be empty (run gofmt -w on changed files)
go test ./...
CGO_ENABLED=0 go test ./internal/uidesc/... ./internal/pluginapi/... \
  ./internal/host/... ./internal/loader/yaegi/... ./internal/pluginid/... \
  ./internal/pluginmanifest/... ./internal/pluginmgr/... \
  ./internal/renderer/mygo/... ./internal/procmgr/... \
  ./internal/sessionstore/... ./internal/agentrt/...
go build -o /tmp/loomos-app ./cmd/loomos
```

When touching plugin lifecycle, plugin store or renderer behavior, verify:

- loading and unloading plugins removes all resources;
- `Init` panic/timeout does not crash the host;
- unload order is reverse registration order;
- TextInput focus survives continuous typing without Yaegi re-entry;
- commands/signals slot merges update the rendered tree correctly;
- CLI install/list/update/uninstall works with `LOOMOS_HOME=<temp dir>`;
- GUI launch stays alive when a display is available
  (`timeout 5s /tmp/loomos-app`; exit 124 means it kept running).

Do not commit generated binaries or temporary test homes.
