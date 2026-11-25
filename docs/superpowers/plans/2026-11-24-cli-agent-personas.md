# CLI-Agent Personas Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let a persona's `model:` resolve to a frontier coding-agent CLI (Claude Code, Codex CLI) instead of a hosted API model. The CLI runs full agentic passthrough — editing files and running shell commands for real, against a workspace directory picked per conversation — with permissions unrestricted, native session resume for multi-turn memory, and its activity rendered through Starshp's existing tool-call bubble UI.

**Architecture:** Two new `ChatProvider` implementations (`claude_code`, `codex`) spawn their CLI as a subprocess per turn and translate its NDJSON stream into the existing `Delta` channel. Because these CLIs execute their own tool calls, a new `SelfExecutingProvider` marker interface lets `internal/chat`'s orchestration loop skip the tool-registry dispatch for exactly these two providers and persist the CLI's self-reported result directly. Workspace path and native session ID are new per-conversation state in `internal/store`, threaded into `provider.New` via a new `CLIOptions` parameter.

**Tech Stack:** Go (`internal/provider`, `internal/chat`, `internal/store`, `internal/appapi`), `os/exec` subprocess + NDJSON parsing, Wails v2 `pkg/runtime` dialog API, vanilla TypeScript frontend.

**Spec:** [`docs/superpowers/specs/2026-11-24-grokbot-avatars-cli-personas-design.md`](../specs/2026-11-24-grokbot-avatars-cli-personas-design.md) — Part 2 only ("CLI-agent personas"). Part 1 (avatars) is covered by [`2026-11-24-persona-avatars.md`](2026-11-24-persona-avatars.md) and is a soft prerequisite: Task 8 here extends the avatar rail's click handler that plan builds. If Part 1 hasn't merged yet, Task 8 falls back to extending the current `personaSel` dropdown handler instead — functionally equivalent, just a different DOM hook.

## Status

| Task | Status |
| --- | --- |
| 1. Provider-layer types | committed |
| 2. claude_code ChatProvider | committed |
| 3. codex ChatProvider | committed |
| 4. Factory wiring, startup PATH check, tools: hard-error | committed |
| 5. Store schema | committed |
| 6. chat orchestration self-executing branch | committed |
| 7. appapi wiring | committed |
| 8. Frontend workspace prompt | committed |
| 9. Example config, smoke checklist | in-progress |

(todo / in-progress / reviewed / committed — updated immediately after each task so an interrupted session can resume from this table alone. Detailed state also lives in the SDD ledger at `.superpowers/sdd/2026-11-24-cli-agent-personas/progress.md`.)

## Global Constraints

- Permissions are fully unrestricted (`--dangerously-skip-permissions` / Codex's full-auto equivalent) — no approval gate, no sandbox enforced by Starshp (spec Part 2 §Permissions). **This is a real security tradeoff**: a CLI persona can act anywhere the OS user running Starshp can, not just inside the picked workspace.
- Workspace is picked **per conversation**, stored on the conversation, not the persona (spec Part 2 §Workspace).
- Multi-turn memory uses each CLI's **native session resume**, not Starshp's transcript replay — only the new user message is sent per turn after the first (spec Part 2 §Session memory).
- CLI activity (file edits, shell commands) renders through the **existing** tool-call bubble UI, display-only — no new UI component (spec Part 2 §Activity display).
- `tools:` set on a persona pinning `claude_code`/`codex` is a **hard validation error** at startup, same disable-and-report treatment as every other bad persona config (spec Part 2, confirmed in conversation).
- No API key required for these providers — the CLI manages its own auth; Starshp only checks the binary resolves on `PATH` (spec Part 2 §Provider architecture).
- **External-tool caveat:** the exact CLI flags and NDJSON stream field names below are this plan's best specification from current documentation. Claude Code and Codex CLI are evolving tools Starshp does not control — Task 2 Step 1 and Task 3 Step 1 each start with a manual probe of the real, installed CLI's output to confirm or correct the field names before the parser is written against them.
- No real CLI subprocess is invoked in automated tests — Tasks 2 and 3 inject a fake runner so CI never depends on `claude`/`codex` being installed.

## Review Focus

- A conversation with a CLI persona pinned but **no workspace set yet** must not silently run the CLI in some default directory (e.g. the Starshp binary's cwd) — `provider.New` must hard-error with a clear config message, since this is the one path that bypasses the frontend's proactive picker (an `@mention` to a CLI persona in a workspace-less conversation).
- A CLI subprocess that **exits non-zero or writes malformed NDJSON mid-stream** must surface as a normal `provider_error` run failure (via the existing `handleStreamErr`/`errorOut` path), not a panic or a silently truncated reply — both providers' parsers must treat a broken line as a stream error, not a swallowed no-op.
- **Session ID persistence must survive a mid-turn failure.** If the CLI emits its init event (carrying the session ID) and then the process fails before completing, the session ID must already be persisted — Tasks 2/3 call `Sessions.SetCLISession` as soon as the ID is known, not after the stream completes successfully.
- A persona's `tools:` field combined with a `claude_code`/`codex` model must be caught **at startup**, not surfaced as a confusing runtime error when the tool is "used" — Task 4's validation pass runs before any conversation can reach that persona.
- **Cancelling an in-flight CLI run** (the existing Stop button / context cancellation) must actually stop the subprocess, not leave an orphaned `claude`/`codex` process running after Starshp reports the run cancelled — Task 2/3's runner must kill the process group on `ctx.Done()`, mirroring what the existing API providers get for free from their HTTP client's context support.

---

### Task 1: Provider-layer types — `CLIOptions`, `CLISessionStore`, `SelfExecutingProvider`, registry validation

**Files:**
- Create: `internal/provider/cliagent.go`
- Modify: `internal/provider/provider.go` (`ToolCall` struct, `SelfExecutingProvider` interface)
- Modify: `internal/provider/registry.go` (`LoadRegistry` validation switch)
- Modify: `internal/provider/registry_test.go`

**Interfaces:**
- Produces: `provider.CLIOptions{WorkspaceDir, Sessions, ConversationID, PersonaID string}`, `provider.CLISessionStore` interface (`GetCLISession(convID, personaID string) (sessionID string, ok bool, err error)`, `SetCLISession(convID, personaID, sessionID string) error`), `provider.SelfExecutingProvider` interface (`SelfExecutesTools() bool`), `provider.ToolCall.Output string` / `.IsError bool` fields — consumed by Tasks 2, 3, 4, 6.

- [ ] **Step 1: Write the failing registry validation tests**

Add to `registry_test.go` (mirroring the existing `openai_compat`/`gemini` provider-specific validation tests in that file):

```go
func TestLoadRegistryAcceptsClaudeCodeAndCodexProviders(t *testing.T) {
	yaml := `models:
  - display: Claude Code
    id: claude-opus-4-7
    provider: claude_code
  - display: Codex
    id: gpt-5.4
    provider: codex
`
	path := writeTempYAML(t, yaml) // existing test helper in this file; if absent, use os.CreateTemp + WriteString per the file's existing pattern
	reg, err := LoadRegistry(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(reg.Models) != 2 {
		t.Fatalf("want 2 models, got %d", len(reg.Models))
	}
}

func TestLoadRegistryRejectsBaseURLOnClaudeCodeAndCodex(t *testing.T) {
	for _, provider := range []string{"claude_code", "codex"} {
		yaml := "models:\n  - display: X\n    id: x\n    provider: " + provider + "\n    base_url: http://localhost:1\n"
		path := writeTempYAML(t, yaml)
		if _, err := LoadRegistry(path); err == nil {
			t.Errorf("provider %s: base_url accepted, want rejection", provider)
		}
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/provider/... -run ClaudeCodeAndCodex -v`
Expected: FAIL — `LoadRegistry` rejects `claude_code`/`codex` as an unknown/unsupported provider (whatever the current switch's default behavior is — check it returns an error, not a silent pass, before writing the fix).

- [ ] **Step 3: Extend `registry.go`'s validation switch**

In `LoadRegistry`'s `switch m.Provider` block, add `claude_code` and `codex` alongside `gemini`'s existing `base_url`-rejection case:
```go
case "claude_code", "codex":
	if m.BaseURL != "" {
		return Registry{}, fmt.Errorf("model %s: base_url is not allowed for provider %s", m.ID, m.Provider)
	}
	if m.APIKeyEnv != "" {
		return Registry{}, fmt.Errorf("model %s: api_key_env is not allowed for provider %s (the CLI manages its own auth)", m.ID, m.Provider)
	}
```

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/provider/... -v`
Expected: PASS, including pre-existing tests (confirms the switch addition didn't disturb `openai`/`anthropic`/`gemini`/`openai_compat` cases).

- [ ] **Step 5: Add `ToolCall.Output`/`.IsError` and `SelfExecutingProvider` to `provider.go`**

In the `ToolCall` struct, add after `Metadata`:
```go
// Output and IsError are populated only by a SelfExecutingProvider
// (claude_code, codex), whose own runtime already ran the action before
// this delta reached Starshp. runLoop uses them directly instead of
// dispatching through the tool registry. Empty/false for every other
// provider.
Output  string
IsError bool
```

After the `ChatProvider` interface, add:
```go
// SelfExecutingProvider is implemented by a ChatProvider whose own runtime
// executes tool calls (file edits, shell commands) before the delta ever
// reaches Starshp — claude_code and codex. internal/chat's orchestration
// loop checks for this via a type assertion instead of routing the
// provider's ToolCall deltas through the tool registry.
type SelfExecutingProvider interface {
	SelfExecutesTools() bool
}
```

- [ ] **Step 6: Create `cliagent.go` with the shared CLI types**

```go
package provider

// CLIOptions carries the per-send state a CLI-agent provider (claude_code,
// codex) needs: the workspace directory to run in and where to persist/
// resume its native session ID. The zero value is safe for every other
// provider — New ignores it entirely unless the resolved model's provider
// is claude_code or codex.
type CLIOptions struct {
	WorkspaceDir   string
	Sessions       CLISessionStore
	ConversationID string
	PersonaID      string
}

// CLISessionStore persists the native CLI session ID per (conversation,
// persona) pair, so a multi-turn CLI conversation resumes the CLI's own
// session instead of replaying transcript. Implemented structurally by
// *store.Store (internal/store does not import this package).
type CLISessionStore interface {
	GetCLISession(convID, personaID string) (sessionID string, ok bool, err error)
	SetCLISession(convID, personaID, sessionID string) error
}
```

- [ ] **Step 7: Run the full package test suite**

Run: `go test ./internal/provider/... -v`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/provider/cliagent.go internal/provider/provider.go internal/provider/registry.go internal/provider/registry_test.go
git commit -m "feat(provider): claude_code/codex provider types and registry validation"
```

---

### Task 2: `claude_code` `ChatProvider` implementation

**Files:**
- Create: `internal/provider/claudecode.go`
- Create: `internal/provider/claudecode_test.go`

**Interfaces:**
- Consumes: `provider.CLIOptions`, `provider.CLISessionStore`, `provider.SelfExecutingProvider`, `provider.ToolCall.Output/.IsError` (Task 1).
- Produces: `provider.NewClaudeCode(modelID string, opts CLIOptions) ChatProvider` — consumed by Task 4 (factory).

- [ ] **Step 1: Probe the real CLI's stream-json output once, manually**

Run (outside the test suite, with the `claude` CLI installed and logged in): `claude -p "say hi" --output-format stream-json --verbose --dangerously-skip-permissions`. Compare the actual NDJSON lines against the struct shapes in Step 3 below. If a field name differs (this plan was written from current public docs, not the exact installed version), adjust the struct tags in Step 3 to match reality before proceeding — the tests in Step 2/4 pin whatever shape you confirm here.

- [ ] **Step 2: Write the failing tests against an injectable runner**

```go
package provider

import (
	"context"
	"strings"
	"testing"
)

// fakeRunner lets tests supply canned NDJSON instead of spawning a real
// claude process. See Step 3 for the cliRunner interface it implements.
type fakeRunner struct {
	lines []string
	gotArgs []string
}

func (f *fakeRunner) Run(ctx context.Context, args []string, stdin string) (<-chan string, error) {
	f.gotArgs = args
	ch := make(chan string, len(f.lines))
	for _, l := range f.lines {
		ch <- l
	}
	close(ch)
	return ch, nil
}

type fakeSessions struct {
	sessions map[string]string // convID+"|"+personaID -> sessionID
}

func (f *fakeSessions) GetCLISession(convID, personaID string) (string, bool, error) {
	id, ok := f.sessions[convID+"|"+personaID]
	return id, ok, nil
}
func (f *fakeSessions) SetCLISession(convID, personaID, sessionID string) error {
	if f.sessions == nil {
		f.sessions = map[string]string{}
	}
	f.sessions[convID+"|"+personaID] = sessionID
	return nil
}

func TestClaudeCodeStreamEmitsTextAndPersistsSession(t *testing.T) {
	sessions := &fakeSessions{}
	r := &fakeRunner{lines: []string{
		`{"type":"system","subtype":"init","session_id":"sess-1"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hello"}]}}`,
		`{"type":"result","subtype":"success","session_id":"sess-1","result":"Hello"}`,
	}}
	p := newClaudeCodeWithRunner("claude-opus-4-7", CLIOptions{
		WorkspaceDir: t.TempDir(), Sessions: sessions,
		ConversationID: "conv1", PersonaID: "p1",
	}, r)
	ch, err := p.Stream(context.Background(), ChatRequest{
		Events: []Event{{Kind: "user_message", Text: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var done bool
	for d := range ch {
		text.WriteString(d.Text)
		if d.Done {
			done = true
			if d.StopReason != "end_turn" {
				t.Errorf("StopReason = %q, want end_turn", d.StopReason)
			}
		}
	}
	if !done {
		t.Fatal("stream never signalled Done")
	}
	if text.String() != "Hello" {
		t.Errorf("text = %q, want Hello", text.String())
	}
	if id, ok, _ := sessions.GetCLISession("conv1", "p1"); !ok || id != "sess-1" {
		t.Errorf("session not persisted: %q, %v", id, ok)
	}
	// Confirm --resume is omitted on a first turn (no prior session).
	for _, a := range r.gotArgs {
		if a == "--resume" {
			t.Error("--resume present on a first turn with no prior session")
		}
	}
}

func TestClaudeCodeStreamResumesExistingSession(t *testing.T) {
	sessions := &fakeSessions{sessions: map[string]string{"conv1|p1": "sess-old"}}
	r := &fakeRunner{lines: []string{
		`{"type":"result","subtype":"success","session_id":"sess-old","result":"ok"}`,
	}}
	p := newClaudeCodeWithRunner("claude-opus-4-7", CLIOptions{
		WorkspaceDir: t.TempDir(), Sessions: sessions,
		ConversationID: "conv1", PersonaID: "p1",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		Events: []Event{{Kind: "user_message", Text: "hi again"}},
	})
	for range ch {
	}
	found := false
	for i, a := range r.gotArgs {
		if a == "--resume" && i+1 < len(r.gotArgs) && r.gotArgs[i+1] == "sess-old" {
			found = true
		}
	}
	if !found {
		t.Error("--resume sess-old not passed on a turn with an existing session")
	}
}

func TestClaudeCodeStreamSurfacesMalformedLineAsError(t *testing.T) {
	r := &fakeRunner{lines: []string{`not json`}}
	p := newClaudeCodeWithRunner("claude-opus-4-7", CLIOptions{
		WorkspaceDir: t.TempDir(), Sessions: &fakeSessions{},
		ConversationID: "c", PersonaID: "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var sawErr bool
	for d := range ch {
		if d.Err != nil {
			sawErr = true
		}
	}
	if !sawErr {
		t.Error("malformed NDJSON line did not produce a Delta.Err")
	}
}

func TestClaudeCodeSelfExecutesTools(t *testing.T) {
	p := newClaudeCodeWithRunner("m", CLIOptions{Sessions: &fakeSessions{}}, &fakeRunner{})
	se, ok := p.(SelfExecutingProvider)
	if !ok || !se.SelfExecutesTools() {
		t.Error("claudeCodeProvider must implement SelfExecutingProvider returning true")
	}
}

func TestClaudeCodeOnlyPassesNewestUserMessage(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"result","subtype":"success","session_id":"s","result":"ok"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newClaudeCodeWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{
		{Kind: "user_message", Text: "turn one"},
		{Kind: "assistant_text", Text: "reply one"},
		{Kind: "user_message", Text: "turn two"},
	}})
	for range ch {
	}
	if r.gotArgs[len(r.gotArgs)-1] != "turn two" {
		t.Errorf("prompt arg = %q, want only the newest user message", r.gotArgs[len(r.gotArgs)-1])
	}
}

// Review Focus: session ID must be persisted as soon as it's known, even if
// the stream fails on a later line — a mid-turn crash must not lose the
// session the CLI already established.
func TestClaudeCodeSessionPersistedBeforeLaterStreamFailure(t *testing.T) {
	sessions := &fakeSessions{}
	r := &fakeRunner{lines: []string{
		`{"type":"system","subtype":"init","session_id":"sess-1"}`,
		`not json`,
	}}
	p := newClaudeCodeWithRunner("m", CLIOptions{
		Sessions: sessions, ConversationID: "c", PersonaID: "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	for range ch {
	}
	if id, ok, _ := sessions.GetCLISession("c", "p"); !ok || id != "sess-1" {
		t.Errorf("session not persisted before the later malformed-line failure: id=%q ok=%v", id, ok)
	}
}

// Review Focus: cancelling the context must actually kill the subprocess,
// not leave it running after Starshp reports the run cancelled. Uses the
// Go stdlib's own TestHelperProcess pattern (see os/exec's tests) so no
// real claude/codex binary is involved — the "subprocess" is this same
// test binary re-invoked in a mode that just sleeps.
func TestExecRunnerKillsProcessOnContextCancel(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		time.Sleep(5 * time.Second)
		return
	}
	if err := os.Setenv("GO_WANT_HELPER_PROCESS", "1"); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("GO_WANT_HELPER_PROCESS")
	ctx, cancel := context.WithCancel(context.Background())
	r := execRunner{bin: os.Args[0]}
	ch, err := r.Run(ctx, []string{"-test.run=TestExecRunnerKillsProcessOnContextCancel"}, "")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("Run's output channel did not close within 2s of context cancellation — process likely not killed")
	}
}
```
(This last test needs `"os"` and `"time"` added to the file's imports.)

- [ ] **Step 3: Run tests to verify they fail**

Run: `go test ./internal/provider/... -run ClaudeCode -v`
Expected: FAIL — `newClaudeCodeWithRunner` undefined.

- [ ] **Step 4: Implement `claudecode.go`**

```go
package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// cliRunner abstracts subprocess execution so tests inject canned output
// instead of spawning a real CLI. Run streams stdout lines on the returned
// channel (closed when the process exits) and must terminate the process
// when ctx is cancelled.
type cliRunner interface {
	Run(ctx context.Context, args []string, stdin string) (<-chan string, error)
}

// execRunner is the real cliRunner, spawning the named binary.
type execRunner struct{ bin string }

func (r execRunner) Run(ctx context.Context, args []string, stdin string) (<-chan string, error) {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	ch := make(chan string)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			ch <- sc.Text()
		}
		_ = cmd.Wait()
	}()
	return ch, nil
}

type claudeCodeProvider struct {
	modelID string
	opts    CLIOptions
	runner  cliRunner
}

// NewClaudeCode builds the claude_code ChatProvider. modelID is passed to
// the CLI's --model flag.
func NewClaudeCode(modelID string, opts CLIOptions) ChatProvider {
	return newClaudeCodeWithRunner(modelID, opts, execRunner{bin: "claude"})
}

func newClaudeCodeWithRunner(modelID string, opts CLIOptions, r cliRunner) ChatProvider {
	return &claudeCodeProvider{modelID: modelID, opts: opts, runner: r}
}

func (p *claudeCodeProvider) SelfExecutesTools() bool { return true }

// claudeCodeLine is the subset of Claude Code's --output-format stream-json
// NDJSON shape this adapter reads. Confirmed/adjusted against a real probe
// in Task 2 Step 1.
type claudeCodeLine struct {
	Type      string `json:"type"`    // "system" | "assistant" | "user" | "result"
	Subtype   string `json:"subtype"` // init | success | error_*
	SessionID string `json:"session_id"`
	Result    string `json:"result"`
	Message   struct {
		Content []struct {
			Type     string          `json:"type"` // "text" | "tool_use" | "tool_result"
			Text     string          `json:"text"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
			ToolUseID string         `json:"tool_use_id"`
			ContentText string       `json:"content"` // tool_result's own text body
			IsError   bool           `json:"is_error"`
		} `json:"content"`
	} `json:"message"`
}

func (p *claudeCodeProvider) Stream(ctx context.Context, req ChatRequest) (<-chan Delta, error) {
	prompt := newestUserMessage(req.Events)
	args := []string{"-p", prompt, "--output-format", "stream-json", "--verbose",
		"--dangerously-skip-permissions", "--model", p.modelID}
	if id, ok, _ := p.opts.Sessions.GetCLISession(p.opts.ConversationID, p.opts.PersonaID); ok && id != "" {
		args = append(args, "--resume", id)
	}
	lines, err := p.runner.Run(ctx, args, "")
	if err != nil {
		return nil, err
	}
	out := make(chan Delta)
	go func() {
		defer close(out)
		pending := map[string]string{} // tool_use id -> name, for pairing a later tool_result line
		for raw := range lines {
			var l claudeCodeLine
			if err := json.Unmarshal([]byte(raw), &l); err != nil {
				out <- Delta{Err: fmt.Errorf("claude_code: malformed stream-json line: %w", err)}
				return
			}
			if l.SessionID != "" {
				_ = p.opts.Sessions.SetCLISession(p.opts.ConversationID, p.opts.PersonaID, l.SessionID)
			}
			switch l.Type {
			case "assistant":
				for _, c := range l.Message.Content {
					switch c.Type {
					case "text":
						out <- Delta{Text: c.Text}
					case "tool_use":
						pending[c.ID] = c.Name
						out <- Delta{ToolCall: &ToolCall{ID: c.ID, Name: c.Name, Input: c.Input}}
					}
				}
			case "user":
				for _, c := range l.Message.Content {
					if c.Type != "tool_result" {
						continue
					}
					out <- Delta{ToolCall: &ToolCall{
						ID: c.ToolUseID, Name: pending[c.ToolUseID],
						Output: c.ContentText, IsError: c.IsError,
					}}
				}
			case "result":
				reason := "end_turn"
				if l.Subtype != "success" {
					reason = "error"
				}
				out <- Delta{Done: true, StopReason: reason}
			}
		}
	}()
	return out, nil
}

// newestUserMessage returns the text of the last user_message in events —
// the CLI's own --resume session already carries everything before it.
func newestUserMessage(events []Event) string {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Kind == "user_message" {
			return events[i].Text
		}
	}
	return ""
}
```

Note: this emits one `Delta{ToolCall:...}` for the call and a second `Delta{ToolCall:...}` carrying the paired result — both with the same `ID`. Task 6's `runLoop` change (below) must treat these as two parts of the same call: the first establishes `Name`/`Input` (persist as `assistant_tool_call`), the second carries `Output`/`IsError` (persist as `tool_result`). Design this pairing explicitly in Task 6 Step 3 rather than assuming one delta carries both.

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/provider/... -run ClaudeCode -v`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/provider/claudecode.go internal/provider/claudecode_test.go
git commit -m "feat(provider): claude_code ChatProvider via stream-json subprocess"
```

---

### Task 3: `codex` `ChatProvider` implementation

**Files:**
- Create: `internal/provider/codex.go`
- Create: `internal/provider/codex_test.go`

**Interfaces:**
- Consumes: `cliRunner`, `execRunner` (Task 2 — same package, reused verbatim), `provider.CLIOptions`/`CLISessionStore`/`SelfExecutingProvider` (Task 1).
- Produces: `provider.NewCodex(modelID string, opts CLIOptions) ChatProvider` — consumed by Task 4.

- [ ] **Step 1: Probe the real CLI's JSON output once, manually**

Run (with `codex` installed and logged in): `codex exec "say hi" --json --model <id> --sandbox danger-full-access`. Confirm the actual event shape and session-id field name against Step 3's struct before writing the parser — adjust as needed, exactly as Task 2 Step 1 does for Claude Code.

- [ ] **Step 2: Write the failing tests**

Mirror Task 2's five tests verbatim in shape (`TestCodexStreamEmitsTextAndPersistsSession`, `TestCodexStreamResumesExistingSession`, `TestCodexStreamSurfacesMalformedLineAsError`, `TestCodexSelfExecutesTools`, `TestCodexOnlyPassesNewestUserMessage`), using `newCodexWithRunner` in place of `newClaudeCodeWithRunner` and whatever canned JSON lines match Step 1's confirmed shape (fall back to the same field names as `claudeCodeLine` if Codex's `--json` output turns out structurally similar — confirm in Step 1).

- [ ] **Step 3: Run tests to verify they fail**

Run: `go test ./internal/provider/... -run Codex -v`
Expected: FAIL — `newCodexWithRunner` undefined.

- [ ] **Step 4: Implement `codex.go`**

Mirror `claudecode.go`'s structure: a `codexProvider` struct wrapping `modelID`, `opts CLIOptions`, `runner cliRunner`; `NewCodex`/`newCodexWithRunner` constructors; `SelfExecutesTools() bool { return true }`; a `codexLine` struct matching Step 1's confirmed shape; and a `Stream` method building Codex's invocation (`codex exec <prompt> --json --model <modelID> --sandbox danger-full-access [--resume <sessionID>]` — confirm exact flag names in Step 1) and parsing its stream the same way `claudecode.go` does. Reuse `cliRunner`/`execRunner`/`newestUserMessage` from Task 2 directly (same package) — do not redefine them.

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/provider/... -run Codex -v`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/provider/codex.go internal/provider/codex_test.go
git commit -m "feat(provider): codex ChatProvider via subprocess JSON streaming"
```

---

### Task 4: Factory wiring, startup PATH check, and the `tools:` hard-error

**Files:**
- Modify: `internal/provider/factory.go`
- Modify: `internal/provider/factory_test.go`
- Modify: `internal/appapi/validate.go`
- Modify: `internal/appapi/api.go` (`NewAPI`, add `disableToolsOnCLIPersonas`)
- Modify: `internal/appapi/api_test.go`

**Interfaces:**
- Consumes: `provider.NewClaudeCode`, `provider.NewCodex` (Tasks 2, 3).
- Produces: `provider.New(reg Registry, modelID string, keys Keys, cli CLIOptions) (ChatProvider, error)` (signature change — both existing call sites updated in this task), `appapi.disableToolsOnCLIPersonas(reg persona.Registry, models provider.Registry) persona.Registry` — consumed by Task 7.

- [ ] **Step 1: Write the failing factory tests**

Add to `factory_test.go`:

```go
func TestNewClaudeCodeRequiresWorkspace(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "m", Provider: "claude_code"}}}
	_, err := New(reg, "m", Keys{}, CLIOptions{})
	if err == nil {
		t.Fatal("want error for empty WorkspaceDir, got nil")
	}
}

func TestNewClaudeCodeSucceedsWithWorkspace(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "m", Provider: "claude_code"}}}
	p, err := New(reg, "m", Keys{}, CLIOptions{WorkspaceDir: t.TempDir(), Sessions: &fakeSessions{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(SelfExecutingProvider); !ok {
		t.Error("want a SelfExecutingProvider")
	}
}

func TestNewCodexRequiresWorkspace(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "m", Provider: "codex"}}}
	_, err := New(reg, "m", Keys{}, CLIOptions{})
	if err == nil {
		t.Fatal("want error for empty WorkspaceDir, got nil")
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/provider/... -run 'ClaudeCodeRequiresWorkspace|CodexRequiresWorkspace|ClaudeCodeSucceedsWithWorkspace' -v`
Expected: FAIL (compile error — `New` doesn't take a 4th argument yet) and/or "unsupported provider" error.

- [ ] **Step 3: Extend `New`'s signature and switch in `factory.go`**

```go
func New(reg Registry, modelID string, keys Keys, cli CLIOptions) (ChatProvider, error) {
```

Add two cases to the `switch m.Provider` block, alongside the existing `gemini` case:
```go
case "claude_code":
	if cli.WorkspaceDir == "" {
		return nil, AppError{"config", "No workspace directory set for this conversation. Pin this assistant again to choose one.", false}
	}
	return NewClaudeCode(m.ID, cli), nil
case "codex":
	if cli.WorkspaceDir == "" {
		return nil, AppError{"config", "No workspace directory set for this conversation. Pin this assistant again to choose one.", false}
	}
	return NewCodex(m.ID, cli), nil
```

- [ ] **Step 4: Update the two existing non-test call sites of `provider.New`**

- `internal/appapi/api.go:313` — add a 4th argument. Leave it as a zero `provider.CLIOptions{}` for now; Task 7 fills in the real values once workspace/session plumbing exists.
- `internal/eval/quality_test.go:78` — add `provider.CLIOptions{}` (eval never exercises CLI personas).

Grep the repo for any other `provider.New(` call outside `docs/` and `_test.go` files you haven't already found, and update the same way — the two above are the only ones found during planning.

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/provider/... ./internal/eval/... ./internal/appapi/... -v`
Expected: PASS.

- [ ] **Step 6: Write the failing startup-validation test**

Add to an appropriate `validate_test.go` (create if it doesn't exist, following the style of the existing tests in `validate.go`'s package):

```go
func TestValidateStartupReportsMissingClaudeCodeBinary(t *testing.T) {
	reg := provider.Registry{Models: []provider.ModelInfo{{ID: "m", Provider: "claude_code"}}}
	issues := ValidateStartup(config.Config{}, reg)
	found := false
	for _, is := range issues {
		if strings.Contains(is, "Claude Code CLI") {
			found = true
		}
	}
	if !found {
		t.Errorf("issues = %v, want one mentioning the Claude Code CLI", issues)
	}
}
```

(This test's binary-missing assumption holds in CI, where `claude` is not installed. If it ever runs somewhere `claude` IS on `PATH`, it will fail — acceptable per the plan's existing "no real CLI invocation in automated tests" constraint; the check itself, `exec.LookPath`, is what's under test, not the binary's absence.)

- [ ] **Step 7: Run test to verify it fails**

Run: `go test ./internal/appapi/... -run MissingClaudeCodeBinary -v`
Expected: FAIL — no such issue is reported yet.

- [ ] **Step 8: Add the PATH checks to `validate.go`**

```go
if needsCLIBinary(reg, "claude_code") {
	if _, err := exec.LookPath("claude"); err != nil {
		issues = append(issues, "Claude Code CLI (\"claude\") not found on PATH.")
	}
}
if needsCLIBinary(reg, "codex") {
	if _, err := exec.LookPath("codex"); err != nil {
		issues = append(issues, "Codex CLI (\"codex\") not found on PATH.")
	}
}
```
Add `needsCLIBinary(reg provider.Registry, want string) bool`, mirroring the existing `needsOpenAIKey`/`needsAnthropicKey`/`needsGeminiKey` helpers' shape (iterate `reg.Models`, return true if any `m.Provider == want`). Import `"os/exec"`.

- [ ] **Step 9: Run test to verify it passes**

Run: `go test ./internal/appapi/... -v`
Expected: PASS.

- [ ] **Step 10: Write the failing `disableToolsOnCLIPersonas` test**

Add to `api_test.go`, mirroring the existing `TestDisableUnrenderablePersonas` (line 45) structure:

```go
func TestDisableToolsOnCLIPersonas(t *testing.T) {
	reg := persona.Registry{Personas: []persona.Persona{
		{ID: "coder", Model: "cc", Tools: []string{"safe_math"}},
		{ID: "clean", Model: "cc"},
	}}
	models := provider.Registry{Models: []provider.ModelInfo{{ID: "cc", Provider: "claude_code"}}}
	out := disableToolsOnCLIPersonas(reg, models)
	if len(out.Personas) != 1 || out.Personas[0].ID != "clean" {
		t.Errorf("Personas = %v, want only clean", out.Personas)
	}
	if len(out.Issues) != 1 || !strings.Contains(out.Issues[0].Reason, "tools:") {
		t.Errorf("Issues = %v, want one mentioning tools:", out.Issues)
	}
}
```

- [ ] **Step 11: Run test to verify it fails**

Run: `go test ./internal/appapi/... -run DisableToolsOnCLIPersonas -v`
Expected: FAIL — `disableToolsOnCLIPersonas` undefined.

- [ ] **Step 12: Implement `disableToolsOnCLIPersonas` and wire it into `NewAPI`**

In `api.go`, add the function right after `disableUnrenderablePersonas` (same file), mirroring its exact structure (`kept`/`issues` slices, `sort.Slice` at the end):

```go
func disableToolsOnCLIPersonas(reg persona.Registry, models provider.Registry) persona.Registry {
	kept := make([]persona.Persona, 0, len(reg.Personas))
	issues := append([]persona.Issue(nil), reg.Issues...)
	for _, p := range reg.Personas {
		m, ok := models.ByID(p.Model)
		if !ok || len(p.Tools) == 0 || (m.Provider != "claude_code" && m.Provider != "codex") {
			kept = append(kept, p)
			continue
		}
		issues = append(issues, persona.Issue{
			File:   p.ID + ".md",
			Reason: "tools: is not allowed for provider " + m.Provider + " personas",
		})
	}
	sort.Slice(issues, func(i, j int) bool { return issues[i].File < issues[j].File })
	return persona.Registry{Personas: kept, Issues: issues}
}
```

In `NewAPI`, right after the existing `a.personas = disableUnrenderablePersonas(a.personas, reg)` line, add:
```go
a.personas = disableToolsOnCLIPersonas(a.personas, reg)
```

- [ ] **Step 13: Run tests to verify they pass**

Run: `go test ./internal/appapi/... -v`
Expected: PASS.

- [ ] **Step 14: Commit**

```bash
git add internal/provider/factory.go internal/provider/factory_test.go internal/appapi/validate.go internal/appapi/api.go internal/appapi/api_test.go internal/eval/quality_test.go
git commit -m "feat(provider,appapi): wire claude_code/codex into factory, startup checks, tools: hard-error"
```

---

### Task 5: Store schema — workspace path, CLI sessions, self-executed flag

**Files:**
- Modify: `internal/store/schema.go`
- Modify: `internal/store/migrate.go`
- Modify: `internal/store/conversations.go` (`Conversation` struct, new methods)
- Create: `internal/store/cli_sessions.go`
- Create: `internal/store/cli_sessions_test.go`
- Modify: `internal/store/conversations_test.go`
- Modify: `internal/store/events.go` (`ConversationEvent`, `AppendAssistantToolCall`, `AppendToolResult`)
- Modify: `internal/store/events_test.go`, `internal/store/orphan_test.go`
- Modify: `internal/store/replay.go` (SELECT + scan)
- Modify: `internal/chat/canonical_events_test.go` (call-site signature updates only)

**Interfaces:**
- Produces: `store.Conversation.WorkspacePath string`, `(*Store).SetConversationWorkspace(id, path string) error`, `(*Store).GetCLISession(convID, personaID string) (string, bool, error)`, `(*Store).SetCLISession(convID, personaID, sessionID string) error` (satisfies `provider.CLISessionStore` structurally), `ConversationEvent.SelfExecuted bool`, new trailing `selfExecuted bool` parameter on `AppendAssistantToolCall` and `AppendToolResult` — consumed by Tasks 6, 7.

- [ ] **Step 1: Write the failing workspace-path tests**

Add to `conversations_test.go`:

```go
func TestSetConversationWorkspacePersists(t *testing.T) {
	st := openTestStore(t)
	c, _ := st.CreateConversation("c")
	if err := st.SetConversationWorkspace(c.ID, "/tmp/myrepo"); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListConversations()
	if err != nil {
		t.Fatal(err)
	}
	if got[0].WorkspacePath != "/tmp/myrepo" {
		t.Errorf("WorkspacePath = %q, want /tmp/myrepo", got[0].WorkspacePath)
	}
}

func TestConversationWorkspacePathDefaultsEmpty(t *testing.T) {
	st := openTestStore(t)
	c, _ := st.CreateConversation("c")
	got, _ := st.ListConversations()
	if got[0].ID == c.ID && got[0].WorkspacePath != "" {
		t.Errorf("WorkspacePath = %q, want empty for a fresh conversation", got[0].WorkspacePath)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/store/... -run Workspace -v`
Expected: FAIL — `SetConversationWorkspace` undefined / `WorkspacePath` field undefined.

- [ ] **Step 3: Add `workspace_path` to schema and migration**

In `schema.go`'s `conversations` table definition, add a column: `workspace_path TEXT,` (after `pinned_persona TEXT,`).

In `migrate.go`, add after the existing `pinned_persona` migration block:
```go
has, err = columnExists(db, "conversations", "workspace_path")
if err != nil {
	return err
}
if !has {
	if _, err := db.Exec(`ALTER TABLE conversations ADD COLUMN workspace_path TEXT`); err != nil {
		return err
	}
}
```

- [ ] **Step 4: Add `WorkspacePath` to the `Conversation` struct and wire it through**

In `conversations.go`: add `WorkspacePath string \`json:"workspacePath"\`` to the `Conversation` struct. Update `ListConversations`'s `SELECT`/`Scan` to include `COALESCE(workspace_path,'')` / `&c.WorkspacePath`. Add:
```go
func (s *Store) SetConversationWorkspace(id, path string) error {
	_, err := s.db.Exec(`UPDATE conversations SET workspace_path=? WHERE id=?`, nullIfEmpty(path), id)
	return err
}
```

- [ ] **Step 5: Run tests to verify they pass**

Run: `go test ./internal/store/... -v`
Expected: PASS.

- [ ] **Step 6: Write the failing CLI-session tests**

Create `cli_sessions_test.go`:

```go
package store

import "testing"

func TestCLISessionRoundTrip(t *testing.T) {
	st := openTestStore(t)
	c, _ := st.CreateConversation("c")
	if _, ok, err := st.GetCLISession(c.ID, "coder"); err != nil || ok {
		t.Fatalf("expected no session yet, got ok=%v err=%v", ok, err)
	}
	if err := st.SetCLISession(c.ID, "coder", "sess-1"); err != nil {
		t.Fatal(err)
	}
	id, ok, err := st.GetCLISession(c.ID, "coder")
	if err != nil || !ok || id != "sess-1" {
		t.Fatalf("GetCLISession = %q, %v, %v", id, ok, err)
	}
}

func TestSetCLISessionOverwrites(t *testing.T) {
	st := openTestStore(t)
	c, _ := st.CreateConversation("c")
	_ = st.SetCLISession(c.ID, "coder", "sess-1")
	_ = st.SetCLISession(c.ID, "coder", "sess-2")
	id, _, _ := st.GetCLISession(c.ID, "coder")
	if id != "sess-2" {
		t.Errorf("id = %q, want sess-2 (overwritten)", id)
	}
}

func TestCLISessionScopedPerPersona(t *testing.T) {
	st := openTestStore(t)
	c, _ := st.CreateConversation("c")
	_ = st.SetCLISession(c.ID, "coder", "sess-coder")
	_ = st.SetCLISession(c.ID, "reviewer", "sess-reviewer")
	id, _, _ := st.GetCLISession(c.ID, "coder")
	if id != "sess-coder" {
		t.Errorf("coder session = %q, want sess-coder", id)
	}
}
```

- [ ] **Step 7: Run tests to verify they fail**

Run: `go test ./internal/store/... -run CLISession -v`
Expected: FAIL — `GetCLISession`/`SetCLISession` undefined.

- [ ] **Step 8: Add the `cli_sessions` table and implement the methods**

In `schema.go`, add after the `conversation_library_items` table:
```sql
CREATE TABLE IF NOT EXISTS cli_sessions (
  conversation_id TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
  persona_id TEXT NOT NULL,
  session_id TEXT NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (conversation_id, persona_id)
);
```

Create `cli_sessions.go`:
```go
package store

import "time"

// GetCLISession and SetCLISession satisfy provider.CLISessionStore
// structurally (internal/provider does not import this package).

func (s *Store) GetCLISession(convID, personaID string) (string, bool, error) {
	var id string
	err := s.db.QueryRow(
		`SELECT session_id FROM cli_sessions WHERE conversation_id=? AND persona_id=?`,
		convID, personaID).Scan(&id)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

func (s *Store) SetCLISession(convID, personaID, sessionID string) error {
	_, err := s.db.Exec(
		`INSERT INTO cli_sessions(conversation_id, persona_id, session_id, updated_at)
         VALUES(?,?,?,?)
         ON CONFLICT(conversation_id, persona_id)
         DO UPDATE SET session_id=excluded.session_id, updated_at=excluded.updated_at`,
		convID, personaID, sessionID, time.Now().Unix())
	return err
}
```
Add `"database/sql"` to the imports (needed for `sql.ErrNoRows`).

- [ ] **Step 9: Run tests to verify they pass**

Run: `go test ./internal/store/... -v`
Expected: PASS. New table is picked up automatically by `schemaSQL` on a fresh test DB — no migration entry needed (mirrors how `conversation_textbooks` was added).

- [ ] **Step 10: Write the failing `self_executed` persistence test**

Add to `events_test.go`:
```go
func TestAppendAssistantToolCallAndResultPersistSelfExecuted(t *testing.T) {
	st := openTestStore(t)
	conv, _ := st.CreateConversation("c")
	user, _ := st.AppendUserMessage(conv.ID, "q")
	runID := "r1"
	_ = st.CreateRun(conv.ID, user.TurnID, runID, "claude_code", "m", "auto_grounded_default", "")
	call, err := st.AppendAssistantToolCall(conv.ID, user.TurnID, runID, "call_1",
		"edit_file", json.RawMessage(`{"path":"x.go"}`), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !call.SelfExecuted {
		t.Error("SelfExecuted = false on the tool-call event, want true")
	}
	res, err := st.AppendToolResult(conv.ID, user.TurnID, runID, "call_1",
		"edit_file", "ok", nil, false, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.SelfExecuted {
		t.Error("SelfExecuted = false on the tool-result event, want true")
	}
}
```

- [ ] **Step 11: Run test to verify it fails**

Run: `go test ./internal/store/... -run SelfExecuted -v`
Expected: FAIL — compile error, too many/too few arguments to `AppendAssistantToolCall`/`AppendToolResult`.

- [ ] **Step 12: Add `self_executed` to schema, struct, and both append functions**

In `schema.go`'s `conversation_events` table, add `self_executed INTEGER NOT NULL DEFAULT 0,` (after `is_error`).

In `events.go`:
- Add `SelfExecuted bool \`json:"selfExecuted,omitempty"\`` to `ConversationEvent` (after `IsError`).
- `AppendAssistantToolCall` gains a trailing `selfExecuted bool` parameter; sets `ev.SelfExecuted`, and the `INSERT` statement gains `self_executed` as a column with the int-converted value (mirror the existing `isErrInt` conversion pattern used in `AppendToolResult`).
- `AppendToolResult` gains a trailing `selfExecuted bool` parameter, same treatment.

- [ ] **Step 13: Update every existing call site to pass the new argument**

Pass `false` at every site except the one new test added in Step 10 (which passes `true`):
- `internal/chat/chat.go:346` (`AppendAssistantToolCall`) and `:366` (`AppendToolResult`) — Task 6 changes these to a computed `selfExec` value, so leave them as a placeholder `false` here if Task 6 hasn't run yet, or do both edits together if executing Tasks 5+6 in one sitting.
- `internal/store/orphan_test.go:13,31` — add `false`.
- `internal/chat/canonical_events_test.go:29,33,153,157` — add `false`.
- `internal/store/events_test.go:75,102,110,141,144` — add `false` (except the new Step 10 test).

- [ ] **Step 14: Update `replay.go`'s SELECT and scan**

In `eventsForRunsPlusUserMessages`'s query, add `, COALESCE(e.self_executed,0)` to the `SELECT` list (after `e.is_error`) and scan it into a new `selfExecInt int` local, then set `ev.SelfExecuted = selfExecInt != 0` alongside the existing `ev.IsError = isErrInt != 0` line.

- [ ] **Step 15: Run the full store and chat suites**

Run: `go test ./internal/store/... ./internal/chat/... -v`
Expected: PASS.

- [ ] **Step 16: Commit**

```bash
git add internal/store/schema.go internal/store/migrate.go internal/store/conversations.go internal/store/conversations_test.go internal/store/cli_sessions.go internal/store/cli_sessions_test.go internal/store/events.go internal/store/events_test.go internal/store/orphan_test.go internal/store/replay.go internal/chat/canonical_events_test.go
git commit -m "feat(store): workspace_path, cli_sessions table, self_executed event flag"
```

---

### Task 6: `internal/chat` orchestration — self-executing tool-call branch

**Files:**
- Modify: `internal/chat/chat.go` (`runLoop`'s tool-dispatch block)
- Modify: `internal/chat/chat_test.go`

**Interfaces:**
- Consumes: `provider.SelfExecutingProvider`, `provider.ToolCall.Output/.IsError` (Task 1), the `selfExecuted bool` parameter on `AppendAssistantToolCall`/`AppendToolResult` (Task 5).
- Produces: no new exported symbols — this task closes the loop Task 5 Step 13 left as a placeholder.

- [ ] **Step 1: Write the failing orchestration test**

Add to `chat_test.go`, using the existing `fakeprovider` package (`internal/eval/fakeprovider` or wherever the suite's current fake provider lives — check `chat_test.go`'s imports for the exact existing helper) extended with a self-executing variant. If the existing fake provider is a simple struct implementing just `ChatProvider`, add a second small fake in this test file:

```go
type selfExecProvider struct {
	deltas []Delta
}

func (p *selfExecProvider) Stream(ctx context.Context, req provider.ChatRequest) (<-chan provider.Delta, error) {
	ch := make(chan provider.Delta, len(p.deltas))
	for _, d := range p.deltas {
		ch <- d
	}
	close(ch)
	return ch, nil
}
func (p *selfExecProvider) SelfExecutesTools() bool { return true }

func TestRunLoopSkipsRegistryForSelfExecutingProvider(t *testing.T) {
	st := openTestStore(t) // use this file's existing store-setup helper
	conv, _ := st.CreateConversation("c")
	svc := New(st)
	prov := &selfExecProvider{deltas: []provider.Delta{
		{ToolCall: &provider.ToolCall{ID: "1", Name: "edit_file", Output: "ok", IsError: false}},
		{Done: true, StopReason: "end_turn"},
	}}
	// Registry is intentionally nil: a non-nil-but-never-called registry
	// would not prove the skip; nil proves it, since calling Execute on a
	// nil *tools.Registry panics.
	_, err := svc.Send(context.Background(), SendParams{
		ConversationID: conv.ID, UserText: "hi", Provider: prov, Registry: nil,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	events, _ := st.GetConversationDisplayEvents(conv.ID)
	var sawResult bool
	for _, e := range events {
		if e.Kind == store.EventKindToolResult {
			sawResult = true
			if e.Text != "ok" {
				t.Errorf("tool_result text = %q, want ok", e.Text)
			}
			if !e.SelfExecuted {
				t.Error("SelfExecuted = false on a self-executing provider's tool_result")
			}
		}
	}
	if !sawResult {
		t.Error("no tool_result event persisted")
	}
}
```

- [ ] **Step 2: Run test to verify it fails**

Run: `go test ./internal/chat/... -run SkipsRegistryForSelfExecutingProvider -v`
Expected: FAIL — either a nil-pointer panic calling `p.Registry.Execute`, or a compile error if `tools.ExecResult`/call shape doesn't match.

- [ ] **Step 3: Branch the tool-dispatch block in `runLoop`**

Before the `for iter := 1; iter <= maxIter; iter++` loop, compute once:
```go
selfExec := false
if se, ok := p.Provider.(provider.SelfExecutingProvider); ok {
	selfExec = se.SelfExecutesTools()
}
```

Inside the `for _, tc := range toolCalls` block, change the two `Append*` calls to pass `selfExec` as their new trailing argument, and replace the unconditional `p.Registry.Execute(...)` call with:
```go
var (
	output    string
	isErr     bool
	metadata  json.RawMessage
	latencyMs int64
)
if selfExec {
	output, isErr, metadata = tc.Output, tc.IsError, tc.Metadata
} else {
	execCtx := tools.ExecContext{
		ConversationID: p.ConversationID, TurnID: turnID, RunID: runID,
		RetrievalMode: string(p.RetrievalMode), TextbookScope: bookNamesFromResolver(ctx, p),
	}
	result, execIsErr, latency, execErr := p.Registry.Execute(ctx, execCtx, tc.Name, tc.Input)
	if execErr != nil {
		return s.handleStreamErr(ctx, p, runID, turnID, execErr), nil
	}
	output, isErr, metadata, latencyMs = result.Output, execIsErr, result.Metadata, latency.Milliseconds()
}
```
Then the existing call becomes:
```go
ev, err := s.st.AppendToolResult(p.ConversationID, turnID, runID,
	tc.ID, tc.Name, output, metadata, isErr, latencyMs, selfExec)
```
(`output`, `metadata`, `isErr`, `latencyMs` replace what was previously read straight off `result`/`execIsErr`/`latency`; `selfExec` is the new trailing argument Task 5 added.) Keep the existing `totalToolCalls++` and `emit(p.Sink, SinkToolResult, ...)` lines, sourcing `errCode` from `metadata` exactly as today.

A self-executing `ToolCall` delta with a non-empty `tc.Output` always represents a *result* pairing (per Task 2's two-delta-per-call design); one with an empty `Output` and non-empty `Input` represents the *call* alone, still awaiting its paired result delta. Both get appended as `assistant_tool_call` when first seen (the existing code already does this unconditionally per `toolCalls` entry) — the distinction that matters here is only `selfExec`'s branch on how the *result* is sourced, not a change to when the call itself is recorded.

- [ ] **Step 4: Run test to verify it passes**

Run: `go test ./internal/chat/... -v`
Expected: PASS, full package (confirms the branch didn't regress the normal registry-dispatch path).

- [ ] **Step 5: Commit**

```bash
git add internal/chat/chat.go internal/chat/chat_test.go
git commit -m "feat(chat): skip tool-registry dispatch for self-executing CLI providers"
```

---

### Task 7: `appapi` wiring — workspace pick, session store, `CLIOptions` threading

**Files:**
- Modify: `internal/appapi/api.go` (`SendMessage`, new `PickWorkspaceDirectory` method)
- Modify: `internal/appapi/api_test.go`
- Modify: `frontend/wailsjs/go/models.ts`, `frontend/wailsjs/go/appapi/API.d.ts`, `frontend/wailsjs/go/appapi/API.js` (generated)

**Interfaces:**
- Consumes: `store.Conversation.WorkspacePath`, `(*Store).GetCLISession`/`SetCLISession` (Task 5), `provider.New`'s 4th `CLIOptions` argument (Task 4).
- Produces: `(a *API) PickWorkspaceDirectory(convID string) (string, error)`, `cliOptionsFor(convID string, conv store.Conversation, p persona.Persona, sessions provider.CLISessionStore) provider.CLIOptions` — consumed by Task 8.

**Safety note:** Task 7's tests must never exercise the real `claude`/`codex` subprocess path through `SendMessage` — unlike `TestSendMessageRemapsLocalUnreachable` (which safely fails against an unreachable TCP port), a *successful* `provider.New` call for a `claude_code`/`codex` persona leads straight to `exec.Command("claude", ...)`. If `claude` happens to be installed and authenticated in whatever environment runs `go test` (plausible in an Anthropic-adjacent dev setup), that would spawn a real subprocess, possibly a real billed API call, mid-test-suite. Step 1 below tests the *wiring* via a pure extracted function instead of integration-testing through `SendMessage` end-to-end for the success case; only the deterministic failure case (no workspace set, which short-circuits inside `provider.New` before any subprocess is touched) goes through `SendMessage` directly.

- [ ] **Step 1: Write the failing tests**

Add to `api_test.go`:

```go
func TestCLIOptionsForUsesConversationWorkspaceAndIDs(t *testing.T) {
	conv := store.Conversation{ID: "conv1", WorkspacePath: "/repo"}
	p := persona.Persona{ID: "coder", Model: "cc"}
	opts := cliOptionsFor(conv.ID, conv, p, nil)
	if opts.WorkspaceDir != "/repo" {
		t.Errorf("WorkspaceDir = %q, want /repo", opts.WorkspaceDir)
	}
	if opts.ConversationID != "conv1" || opts.PersonaID != "coder" {
		t.Errorf("opts = %+v, want ConversationID=conv1 PersonaID=coder", opts)
	}
}
```

Add to `api_compat_test.go` (same file as `TestSendMessageRemapsLocalUnreachable`, same construction pattern — conversation created, persona file written pinning a `claude_code` model, **no `SetConversationWorkspace` call**):

```go
func TestSendMessageErrorsWhenCLIPersonaHasNoWorkspace(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "app.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	conv, err := st.CreateConversation("")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	reg := provider.Registry{Models: []provider.ModelInfo{{
		Display: "Claude Code", ID: "cc", Provider: "claude_code",
	}}}
	pdir := filepath.Join(dir, "personas")
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatalf("mkdir personas: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "coder.md"),
		[]byte("---\nname: Coder\nmodel: cc\n---\nCoder assistant.\n"), 0o644); err != nil {
		t.Fatalf("write persona: %v", err)
	}
	cfg := config.Config{
		AppDBPath: filepath.Join(dir, "app.db"), LibraryDir: filepath.Join(dir, "library"),
		PersonaDir: pdir, ModelsConfig: filepath.Join(dir, "m.yaml"),
	}
	api := NewAPI(cfg, st, reg, nil)
	api.Startup(context.Background())

	err = api.SendMessage(conv.ID, "hi", "coder")
	ae, ok := err.(provider.AppError)
	if !ok || ae.Code != "config" || !strings.Contains(ae.UserMessage, "No workspace directory set") {
		t.Errorf("err = %v, want a config AppError mentioning the missing workspace", err)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/appapi/... -run 'CLIOptionsFor|CLIPersonaHasNoWorkspace' -v`
Expected: FAIL — `cliOptionsFor` undefined; `SendMessage` still passes a zero `CLIOptions{}` (Task 4 Step 4's placeholder) so the error's `UserMessage` already matches today, but the test should fail to compile until `cliOptionsFor` exists, confirming both are exercised.

- [ ] **Step 3: Add `GetConversation` and `cliOptionsFor`; wire both into `SendMessage`**

Add to `conversations.go` (no existing single-conversation getter was found — confirmed by reading the file during planning):
```go
func (s *Store) GetConversation(id string) (Conversation, error) {
	var c Conversation
	err := s.db.QueryRow(
		`SELECT id,title,created_at,updated_at,COALESCE(pinned_model,''),COALESCE(pinned_persona,''),COALESCE(workspace_path,'')
           FROM conversations WHERE id=?`, id).
		Scan(&c.ID, &c.Title, &c.CreatedAt, &c.UpdatedAt, &c.PinnedModel, &c.PinnedPersona, &c.WorkspacePath)
	return c, err
}
```

Add to `api.go`:
```go
// cliOptionsFor builds the CLIOptions a claude_code/codex provider needs
// from the conversation and persona being sent to. Pure and side-effect
// free, so the wiring from stored conversation state to provider.New's
// argument is unit-testable without spawning a subprocess.
func cliOptionsFor(convID string, conv store.Conversation, p persona.Persona, sessions provider.CLISessionStore) provider.CLIOptions {
	return provider.CLIOptions{
		WorkspaceDir:   conv.WorkspacePath,
		Sessions:       sessions,
		ConversationID: convID,
		PersonaID:      p.ID,
	}
}
```

In `SendMessage`, before the existing `provider.New(...)` call, add:
```go
conv, err := a.st.GetConversation(convID)
if err != nil {
	return provider.NormalizeError(err)
}
```
Then change the `provider.New` call to pass a 4th argument: `cliOptionsFor(convID, conv, p, a.st)` (in place of Task 4 Step 4's zero-value placeholder).

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/appapi/... -v`
Expected: PASS.

- [ ] **Step 5: Add `PickWorkspaceDirectory`**

```go
func (a *API) PickWorkspaceDirectory(convID string) (string, error) {
	path, err := wruntime.OpenDirectoryDialog(a.ctx, wruntime.OpenDialogOptions{
		Title: "Choose a workspace folder",
	})
	if err != nil {
		return "", provider.NormalizeError(err)
	}
	if path == "" {
		return "", nil // user cancelled the dialog
	}
	if err := a.st.SetConversationWorkspace(convID, path); err != nil {
		return "", provider.NormalizeError(err)
	}
	return path, nil
}
```
Confirm `wruntime.OpenDirectoryDialog`'s exact signature against the Wails v2 version pinned in `go.mod` (`go doc github.com/wailsapp/wails/v2/pkg/runtime.OpenDirectoryDialog`) before finalizing — adjust the options struct fields if this Wails version's API differs from the above.

- [ ] **Step 6: Regenerate Wails bindings**

Run: `wails generate module`
Run: `git diff frontend/wailsjs/go/appapi/API.d.ts frontend/wailsjs/go/appapi/API.js frontend/wailsjs/go/models.ts`
Expected: `PickWorkspaceDirectory` appears in the API bindings; `persona.Persona`'s generated class is unchanged by this task (that was Plan 1 Task 2); `store.Conversation`'s generated class (if `Conversation` is exposed as a Wails model — check whether it already is, since `ListConversations` returns `[]store.Conversation` directly) gains `workspacePath`.

- [ ] **Step 7: Run the full backend suite**

Run: `go build ./... && go test ./...`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/appapi/api.go internal/appapi/api_test.go internal/store/conversations.go frontend/wailsjs
git commit -m "feat(appapi): thread workspace/session into provider.New; add PickWorkspaceDirectory"
```

---

### Task 8: Frontend — workspace prompt, gated send

**Files:**
- Modify: `frontend/index.html` (workspace-prompt banner)
- Modify: `frontend/src/main.ts`
- Modify: `frontend/src/style.css`

**Interfaces:**
- Consumes: `App.PickWorkspaceDirectory(convID)` (Task 7), `cachedModels[].provider` (already present in the `Models()` binding's JSON, just not yet read by the frontend's local type), `Conversation.workspacePath` (Task 7), the avatar rail's click handler from `2026-11-24-persona-avatars.md` Task 4 (or `personaSel`'s `onchange`, if Plan 1 hasn't merged yet — adapt this task's Step 3 to whichever exists at implementation time).

- [ ] **Step 1: Extend local types to carry `provider` and `workspacePath`**

In `main.ts`, change the `cachedModels` type annotation (currently `{ id, display?, maxContext? }`) to add `provider: string`. Add a module-level `let activeConvWorkspacePath = ''`.

- [ ] **Step 2: Add the workspace-prompt banner to `index.html`**

Inside `#composer`, before `#toolbar`:
```html
<div id="workspacePrompt" class="hidden">
  This assistant edits files and runs commands in a workspace folder.
  <button id="chooseWorkspaceBtn">Choose folder…</button>
</div>
```

- [ ] **Step 3: Add `isCLIProvider` and `updateWorkspacePrompt` to `main.ts`**

```typescript
const workspacePrompt = $('workspacePrompt') as HTMLDivElement
const chooseWorkspaceBtn = $('chooseWorkspaceBtn') as HTMLButtonElement

function isCLIProvider(modelID: string): boolean {
  const m = cachedModels.find(x => x.id === modelID)
  return m?.provider === 'claude_code' || m?.provider === 'codex'
}

function updateWorkspacePrompt() {
  const persona = personaById(pinnedPersonaId)
  const needsWorkspace = !!persona && isCLIProvider(persona.model) && !activeConvWorkspacePath
  workspacePrompt.classList.toggle('hidden', !needsWorkspace)
  sendBtn.disabled = needsWorkspace
}

chooseWorkspaceBtn.onclick = async () => {
  if (!activeConv) return
  const path = await App.PickWorkspaceDirectory(activeConv)
  if (path) activeConvWorkspacePath = path
  updateWorkspacePrompt()
}
```
(`personaById` and `pinnedPersonaId` are from the avatar-rail plan's Task 4; if that plan hasn't merged, substitute `personaSel.value` and drop the `personaById` lookup in favor of `cachedPersonas.find(p => p.id === personaSel.value)`.)

- [ ] **Step 4: Call `updateWorkspacePrompt` at the right moments**

- In `openConversation`'s existing block that reads `c.pinnedPersona` (main.ts:495-499, or the avatar-rail plan's Task 4 Step 4 rewrite of it), add `activeConvWorkspacePath = c.workspacePath || ''` and call `updateWorkspacePrompt()` at the end of that block.
- In the persona-pin handler (the avatar rail's click listener from Plan 1 Task 4 Step 3, or `personaSel`'s existing `onchange`/the `send()` function's read of the picker value if the rail doesn't exist yet), call `updateWorkspacePrompt()` immediately after the pin takes effect.

- [ ] **Step 5: Style the banner in `style.css`**

```css
#workspacePrompt { display: flex; align-items: center; gap: 8px; padding: 6px 10px;
  background: #241f12; border: 1px solid #4a3c1a; border-radius: 6px; font-size: 12px;
  color: #d8c892; margin-bottom: 6px; }
#workspacePrompt.hidden { display: none; }
```

- [ ] **Step 6: Type-check and build**

Run: `cd frontend && npx tsc --noEmit && npm run build`
Expected: PASS.

- [ ] **Step 7: Manual verification**

Run: `wails dev` with a `claude_code`-provider model added to `models.yaml` and a persona pinned to it (requires the `claude` CLI installed and authenticated to fully exercise sending — see Task 9's caveat). Confirm: pinning that persona for the first time shows the workspace banner and disables Send; clicking "Choose folder…" opens a native folder picker; after picking, the banner hides and Send re-enables; reopening the conversation later remembers the workspace (banner stays hidden). Confirm pinning a normal API-model persona never shows the banner.

- [ ] **Step 8: Commit**

```bash
git add frontend/index.html frontend/src/main.ts frontend/src/style.css
git commit -m "feat(ui): workspace prompt gates sending to a CLI-agent persona"
```

---

### Task 9: Example config, smoke checklist, and final verification

**Files:**
- Modify: `models.example.yaml`
- Modify: `docs/SMOKE.md`
- Modify: `README.md` (brief mention, matching the existing persona/model documentation style)

**Interfaces:**
- Consumes: everything above. No new interfaces produced.

- [ ] **Step 1: Add example entries to `models.example.yaml`**

```yaml
  - display: Claude Code (Opus)
    id: claude-opus-4-7
    provider: claude_code
  - display: Codex (GPT-5.4)
    id: gpt-5.4-2026-03-05
    provider: codex
```
Add a comment block above these (matching the file's existing per-section comment style) noting: no API key needed, the CLI must be installed and logged in separately, and permissions run fully unrestricted.

- [ ] **Step 2: Add a README subsection**

Near the existing `### Personas` / `### \`models.yaml\`` sections, add a short subsection documenting: `provider: claude_code` / `codex`, the workspace-per-conversation picker, native session resume, the `tools:` hard-error, and the unrestricted-permissions callout — in the README's existing terse documentation voice, not a restatement of the whole design doc.

- [ ] **Step 3: Add a smoke section to `docs/SMOKE.md`**

Append after whatever the last section is at the time this task runs (check the current tail — Plan 1 Task 5 may have already appended a "Persona avatars" section):
```markdown
## CLI-agent personas

Prereq: `claude` and/or `codex` CLI installed and logged in; a `claude_code`/`codex` model entry in `models.yaml`; a persona pinned to it.

N. [ ] Pinning a CLI-agent persona for the first time shows the workspace prompt and disables Send until a folder is chosen.
N+1. [ ] After choosing a workspace, sending a message that asks the assistant to create a file actually creates it in the chosen folder.
N+2. [ ] The file-creation tool call renders in the chat thread using the same tool-call bubble style as `safe_math`/`search_textbook`.
N+3. [ ] A follow-up message in the same conversation references the first file without re-explaining it — confirms native session resume, not transcript replay.
N+4. [ ] Closing and reopening the conversation keeps the workspace path (no re-prompt) and the persona can still be used.
N+5. [ ] A persona file with both `tools:` and a `claude_code`/`codex` model is disabled and named in the startup banner.
N+6. [ ] Renaming the `claude` binary so it's not on PATH produces a startup-banner issue naming it; renaming it back and relaunching clears the issue.
```
(Replace `N` with the next free number in the file.)

- [ ] **Step 4: Run the full backend suite one more time**

Run: `go test ./...`
Expected: PASS, all packages.

- [ ] **Step 5: Run the new smoke items**

Follow the new `docs/SMOKE.md` section with real `claude`/`codex` CLIs installed and authenticated. This is the one part of this feature that cannot be verified any other way — the unit tests in Tasks 2/3 only prove the NDJSON-parsing contract against canned input, not that the real CLIs' current output still matches it. Note any drift discovered here back into Task 2/3 Step 1's probe notes for future maintainers.

- [ ] **Step 6: Commit**

```bash
git add models.example.yaml docs/SMOKE.md README.md
git commit -m "docs: claude_code/codex example config and smoke checklist"
```
