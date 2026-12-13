# go-agent-harness (gah)

> English | [简体中文](./README.md) (both are maintained in sync)

**A coding-agent harness written in Go** — one static binary, zero runtime dependencies; a
microkernel where everything is a plugin (profile → bundle → patch), with TUI / Web / headless
sharing one process and one codebase.

- **Usage guide** (install / run shapes / command and tool lists / Web / config and data root /
  MCP & ACP / plugin install / build and release): [docs/GUIDE_EN.md](./docs/GUIDE_EN.md)
- Plugin development: [docs/PLUGIN_DEV.md](./docs/PLUGIN_DEV.md) · plugin inventory: [plugins/README.md](./plugins/README.md)
- Design docs and delivery records are local-only and not distributed; what ships is this file,
  the guide, and the commit history

## 1. What it is

- **One static binary**: `CGO_ENABLED=0`, four cross-compile targets (darwin / windows on amd64 / arm64); measured 31.7-34.7 MiB single file, 14.4-16.1 MiB gzipped (smallest on darwin/arm64, largest on windows/amd64; four targets measured 2026-12), gates at 35 / 18 MiB (`scripts/size-check.sh`). **Linux is no longer supported as of 2026-11-20** (the Linux code paths still build from source, but no artifacts are published and CI no longer verifies them).
- **Zero runtime deps**: no Node runtime, no node_modules, no version managers; starts under a bare `env -i`.
- **Fully portable**: the data root is `gah-data/` next to the binary, created on first run; `gah` + `gah-data/` is the whole deployment, upgrades replace a single file.
- **One source, three shapes**: TUI, Web (frontend embedded via `go:embed`) and headless are three profiles of the same process; the desktop shell reuses the same sidecar.

## 2. Features

| Capability | Notes |
|---|---|
| **Micro-kernel** | `core/` holds only ctx / event / plugin (topology + hot reload) / config (profile→bundle→patch) / boot — zero business logic |
| **Everything is a plugin** | Sessions, LLM routing, tools, sandbox, approval, the agent loop and the UI are all plugins; `/plugins` toggles them at runtime, unload undoes side effects |
| **Two UIs + headless** | TUI (bubbletea v2) and Web (Vue 3) are feature-equal and share one `$GAH_HOME`; `--profile headless` for CI and scripts |
| **ReAct loop** | `pre-step → llm/stream → tool/call* → turn/end`, configurable step cap (unlimited by default) |
| **In-turn steering** | Pressing Enter mid-turn injects the message into the running turn; falls back to "queued", `Alt+Up` recalls it |
| **Tool pipeline** | MCP-compatible schemas; `pre-execute` (veto-able) → execute → post-execute → result broadcast; structured errors back to the model |
| **Unified LLM model** | OpenAI-compatible adapter (DeepSeek / OpenAI / Ollama / vLLM / Kimi …) + Anthropic adapter + mock; multiple providers side by side |
| **Sandbox, three levels** | read-only / workspace-write / full-access; uniform write-target adjudication incl. shell redirections and output flags; macOS seatbelt backs it at the process-tree level (the Linux Landlock path stays in the source, but Linux is out of the release matrix) |
| **Approval, three levels** | open / smart (default, asks and waits) / strict; no confirmation channel means a safe reject |
| **Sessions and context** | Per-project isolation, multiple sessions, fork/clone/tree, rolling summarisation over budget, `/cache` hit-rate diagnostics, `/usage` cross-session usage |
| **Parallel sessions** | Web/desktop tabs run independently; within one session turns stay strictly serialised, single writer per session log |
| **Jobs and schedules** | Background jobs, starlark workflows, subagent fan-out, git worktree isolation, scheduled tasks (Chinese scheduling controls, incl. lunar calendar; **disabled by default**, see below) |
| **Notice channel** | `ctx.notices` messages aimed at humans (not in the session log, no tokens); TUI uses terminal notifications, the desktop shell uses system notifications |
| **MCP / ACP, both ways** | MCP client bridge and server mode; `gah acp` is a first-class agent for editors, `acp-client` delegates work to external coding agents |
| **Plugin install** | CLI `/install` and the Web panel share one core: source pinning with drift guard, `--prebuilt`, integrity gate, start/stop at will |
| **Desktop shell** | Go + [mygo](https://github.com/egoist/mygo) (webview mode): tray (double-click shows/hides the window, single click opens the menu, right click opens it directly), notifications, autostart, single instance, multi-session windows, a tray overview panel (is it running? is the service reachable?), `gah-shell.log` diagnostics; auto-update with its own ed25519 manifest and a separate installer (the Windows portable build updates in place too) |
| **Domain customisation** | Role packs gain `templates/` (read-only index) and `recipes/` (read a recipe on demand); built-in samples cover engineering / admin / finance / office, and import/export go through the three rolepack gates (name / family / pack cap) |
| **Tool tiers** | `core` / `deferred`: deferred tools ship no schema; `tool_discover` lists them and `tool_activate` loads one (`defer_rest` / `tools_exclude` configurable) |
| **Embedded memory** | Session search runs on the **embedded mnemo engine** (no model, always base tier); the session log feeds it as it is written; `/memory` commands for browse / prune / import / export |
| **Document preview** | One block model rendered in four places (markdown / text / code / CSV / notebook / PDF / Office): Web workbench, TUI pager, `gah doc` |


## 3. Getting started (minimal)

```bash
git clone https://github.com/nekoleamo/go-agent-harness && cd go-agent-harness
go build -o gah ./cmd/gah && ./gah      # first start creates gah-data/ next to the binary
```

- **No Go toolchain?** Grab `setup.exe` (Windows) or the `.dmg` (macOS) from
  [Releases](https://github.com/nekoleamo/go-agent-harness/releases/latest). Builds are unsigned;
  allow the app once on first launch.
- **A model is required** before you can chat: Web panel → Settings → Provider (base_url / key /
  model; a local Ollama works too), or write `gah-data/config/provider.yaml` directly.
- Quit with `Ctrl+C` twice; a leading `!` runs a shell command through the same sandbox and
  approval pipeline as model tools.

Everything else (three run shapes, global install, CLI flags, the TUI command table, the tool
list, Web panels, environment variables, data root, MCP/ACP, plugin install, build and release)
lives in **[docs/GUIDE_EN.md](./docs/GUIDE_EN.md)**.

## 4. Layout

```
├── cmd/gah/      # boot: profile assembly + CLI flags
├── core/         # micro-kernel: ctx / event / plugin / config / boot
├── sdk/          # the only interface surface plugins depend on (separate module)
├── bundles/      # bundle assembly (base / tui / web / register)
├── plugins/      # host / adapter / policy / tool / mcp / ui plugins (catalogue is the source of truth)
├── extplugins/   # external-process plugin entry points
├── tui/          # bubbletea v2 UI
├── web/          # Web server (SSE/WS + REST + static hosting)
├── web-src/      # Vue 3 + Vite + TS frontend (build output is embedded)
├── desktop/      # Go desktop shell (mygo webview mode) + desktopman update-manifest tool
├── tests/        # end-to-end and unload-matrix tests
└── scripts/      # build / release / gates / checks
```

## 5. License

**MIT License** (see [LICENSE](./LICENSE), © 2026 nekoleamo): use it, modify it, ship it closed-source commercially.
