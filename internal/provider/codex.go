package provider

// =============================================================================
// UNVERIFIED ADAPTER — READ BEFORE RELYING ON THIS FILE.
//
// Nothing in this adapter has been checked against a real installed `codex`
// CLI. Both halves of the contract are guesses:
//
//   - The command line (`codex exec --json --model <id> --sandbox
//     danger-full-access --skip-git-repo-check [--resume <id>] <prompt>`) —
//     `--skip-git-repo-check` is CONFIRMED against a real codex binary
//     (without it, codex refuses to run non-interactively outside a
//     trusted git repo: "Not inside a trusted directory and
//     --skip-git-repo-check was not specified"). `--model`'s flag name is
//     also CONFIRMED; its accepted values are account/plan-specific — see
//     models.example.yaml's CLI-agent comment block for the confirmed
//     "gpt-6.2-astra" value and where to find your own catalog if it
//     differs. --resume's exact form and whether `exec` even takes a bare
//     prompt argument are still unverified.
//   - The NDJSON wire shape (codexLine) — mirrored from Claude Code's
//     stream-json as the documented fallback for "assistant"/"user"/
//     "result" lines, not observed from codex. The "error" line shape IS
//     confirmed (see decodeCodexErrorMessage) — a rejected --model value
//     surfaces exactly this way.
//
// A live probe was deliberately skipped (a security-conscious decision made
// while planning this feature), and guessing replacement flags or shapes
// would only trade one unverified guess for another. Expect this adapter to
// need adjustment — a wrong flag surfaces as a non-zero exit whose stderr is
// now reported to the operator verbatim (see cliTerminalErr), which is the
// intended failure mode until someone smoke-tests it against a real binary.
//
// The claude_code adapter in claudecode.go has had its flags and wire shape
// probed, but has likewise not been exercised end-to-end against a real CLI.
// =============================================================================

import (
	"context"
	"encoding/json"
	"fmt"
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

// codexLine is the subset of Codex's `exec --json` NDJSON shape this
// adapter reads. Task 3 Step 1's live probe was skipped per operator
// instruction; this mirrors claudeCodeLine's shape as the documented
// fallback (unverified against a real codex binary).
type codexLine struct {
	Type      string `json:"type"`    // "system" | "assistant" | "user" | "result" | "error"
	Subtype   string `json:"subtype"` // init | success | error_*
	SessionID string `json:"session_id"`
	Result    string `json:"result"`
	// Message's shape depends on Type: assistant/user carry an object
	// ({"content":...}, decoded in Stream via decodeCLIContentBlocks); a
	// top-level "error" line carries a plain JSON-encoded string instead —
	// CONFIRMED against a real codex binary rejecting an unsupported
	// --model value, which arrived as {"type":"error","message":"<string>"}.
	// Raw here so Stream can decode either shape rather than assuming one.
	Message json.RawMessage `json:"message"`
}

// codexMessageContent is the object shape of an assistant/user line's
// "message" field.
type codexMessageContent struct {
	Content json.RawMessage `json:"content"`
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
	args := []string{"exec", "--json", "--model", p.modelID, "--sandbox", "danger-full-access",
		"--skip-git-repo-check"}
	if id, ok, _ := p.opts.Sessions.GetCLISession(p.opts.ConversationID, p.opts.PersonaID); ok && id != "" {
		args = append(args, "--resume", id)
	}
	args = append(args, prompt)
	lines, done, err := p.runner.Run(ctx, args, "", p.opts.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	out := make(chan Delta)
	go func() {
		defer close(out)
		pending := map[string]string{} // tool_use id -> name, for pairing a later tool_result line
		sawResult := false
		for raw := range lines {
			var l codexLine
			if err := json.Unmarshal([]byte(raw), &l); err != nil {
				out <- Delta{Done: true, Err: fmt.Errorf("codex: malformed stream-json line %q: %w", raw, err)}
				// Drain remaining lines so the subprocess producer goroutine can finish
				// and cmd.Wait() runs, ensuring the subprocess is properly reaped.
				go func() {
					for range lines {
					}
				}()
				return
			}
			if l.SessionID != "" {
				_ = p.opts.Sessions.SetCLISession(p.opts.ConversationID, p.opts.PersonaID, l.SessionID)
			}
			switch l.Type {
			case "assistant":
				var msg codexMessageContent
				_ = json.Unmarshal(l.Message, &msg)
				for _, c := range decodeCLIContentBlocks(msg.Content) {
					switch c.Type {
					case "text":
						out <- Delta{Text: c.Text}
					case "tool_use":
						pending[c.ID] = c.Name
						out <- Delta{ToolCall: &ToolCall{ID: c.ID, Name: c.Name, Input: c.Input}}
					}
				}
			case "user":
				var msg codexMessageContent
				_ = json.Unmarshal(l.Message, &msg)
				for _, c := range decodeCLIContentBlocks(msg.Content) {
					if c.Type != "tool_result" {
						continue
					}
					out <- Delta{ToolCall: &ToolCall{
						ID: c.ToolUseID, Name: pending[c.ToolUseID],
						Output: decodeCLIContentText(c.Content), IsError: c.IsError,
					}}
				}
			case "error":
				out <- Delta{Done: true, Err: fmt.Errorf("codex: %s", decodeCodexErrorMessage(l.Message))}
				// Drain remaining lines so the subprocess producer goroutine can
				// finish and cmd.Wait() runs, ensuring the subprocess is reaped.
				go func() {
					for range lines {
					}
				}()
				return
			case "result":
				sawResult = true
				reason := "end_turn"
				if l.Subtype != "success" {
					reason = "error"
				}
				out <- Delta{Done: true, StopReason: reason}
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
		if !sawResult {
			out <- Delta{Done: true, Err: fmt.Errorf("codex: stream ended without a terminal result event")}
		}
	}()
	return out, nil
}
