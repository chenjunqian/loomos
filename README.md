# loomos

`loomos` is a Go rebuild of the ideas in [DeepSeek Harness](https://github.com/deepseek-ai/DeepSeek-Harness):
a small desktop host that runs an extensible AI agent, where UI, layouts,
commands, signals, model providers and agent behavior all come from plugins
loaded at runtime.

Instead of Electron/JS, the host is native Go:

- [MyGo](https://github.com/egoist/mygo) renders the desktop UI.
- [Yaegi](https://github.com/traefik/yaegi) runs plugins as plain Go source —
  no `.so`, no rebuild, no host changes.
- [cordis-go](https://github.com/chenjunqian/cordis-go) manages plugin
  lifecycles, so unloading a plugin cleanly removes everything it registered.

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

### How MyGo fits in

Plugins never touch MyGo. They return a validated `uidesc.DescNode` tree
(high-level description of columns, rows, text, buttons, inputs, slots, …).
The host caches the structure and the MyGo renderer translates it into native
widgets. On every frame, live signal bindings (`Text`, `Show`, `For`,
`TextInput`) are evaluated host-side, so typing never re-enters Yaegi and the
UI stays responsive.

### How Yaegi fits in

Each plugin is a directory with `plugin.json` and `main.go` exposing
`func Init(api pluginapi.HostAPI) error`. The loader creates one Yaegi
interpreter per plugin, injects the standard library plus generated loomos
symbols, and runs `Init`. Everything `Init` registers — pages, slots, signals,
commands, events — returns a disposer tied to the plugin's cordis-go fiber, so
unload unwinds in reverse order. All plugin callbacks are panic-recovered and
timeout-guarded.

Core plugins are embedded in the binary; third-party plugins live as source
files in `~/.loomos/plugins/` and can be installed from git or a local
directory with the `loomos plugin` CLI.

## Example plugin

```go
func Init(api pluginapi.HostAPI) error {
    api.Page("notes", func(ctx pluginapi.PageContext) (uidesc.DescNode, error) {
        return uidesc.DescNode{
            Type: uidesc.TypeText,
            Props: map[string]any{"text": "Hello from my plugin"},
        }, nil
    })
    return nil
}
```

## UI protocol

Plugins describe UI with `uidesc.DescNode` trees instead of importing MyGo.
Each node has a whitelisted `Type` (`Column`, `Row`, `Box`, `Scroll`,
`Spacer`, `Divider`, `Text`, `Button`, `TextInput`, `Show`, `For`, `Slot`),
static `Props`, dynamic `Bind` expressions (`signal:name`, `item`, `item.field`,
`index`) and `On` command references (`click`, `submit`).

Position comes from nesting and child order, not coordinates. `Column` stacks
vertically, `Row` horizontally, `Box` overlays, and `Scroll` scrolls. Styling
props supported by the renderer include `padding`, `gap`, `flex`, `width`,
`height`, `minWidth`, `maxWidth`, `fill`, `align`, `justify`, `bg`, `color`,
`fontSize`, `bold`, `label`, `radius`, `border` and `borderColor`.

### Extensible internal UI slots

Core plugins keep their layouts modifiable by third-party plugins through
`Slot` nodes. Shell defaults live in `loomos/shell`; chat defaults live in
`loomos/agent`:

- Shell: `sidebar`, `sidebar.brand`, `sidebar.new-session`, `sidebar.nav`,
  `sidebar.workspace`, `sidebar.sessions`, `sidebar.footer`, `header`,
  `content`
- Agent: `chat.transcript`, `chat.empty`, `chat.messages`, `chat.composer`,
  `chat.composer.input`, `chat.composer.actions`

A third-party plugin can target any of these with `api.Slot(name, mode,
priority, provider)` using `SlotReplace`, `SlotAppend` or `SlotWrap`.

## Development

Requires Go 1.27+ and MyGo's platform requirements.

```bash
go run ./cmd/loomos        # run with embedded core plugins + ~/.loomos/plugins
go test ./...              # full test suite
go build -o loomos ./cmd/loomos
```

See `AGENTS.md` for contribution rules. Yaegi is a runtime guardrail, not a
security sandbox: treat plugins as trusted local Go code.
