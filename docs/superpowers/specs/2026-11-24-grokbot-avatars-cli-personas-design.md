# GrokBot-style avatars and CLI-agent personas — design

Date: 2026-11-24

## Overview

Two independent features, designed together and shipped independently:

1. **Persona avatars.** Replace the colored dot used in message bubbles and
   the persona picker with a generated shape+color+eyes icon per persona
   (GrokBot-style), configurable via two new persona frontmatter fields. The
   icon becomes the sole visual identity for a persona across the app,
   including a new avatar-rail switcher that replaces today's `<select>`
   dropdown.
2. **CLI-agent personas.** A persona's `model:` may resolve to a frontier
   coding-agent CLI (Claude Code, Codex CLI) instead of a hosted API model.
   These personas run full agentic passthrough — the CLI edits files and
   runs shell commands for real, against a workspace directory picked per
   conversation — with permissions fully unrestricted. Multi-turn memory
   uses each CLI's native session-resume mechanism. Their activity renders
   using Starshp's existing tool-call bubble UI, display-only.

Builds on the existing persona system
([2026-07-13-persona-foundation-design.md](2026-07-13-persona-foundation-design.md))
and multi-persona `@mention` threads
([2026-07-13-multi-persona-threads-design.md](2026-07-13-multi-persona-threads-design.md)).

**Out of scope for this pass:** avatar animation/motion, an in-app
persona-editor GUI (frontmatter stays hand-edited), a mid-stream
approval/deny UI for CLI actions, sandboxing CLI personas to their
workspace, and any CLI beyond Claude Code / Codex.

## Part 1: Persona avatars

### Frontmatter

Two new optional fields, following the exact pattern `color:` already uses:

```yaml
---
name: Scout
model: claude-sonnet-4-6
color: "#4fb3ff"
avatar_shape: blob    # circle | blob | square | triangle | hexagon
---
```

- `avatar_shape` — optional, one of five fixed shapes (circle, blob, square,
  triangle, hexagon). Omitted → deterministically derived from the
  persona's ID (filename stem), the same scheme `color` already uses, so an
  unconfigured persona still gets a stable, distinct icon across restarts.
- `color` — unchanged; still optional with deterministic fallback. Now
  serves double duty as both the attribution accent and the avatar fill.
- Eyes are static (no animation, per decision) — two simple dots, same
  style on every shape, scaled to the shape's bounding box so different
  shapes read as the same "character family."
- An unrecognized `avatar_shape` value fails validation exactly like a bad
  `color` does today: the persona is disabled and reported by name in the
  startup banner.

### Rendering

Each shape is a small inline SVG parameterized by fill color — no asset
pipeline, uploads, or storage, consistent with the single-binary /
no-CGO philosophy. One shared `renderAvatar(shape, color, size)` helper in
the frontend produces the markup, used in exactly three places:

- Message bubbles — replaces today's `.persona-dot`.
- The new avatar-rail switcher (below).
- The `@mention` autocomplete popup (currently name-only).

### Avatar rail (replaces the persona dropdown)

A horizontal row of avatar icons sits where `personaSel` (the `<select>`)
lives today, directly above the composer. Each icon is the persona's
shape+color+eyes SVG at a compact size, with the name as a
tooltip/hover label.

- **Click an avatar** → pins that persona to the conversation (today's
  `personaSel.value = ...` + `SetConversationPersona` call). The active
  avatar gets a selected-state treatment (ring/raised) so the pinned
  persona is identifiable without reading text.
- **Typed `@` as first character of the composer** → unchanged behavior,
  opens the autocomplete; each row now shows the avatar icon next to the
  name. Avatar-click-to-mention is not built — typed `@` stays the only
  mention entry point, since it's already keyboard-driven.
- **Empty roster** → same empty-state as today's dropdown, rendered as an
  empty rail.
- **Overflow** → horizontal scroll (`overflow-x: auto`), not wrapping —
  keeps a single-line roster strip.
- `personaSel` and its `<option>`-population code in `main.ts` are removed
  entirely; the rail's click handler calls `SetConversationPersona`
  directly.

## Part 2: CLI-agent personas

### Provider architecture

Two new provider types in `models.yaml`: `claude_code` and `codex`,
alongside the existing `anthropic` / `openai` / `gemini` / `openai_compat`.
A persona pins one like any other model:

```yaml
- display: Claude Code (Opus)
  id: claude-opus-4-7        # passed to the CLI as --model
  provider: claude_code
- display: Codex (GPT-5.4)
  id: gpt-5.4-2026-03-05
  provider: codex
```

No API key is required from `.env` for these — the CLIs manage their own
auth (`claude login` / `codex login`, done once outside Starshp).
`appapi.ValidateStartup` instead checks that the binary resolves on `PATH`
(`claude` / `codex`), surfacing a setup notice if not. Auth failures (not
logged in) surface as a runtime error on first send, like any other
provider error.

Two new `ChatProvider` implementations
(`internal/provider/claudecode.go`, `internal/provider/codex.go`) each:

1. Spawn the CLI as a subprocess in non-interactive streaming mode
   (Claude Code: `claude -p ... --output-format stream-json --resume
   <session_id>`; Codex: its equivalent streaming/session flags).
2. Parse the newline-delimited JSON event stream.
3. Translate events into `Delta` frames on the existing channel — text
   chunks become `Delta.Text`; the CLI's own tool actions (file edit, bash)
   become `Delta.ToolCall`-shaped frames for display only; the terminal
   event becomes `Delta{Done: true, StopReason: "end_turn"}`.

**Self-executing tools.** Today, a `ToolCall` delta from `internal/chat`'s
orchestration loop triggers `registry.Execute` and a follow-up provider
call. CLI providers' `ToolCall`-shaped deltas must *not* be routed through
the tool registry — the CLI already executed the action itself. A new
`Provider.SelfExecutesTools() bool` marker (true for `claude_code`/`codex`,
false otherwise) gates this one branch point in the orchestration loop.

### Workspace — picked per conversation

The first time a CLI-backed persona becomes active in a conversation
(pinned, or reached via `@mention`) and no workspace is set yet, Starshp
opens a native folder picker (Wails dialog API) and stores the chosen path
on the **conversation**, not the persona. Switching between a CLI persona
and an API persona mid-thread does not re-prompt; a second CLI persona in
the same conversation reuses the same workspace unless the operator
changes it. A conversation with a CLI persona pinned and no workspace set
shows a "choose a workspace" prompt in place of the composer until one is
picked.

### Session memory — native resume, not transcript replay

Each `(conversation, persona)` pair that has run a CLI turn gets a stored
CLI session ID. Every turn after the first sends only the new user message
plus `--resume <session_id>` (or the Codex equivalent); the CLI's own
session carries prior turns and its awareness of what it already changed
in the workspace. Starshp's event log still records everything for
in-app display/replay — it is simply not what gets *sent* to the CLI.

### Permissions — unrestricted, explicitly flagged

CLI personas run with permissions bypassed (`--dangerously-skip-permissions`
/ Codex's full-auto equivalent) — no per-action approval, no workspace
sandbox enforced by Starshp.

> **Risk callout:** a CLI persona running this way can read/write/execute
> anywhere the OS user running Starshp can — not just inside the picked
> workspace. A prompt-injected or misbehaving turn is not contained by
> Starshp. This is a deliberate per-persona opt-in (only personas that pin
> a `claude_code`/`codex` model get this capability at all) rather than a
> global default, but containment itself is deferred, not built. Revisit
> if/when a pause-for-approval or sandboxed-workspace mode is wanted.

### Activity display

CLI personas populate the existing `assistant_tool_call` / `tool_result`
`Event` kinds, rendered by the existing collapsible tool-call bubble —
no new UI component. A file edit appears as a tool-call block (e.g.
`edit_file`, with the path/diff as input and the CLI's own success/error as
the result); a shell command appears the same way.

A new `SelfExecuted bool` field is carried on the event (alongside the
existing `IsError`) to record that the CLI executed this action itself
rather than Starshp's registry — doesn't change rendering, keeps the data
model honest for future debugging/replay needs.

### `tools:` + CLI providers is a hard validation error

`tools:` whitelists Starshp's own registered tools (`safe_math`,
`search_textbook`); it has no meaning for a CLI that brings its own tool
surface. A persona that sets `tools:` while pinning a `claude_code` or
`codex` model fails validation at startup — disabled, reason given in the
startup banner — consistent with how every other bad persona/model/tool
reference already behaves.

### Textbook grounding (RAG)

Unchanged — a CLI persona can still be handed textbook passages per the
conversation's attached-book scope, same as any other persona.

## Data model

- `personas`: no new DB columns. `avatar_shape` lives in frontmatter,
  parsed by `internal/persona` alongside `color`.
- `conversations`: new nullable `workspace_path TEXT` column, set only once
  a CLI persona becomes active in that conversation.
- New `cli_sessions` table: `conversation_id, persona_id, session_id,
  updated_at` — one row per `(conversation, persona)` pair that has run a
  CLI turn.
- Both additions are additive migrations; existing conversations get
  `workspace_path = NULL` and simply never populate `cli_sessions`.

## Startup validation additions

- `claude` / `codex` binary-on-`PATH` check, surfaced in the startup
  issues banner like a missing API key.
- `tools:` set on a persona pinning a `claude_code`/`codex` model is a hard
  validation error (see above).
- Unrecognized `avatar_shape` value is a hard validation error (see Part 1).

## Testing

**Backend:**
- Unit tests for the two new `ChatProvider` implementations against a
  faked subprocess (stdin/stdout harness) — no real CLI invocation in CI.
- `SelfExecutesTools` branch coverage in the chat orchestration loop.
- Registry/validation tests for `avatar_shape`, the `tools:` +
  CLI-provider hard-error case, and the PATH-check startup issue.

**Frontend:** no automated test infra exists today (manual smoke checklist
per README). Add avatar-rail and CLI-persona-workspace-picker checks to
`docs/SMOKE.md` rather than standing up new frontend test infra, consistent
with the project's existing testing stance.

## Rollout order

Natural dependency chain, each step independently shippable/revertable:

1. Avatars (self-contained, no backend risk).
2. CLI provider plumbing + startup validation.
3. Workspace picker + `cli_sessions` table.
4. Activity-display wiring (`SelfExecuted` flag, tool-call bubble reuse).
5. Smoke pass across both features.
