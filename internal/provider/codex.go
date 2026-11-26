package provider

// =============================================================================
// Wire protocol CONFIRMED against a real installed codex binary (codex exec
// --json), via a manual probe run outside Starshp. It is NOT a variant of
// Claude Code's stream-json format — codex uses its own, differently-shaped
// event stream entirely:
//
//   - {"type":"thread.started","thread_id":"..."} — once, early. thread_id
//     is the session identifier --resume needs on a later turn.
//   - {"type":"turn.started"} — once, no payload of interest.
//   - {"type":"item.started","item":{"id":...,"type":"command_execution",
//     "command":"...","status":"in_progress",...}} — a shell command
//     codex is about to run. Only "command_execution" has been observed
//     at this phase; "agent_message" items were only observed already
//     complete (item.completed with no preceding item.started).
//   - {"type":"item.completed","item":{"id":...,"type":"agent_message",
//     "text":"..."}} or {"...,"type":"command_execution","command":"...",
//     "aggregated_output":"...","exit_code":0,"status":"completed"}} — a
//     finished item. agent_message carries a complete chat message (no
//     observed token-by-token streaming in non-interactive `exec` mode);
//     command_execution carries the command's full captured output and
//     exit status, paired by "id" with the item.started that opened it.
//   - {"type":"turn.completed","usage":{...}} — the turn's terminal event.
//   - {"type":"error","message":"<json-encoded api error, as a string>"} —
//     a pre-flight rejection (confirmed: an unsupported --model value
//     surfaces exactly this way, before any thread/turn starts).
//
// Item types beyond "agent_message"/"command_execution" (e.g. a direct
// file-patch item not routed through a shell command) are plausible but
// unobserved — Stream ignores any item type it doesn't recognize rather
// than failing the turn, the same degrade-don't-fail posture used
// throughout this package. Likewise "turn.failed" (by naming symmetry with
// item.started/item.completed) is handled defensively despite being
// unobserved; an unrecognized terminal shape instead falls through to the
// existing "stream ended without a terminal event" guard.
//
// --model's flag name and accepted values are CONFIRMED (see
// models.example.yaml's CLI-agent comment block — accepted model names are
// account/plan-specific; read your own catalog from
// %USERPROFILE%\.codex\models_cache.json if the example value is rejected
// for you). --skip-git-repo-check is CONFIRMED (without it, codex refuses to
// run non-interactively outside a trusted git repo). --resume as a bare flag
// on `codex exec` is CONFIRMED WRONG — a real binary rejected it outright:
// "error: unexpected argument '--resume' found". The real form, CONFIRMED
// via `codex exec resume --help` against a real binary, is the subcommand
// `codex exec resume [OPTIONS] [SESSION_ID] [PROMPT]`. Its option set omits
// --sandbox entirely (replaced there by --dangerously-bypass-approvals-and-
// sandbox) — a resumed turn reuses the original session's sandbox
// permissions rather than taking one of its own, so --sandbox is only ever
// passed on a first turn.
//
// PROMPT itself is CONFIRMED to silently truncate at the first newline when
// passed as a positional argv argument — reproduced directly against a real
// binary, both via Git Bash and native PowerShell (ruling out shell-specific
// quoting as the cause), with a multi-line prompt always returning only its
// first line to the model. The fix, also CONFIRMED against a real binary:
// pass "-" as PROMPT and send the real (untruncated) text over stdin —
// codex's own "Reading additional input from stdin..." log line exists for
// exactly this, and a piped multi-line stdin prompt executes correctly,
// persona system instructions included.
//
// One more confirmed, easily-missed detail: codex's own stderr logging
// (Rust `tracing` output, e.g. "ERROR codex_core::session::session: failed
// to load skill ...") was observed interleaved with the terminal's view of
// stdout. Stream skips any line that doesn't even look like a JSON object
// rather than failing the whole turn on it — see the '{' prefix check below.
// =============================================================================

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

type codexProvider struct {
	modelID string
	opts    CLIOptions
	runner  cliRunner
}

// NewCodex builds the codex ChatProvider. modelID is passed to the CLI's
// --model flag.
func NewCodex(modelID string, opts CLIOptions) ChatProvider {
	return newCodexWithRunner(modelID, opts, execRunner{bin: "codex"})
}

func newCodexWithRunner(modelID string, opts CLIOptions, r cliRunner) ChatProvider {
	return &codexProvider{modelID: modelID, opts: opts, runner: r}
}

func (p *codexProvider) SelfExecutesTools() bool { return true }

// codexLine is codex exec --json's real top-level event envelope. Item is
// raw because its shape depends on Type (see codexItem); Message is raw
// because it's only present — and only ever a JSON-encoded string, not an
// object — on the pre-flight "error" shape.
type codexLine struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Item     json.RawMessage `json:"item"`
	Message  json.RawMessage `json:"message"`
}

// codexItem is the "item" payload on item.started/item.completed events.
// Confirmed item types: "agent_message" (Text) and "command_execution"
// (Command/AggregatedOutput/ExitCode). ExitCode is a pointer because it is
// null while a command is still "in_progress".
type codexItem struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	Text             string `json:"text"`
	Command          string `json:"command"`
	AggregatedOutput string `json:"aggregated_output"`
	ExitCode         *int   `json:"exit_code"`
}

// decodeCodexErrorMessage extracts a human-readable message from a codex
// "error" line's Message field. The confirmed real shape double-encodes:
// the outer field is a JSON string whose content is itself a JSON object
// ({"error":{"message":"..."}}). Falls back progressively — the inner
// object's message, then the raw decoded string, then the untouched bytes —
// so an error line Starshp hasn't seen yet still surfaces as text instead
// of silently vanishing or hard-failing the turn.
func decodeCodexErrorMessage(raw json.RawMessage) string {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return string(raw)
	}
	var nested struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(text), &nested) == nil && nested.Error.Message != "" {
		return nested.Error.Message
	}
	return text
}

func (p *codexProvider) Stream(ctx context.Context, req ChatRequest) (<-chan Delta, error) {
	prompt := cliPrompt(req)
	// --skip-git-repo-check: codex refuses to run non-interactively in a
	// workspace it hasn't verified is a trusted git repo ("Not inside a
	// trusted directory and --skip-git-repo-check was not specified"),
	// confirmed against a real codex binary. There is no prompt to answer
	// non-interactively, so this stays on for every self-executing run —
	// consistent with the feature's existing fully-unrestricted design.
	// --resume is CONFIRMED invalid as a flag on `codex exec`. The real form,
	// confirmed via `codex exec resume --help` against a real binary, is the
	// subcommand `codex exec resume [OPTIONS] [SESSION_ID] [PROMPT]`.
	// Notably it has no --sandbox flag at all — a resumed turn reuses the
	// original session's sandbox permissions (set via --sandbox on the
	// first turn below) rather than taking one itself.
	//
	// PROMPT is passed as "-" and the real prompt text goes over stdin
	// instead. CONFIRMED against a real binary: codex exec's positional
	// PROMPT argument truncates silently at the first newline — a persona
	// system prompt folded into that argument never got past its own first
	// line, and the model replied asking for "the real instructions"
	// instead of running the task. codex's own "Reading additional input
	// from stdin..." log line exists for exactly this: "-" tells it to read
	// the (untruncated) prompt from stdin.
	args := []string{"exec"}
	if id, ok, _ := p.opts.Sessions.GetCLISession(p.opts.ConversationID, p.opts.PersonaID); ok && id != "" {
		args = append(args, "resume", "--json", "--model", p.modelID, "--skip-git-repo-check", id, "-")
	} else {
		args = append(args, "--json", "--model", p.modelID, "--sandbox", "danger-full-access",
			"--skip-git-repo-check", "-")
	}
	lines, done, err := p.runner.Run(ctx, args, prompt, p.opts.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	out := make(chan Delta)
	go func() {
		defer close(out)
		sawTerminal := false
		for raw := range lines {
			// codex's own stderr logging has been observed interleaved with
			// stdout in a terminal view; a line that doesn't even look like a
			// JSON object is almost certainly stray log/diagnostic text, not a
			// protocol violation worth failing the whole turn over.
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" || trimmed[0] != '{' {
				continue
			}
			var l codexLine
			if err := json.Unmarshal([]byte(trimmed), &l); err != nil {
				out <- Delta{Done: true, Err: fmt.Errorf("codex: malformed stream-json line %q: %w", raw, err)}
				// Drain remaining lines so the subprocess producer goroutine can finish
				// and cmd.Wait() runs, ensuring the subprocess is properly reaped.
				go func() {
					for range lines {
					}
				}()
				return
			}
			switch l.Type {
			case "thread.started":
				if l.ThreadID != "" {
					_ = p.opts.Sessions.SetCLISession(p.opts.ConversationID, p.opts.PersonaID, l.ThreadID)
				}
			case "item.started":
				var item codexItem
				_ = json.Unmarshal(l.Item, &item)
				if item.Type == "command_execution" {
					input, _ := json.Marshal(map[string]string{"command": item.Command})
					out <- Delta{ToolCall: &ToolCall{ID: item.ID, Name: "command_execution", Input: input}}
				}
			case "item.completed":
				var item codexItem
				_ = json.Unmarshal(l.Item, &item)
				switch item.Type {
				case "agent_message":
					out <- Delta{Text: item.Text}
				case "command_execution":
					isErr := item.ExitCode == nil || *item.ExitCode != 0
					out <- Delta{ToolCall: &ToolCall{
						ID: item.ID, Name: "command_execution",
						Output: item.AggregatedOutput, IsError: isErr,
					}}
				}
			case "turn.completed":
				sawTerminal = true
				out <- Delta{Done: true, StopReason: "end_turn"}
			case "turn.failed":
				// Unobserved — defensive only, by naming symmetry with
				// item.started/item.completed.
				sawTerminal = true
				out <- Delta{Done: true, StopReason: "error"}
			case "error":
				out <- Delta{Done: true, Err: fmt.Errorf("codex: %s", decodeCodexErrorMessage(l.Message))}
				go func() {
					for range lines {
					}
				}()
				return
			}
		}
		// stdout is drained; the runner now reports how the process actually
		// ended. A non-zero exit (not logged in, bad model, missing binary) or
		// a cancellation must become a Delta.Err — otherwise chat.runLoop sees
		// no error and no stop reason and records a successful empty turn,
		// hiding the CLI's own failure message entirely.
		if rErr := awaitCLIExit(done); rErr != nil {
			out <- Delta{Done: true, Err: fmt.Errorf("codex: %w", rErr)}
			return
		}
		if !sawTerminal {
			out <- Delta{Done: true, Err: fmt.Errorf("codex: stream ended without a terminal turn.completed event")}
		}
	}()
	return out, nil
}
