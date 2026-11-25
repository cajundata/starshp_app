package provider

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
	Type      string `json:"type"`    // "system" | "assistant" | "user" | "result"
	Subtype   string `json:"subtype"` // init | success | error_*
	SessionID string `json:"session_id"`
	Result    string `json:"result"`
	Message   struct {
		Content []struct {
			Type        string          `json:"type"` // "text" | "tool_use" | "tool_result"
			Text        string          `json:"text"`
			ID          string          `json:"id"`
			Name        string          `json:"name"`
			Input       json.RawMessage `json:"input"`
			ToolUseID   string          `json:"tool_use_id"`
			ContentText string          `json:"content"` // tool_result's own text body
			IsError     bool            `json:"is_error"`
		} `json:"content"`
	} `json:"message"`
}

func (p *codexProvider) Stream(ctx context.Context, req ChatRequest) (<-chan Delta, error) {
	prompt := newestUserMessage(req.Events)
	args := []string{"exec", "--json", "--model", p.modelID, "--sandbox", "danger-full-access"}
	if id, ok, _ := p.opts.Sessions.GetCLISession(p.opts.ConversationID, p.opts.PersonaID); ok && id != "" {
		args = append(args, "--resume", id)
	}
	args = append(args, prompt)
	lines, err := p.runner.Run(ctx, args, "", p.opts.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	out := make(chan Delta)
	go func() {
		defer close(out)
		pending := map[string]string{} // tool_use id -> name, for pairing a later tool_result line
		for raw := range lines {
			var l codexLine
			if err := json.Unmarshal([]byte(raw), &l); err != nil {
				out <- Delta{Err: fmt.Errorf("codex: malformed stream-json line %q: %w", raw, err)}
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
