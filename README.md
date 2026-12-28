# loomos

`loomos` is a desktop application platform for building an extensible AI agent:
the host is intentionally small, and pages, layouts, slots, commands, signals,
model providers and agent behavior are supplied by pure Go source plugins that
can be loaded, replaced and unloaded at runtime.

The application ships with a native [MyGo](https://github.com/egoist/mygo)
desktop shell, a [Yaegi](https://github.com/traefik/yaegi) runtime for Go source
plugins, and a [cordis-go](https://github.com/chenjunqian/cordis-go) lifecycle
kernel. An in-tree AI agent UI/model example is included, but the architecture
is broader than the example: the goal is a plugin-first application runtime
where third-party extensions can contribute new agent capabilities without
rebuilding or changing the host binary.

## Core idea

Traditional desktop apps hardcode their business UI and behavior into the host
binary. `loomos` inverts that relationship:

- The host owns only the window, the plugin lifecycle kernel, the host API
  registry, the UI description protocol and the renderer.
- Plugins describe their UI as `uidesc.DescNode` trees. They never import
  [MyGo](https://github.com/egoist/mygo) or any GUI toolkit directly.
- Plugins are plain Go source directories evaluated at runtime by
  [Yaegi](https://github.com/traefik/yaegi), so a plugin can be installed from
  git without compiling a `.so` or rebuilding the application.
- Every registration a plugin makes (page, slot, signal, command, event
  listener) is a reversible cordis-go effect. Unloading a plugin removes its
  pages, UI contributions, state, commands and listeners in reverse order.
- Core plugins are embedded in the binary; third-party plugins live as real
  source files in `~/.loomos/plugins/`.

The intended end state is a desktop AI agent whose UI, model adapters, tools,
workflows and integrations are all plugins. The in-tree `agent` and
`model-echo` plugins form a working hello-world slice of that architecture; a
real model provider can replace `model-echo` without touching the agent UI.

## Architecture

```text
                    ┌────────────────────────────────────────────┐
                    │              cmd/loomos host               │
                    │  flags / plugin CLI / window lifecycle     │
                    └───────────────┬────────────────────────────┘
                                    │
              ┌─────────────────────┼──────────────────────┐
              │                     │                      │
    ┌─────────▼─────────┐  ┌────────▼─────────┐  ┌────────▼─────────┐
    │  cordis-go root   │  │   internal/host  │  │ renderer/mygo    │
    │  fibers/effects   │  │ pages/slots/     │  │ DescNode -> MyGo │
    │  lifecycle        │◄─┤ signals/commands │  │ cached view      │
    └─────────┬─────────┘  │ events           │  └────────▲─────────┘
              │            └────────▲─────────┘           │
              │                     │ HostAPI scope        │ reads host/signals
    ┌─────────▼─────────┐  ┌────────┴─────────┐           │
    │ loader/yaegi      │  │ internal/pluginapi│           │
    │ one interpreter   │  │ stable plugin API │           │
    │ per plugin        │  │ (no generics)     │           │
    └─────────┬─────────┘  └────────▲─────────┘           │
              │                     │                     │
    ┌─────────▼─────────────────────┴─────────────────────┴─────────┐
    │ plugins: core (embedded) + third-party (~/.loomos/plugins/)  │
    │ plugin.json + main.go + optional assets                       │
    └───────────────────────────────────────────────────────────────┘
```

### Host responsibilities

- `cmd/loomos`: parses flags, runs the plugin management CLI, creates the
  cordis root context, loads embedded core plugins and user plugins, selects the
  initial page, and opens the MyGo window.
- `internal/host`: application-wide registries for pages, slot contributions,
  signals, commands and events. Also implements the cordis-scoped
  `pluginapi.HostAPI`, wrapping every plugin callback with panic recovery and
  context timeout protection.
- `internal/loader/yaegi`: loads source plugins from embedded or filesystem
  stores, creates one [Yaegi](https://github.com/traefik/yaegi) interpreter per plugin, injects the standard
  library and generated loomos symbols, and maps each plugin to a cordis-go
  fiber plus reverse-order disposers.
- `internal/renderer/mygo`: translates a validated description tree into
  [MyGo](https://github.com/egoist/mygo) native UI. It caches the resolved page/slot structure and keeps signals,
  text inputs, `Show` and `For` bindings local to the host so typing does not
  invoke Yaegi on every keystroke.
- `internal/pluginapi` and `internal/uidesc`: the public contract exposed to
  plugins. Both deliberately avoid Go generics and are extracted into Yaegi's
  symbol table with `go generate`.

### Plugin responsibilities

A plugin is a directory containing a `plugin.json` manifest and a `main.go`
entry point:

```json
{
  "name": "my-plugin",
  "version": "0.1.0",
  "description": "What this plugin contributes",
  "entry": "main.go"
}
```

```go
func Init(api pluginapi.HostAPI) error {
    signal, _, err := api.Signal("my.value", "")
    if err != nil {
        return err
    }
    api.Command("my.action", func(ctx context.Context, args []any) (any, error) {
        return signal.Get(), nil
    })
    api.Page("my.page", func(ctx pluginapi.PageContext) (uidesc.DescNode, error) {
        return uidesc.DescNode{
            Type: uidesc.TypeColumn,
            Children: []uidesc.DescNode{
                {Type: uidesc.TypeText, Props: map[string]any{"text": "Hello from my plugin"}},
            },
        }, nil
    })
    return nil
}
```

Plugins can:

- register pages and slot contributions (`append`, `replace`, `wrap`);
- register/manage named signals for persistent UI state;
- register and execute named commands across plugins;
- emit and listen to events;
- navigate the host to another page.

Plugins do **not** import MyGo, render widgets directly, or manage host
processes. This keeps the UI protocol serializable, inspectable and
validator-enforced.

## Plugin delivery model

### Core plugins (shipped with loomos)

Core plugins live in `plugins/` and are embedded into the binary with
`//go:embed`. They use the reserved `loomos/<name>` namespace:

- `loomos/shell` — application layout, default header/sidebar/content slots;
- `loomos/agent` — AI agent chat page, transcript, agent commands and shell
  slot contributions;
- `loomos/model-echo` — deterministic model-provider plugin used for the
  hello-world flow;
- `loomos/hello` — small example plugin demonstrating page/slot/command/signal
  usage.

Core plugins load first on every startup and cannot be uninstalled or replaced
by user plugins with the same namespace.

### Third-party plugins (user store)

Third-party plugins are installed as real source files under:

```text
~/.loomos/plugins/
  github.com/<org>/<name>/    # installed from a git repository
  local/<name>/               # installed from a local directory
```

Canonical plugin IDs follow Go-import style:

- `github.com/<org>/<name>` for git installs;
- `local/<name>` for local development installs;
- `loomos/<name>` for core plugins (reserved).

The user store holds the actual plugin files, not references to another
checkout. `~/.loomos/installed.json` stores provenance (`source`, `ref`,
`commit`, `version`, `installed_at`) so plugins can be updated or removed
independently even when the upstream repository is unavailable at runtime.

```bash
# Install from git (shorthand, HTTPS or SSH; optional #ref/@ref or --ref)
loomos plugin install github.com/acme/loomos-plugin-weather@v1.0.0
loomos plugin install https://github.com/acme/loomos-plugin-weather.git --ref main

# Install from a local development directory -> local/<name>
loomos plugin install ./path/to/plugin

loomos plugin list
loomos plugin update github.com/acme/loomos-plugin-weather
loomos plugin uninstall github.com/acme/loomos-plugin-weather
```

Installation clones to a temporary directory, validates `plugin.json` and the
entry file, rejects path traversal and symlinks, and atomically materializes
the plugin tree (without `.git`) into the store. Use `LOOMOS_HOME` to isolate
profiles and tests, e.g. `LOOMOS_HOME=/tmp/loomos-test loomos plugin list`.

At startup the loader scans `~/.loomos/plugins/` recursively, derives each
plugin's canonical ID from its relative directory path, validates that
`plugin.json`'s `name` matches the final segment, and rejects duplicate IDs or
the reserved `loomos` namespace.

## Host API and lifecycle

`internal/pluginapi.HostAPI` is the stable surface available to plugins:

```go
type HostAPI interface {
    Page(id string, provider PageProvider) Disposer
    Slot(name string, mode SlotMode, priority int, provider SlotProvider) Disposer
    Navigate(pageID string)

    Signal(name string, initial any) (Signal, Disposer, error)
    Command(name string, handler CommandHandler) Disposer
    ExecCommand(ctx context.Context, name string, args []any) (any, error)

    On(event string, handler func(payload any)) Disposer
    Emit(event string, payload any)
}
```

Every registration returns a `Disposer` and is bound to the plugin's cordis-go
fiber via `ctx.OnDispose`. Disposal order is last-in-first-out. The loader
rejects duplicate plugin IDs; the host rejects duplicate pages, signals and
commands rather than silently overwriting another plugin's resources.

All plugin callbacks — `Init`, page providers, slot providers, command
handlers and event listeners — are guarded by:

- **panic recovery** converted into errors or logged failures instead of
  crashing the host;
- **context timeout protection** (default 5s, configurable on the host/loader);
- **per-plugin serialization** of interpreted callbacks;
- **inactive-scope checks** so a timed-out or unloaded plugin cannot register
  resources after disposal.

## UI description protocol v0.1

Plugins return `uidesc.DescNode` trees:

```go
type DescNode struct {
    Type     string
    ID       string
    Props    map[string]any
    Bind     map[string]string
    On       map[string]CommandRef
    Children []DescNode
}
```

Allowed node types:

`Column`, `Row`, `Box`, `Scroll`, `Spacer`, `Divider`, `Text`, `Button`,
`TextInput`, `Show`, `For`, `Slot`.

Common style/layout props: `padding`, `gap`, `flex`, `align`, `justify`,
`width`, `height`, `bg`, `color`, `fontSize`, `bold`, `fill`, `label`.

Bindings used by the renderer:

- `Bind["text"]`: `signal:<name>`, `item`, `item:<key>`, or `index`.
- `Bind["value"]` on `TextInput`: `signal:<name>` creates a host-side two-way
  binding; typing updates the host signal directly without calling Yaegi.
- `Bind["when"]` on `Show`: truthy signal/item value.
- `Bind["items"]` on `For`: slice signal/item value; children repeat with
  `item`, `item:<key>` and `index` in scope.
- `On["click"]` / `On["submit"]`: `{Command: "...", Args: [...]}`.

Validation runs before rendering and enforces the node whitelist, maximum
depth (32), maximum node count (1000) and maximum text size (64 KiB). Invalid
trees are rejected and replaced with a safe error node.

Slot merge order is deterministic:

1. highest-priority `replace` contribution (or the slot node's default
   children when none exists);
2. all `append` contributions in ascending priority;
3. all `wrap` contributions in ascending priority.

The shell page id is `shell` and its content slot is `content`. When another
page is active, the renderer renders the shell layout and injects the active
page tree into that content slot.

## Renderer design

`internal/renderer/mygo` is an immediate-mode MyGo view backed by a cached
description tree:

- Page and slot providers are interpreted plugin calls; they run only when the
  host's `StructureVersion` changes (registration, unload or navigation).
- Signal changes do not bump the structure version. Typing in a bound
  `TextInput` updates the host signal and MyGo rebuilds the frame directly
  without re-entering Yaegi, preserving focus via stable element keys.
- `Text`, `Show` and `For` bindings are evaluated host-side on each frame from
  the cached tree and live host signals.
- Slot providers are resolved once per structure version, not per frame.
- Invalid or failed page/slot output is replaced with an error node, keeping
  the window responsive.

## Security and trust model

[Yaegi](https://github.com/traefik/yaegi) is a **runtime guardrail, not a security sandbox**. Plugins are trusted
local Go source and can use the standard library exposed to the interpreter.
The current project deliberately does not expose arbitrary third-party Go
module dependencies to plugins; the supported imports are the standard library
plus the generated loomos symbols.

Current guardrails:

- strict `uidesc` validation before rendering;
- panic recovery and timeout protection around every plugin entry/callback;
- cordis-go effect disposal for clean unloads;
- plugin store path/ID validation, symlink rejection and reserved namespace
  protection;
- duplicate resource rejection.

Untrusted plugins will require process or WASM isolation in a future
milestone. Do not rely on Yaegi for sandboxing adversarial code.

## Development

Requirements: Go 1.27+ and the platform requirements of
[MyGo](https://github.com/egoist/mygo).
`cordis-go` is referenced locally via `replace ../cordis-go` in `go.mod` (its
repository currently declares the upstream module path); see `AGENTS.md` for
agent-facing development rules.

```bash
# Run the desktop app (embedded core plugins + ~/.loomos/plugins user plugins)
go run ./cmd/loomos

# Use an isolated plugin store for development
LOOMOS_HOME=/tmp/loomos-dev go run ./cmd/loomos

# Build the host binary
go build -o loomos ./cmd/loomos

# Regenerate Yaegi symbols after changing exported pluginapi/uidesc symbols
PATH="$(go env GOPATH)/bin:$PATH" go generate ./internal/pluginapi/symbols
```

### Tests

Headless core packages must pass with CGO disabled:

```bash
CGO_ENABLED=0 go test ./internal/uidesc/... ./internal/pluginapi/... ./internal/host/... \
  ./internal/loader/yaegi/... ./internal/pluginid/... ./internal/pluginmanifest/... \
  ./internal/pluginmgr/... ./internal/renderer/mygo/...
```

The full suite:

```bash
go test ./...
```

Renderer tests use MyGo's headless `ui.NewTester` to verify rendering, focus,
signal bindings, commands, slot composition and plugin unload behavior without
opening a native window.

## Current state and roadmap

Implemented:

- cordis-go lifecycle integration with reverse-order disposal;
- per-plugin Yaegi interpreters and symbol extraction workflow;
- `uidesc` protocol, validator and MyGo renderer with signal bindings,
  `Show`/`For`, slots and error fallback;
- core embedded plugin loading and third-party plugin store/CLI;
- AI agent chat UI plugin and decoupled echo model plugin;
- headless test coverage across core packages and the renderer.

Planned/next-direction work:

- real model provider plugins replacing `model-echo`;
- agent tool/plugin interfaces and execution policies;
- hot reload and plugin update lifecycle integration;
- permission/capability system and stronger isolation for untrusted plugins;
- packaging and installers for release distribution.

## Directory layout

```text
loomos/
├── README.md
├── AGENTS.md                        # development rules for AI coding agents
├── go.mod
├── cmd/loomos/main.go               # host entry + plugin management CLI
├── internal/
│   ├── pluginapi/                   # stable host API exposed to plugins (no generics)
│   │   ├── api.go
│   │   └── symbols/                 # generated Yaegi symbol table
│   ├── uidesc/                      # description tree protocol v0.1 + validator
│   ├── host/                        # registries + cordis-scoped HostAPI
│   ├── renderer/mygo/               # description tree -> MyGo renderer
│   ├── loader/yaegi/                # Yaegi loading + cordis lifecycle bridge
│   ├── pluginid/                    # canonical IDs and store paths
│   ├── pluginmanifest/              # plugin.json parsing
│   └── pluginmgr/                   # install/list/update/uninstall plugins
└── plugins/                         # embedded core plugins
    ├── embed.go
    ├── shell/
    ├── agent/
    ├── model-echo/
    └── hello/
```
