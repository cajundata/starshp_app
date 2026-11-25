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
// when ctx is cancelled. dir specifies the working directory for the subprocess;
// leave empty to inherit the parent's cwd.
type cliRunner interface {
	Run(ctx context.Context, args []string, stdin string, dir string) (<-chan string, error)
}

// execRunner is the real cliRunner, spawning the named binary.
type execRunner struct{ bin string }

func (r execRunner) Run(ctx context.Context, args []string, stdin string, dir string) (<-chan string, error) {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if dir != "" {
		cmd.Dir = dir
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

func (p *claudeCodeProvider) Stream(ctx context.Context, req ChatRequest) (<-chan Delta, error) {
	prompt := newestUserMessage(req.Events)
	args := []string{"--output-format", "stream-json", "--verbose",
		"--dangerously-skip-permissions", "--model", p.modelID}
	if id, ok, _ := p.opts.Sessions.GetCLISession(p.opts.ConversationID, p.opts.PersonaID); ok && id != "" {
		args = append(args, "--resume", id)
	}
	args = append(args, "-p", prompt)
	lines, err := p.runner.Run(ctx, args, "", p.opts.WorkspaceDir)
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
				out <- Delta{Err: fmt.Errorf("claude_code: malformed stream-json line %q: %w", raw, err)}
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
