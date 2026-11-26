package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// cliRunner abstracts subprocess execution so tests inject canned output
// instead of spawning a real CLI.
//
// Run streams stdout lines on lines (closed when stdout reaches EOF) and must
// terminate the process when ctx is cancelled. done delivers exactly one
// terminal value after lines is closed and the process has been reaped:
//
//	nil        — the process exited 0
//	ctx.Err()  — ctx was cancelled before the process finished
//	non-nil    — the process failed; the error wraps the exit status and a
//	             tail of whatever the process wrote to stderr
//
// done is buffered, so a caller that abandons the stream early (a malformed
// line) never deadlocks the producer. dir specifies the working directory for
// the subprocess; leave empty to inherit the parent's cwd.
type cliRunner interface {
	Run(ctx context.Context, args []string, stdin string, dir string) (lines <-chan string, done <-chan error, err error)
}

// cliStderrTailBytes caps how much stderr is retained for an error message.
// This is for a human-readable failure reason (e.g. "not logged in", "unknown
// model"), not forensics, so the last few KB is plenty.
const cliStderrTailBytes = 4096

// tailBuffer is an io.Writer retaining only the last max bytes written.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if t.max > 0 && len(p) > t.max {
		p = p[len(p)-t.max:]
	}
	t.buf = append(t.buf, p...)
	if t.max > 0 && len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return n, nil
}

func (t *tailBuffer) String() string { return string(t.buf) }

// execRunner is the real cliRunner, spawning the named binary.
type execRunner struct{ bin string }

func (r execRunner) Run(ctx context.Context, args []string, stdin string, dir string) (<-chan string, <-chan error, error) {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if dir != "" {
		cmd.Dir = dir
	}
	// Cancellation must take out the whole process tree, not just the tracked
	// PID: claude/codex are launcher shims (typically around a Node runtime),
	// so killing the shim alone can orphan the real worker, which would keep
	// running with unrestricted permissions after Starshp has reported the run
	// stopped. cmd.Cancel replaces exec.CommandContext's single-PID kill.
	configureProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessTree(cmd) }
	// Bound how long Wait blocks on pipes a descendant may still hold open
	// after the kill, so a cancelled run can never hang the turn forever.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	tail := &tailBuffer{max: cliStderrTailBytes}
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(tail, errPipe)
	}()
	lines := make(chan string)
	done := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			lines <- sc.Text()
		}
		scanErr := sc.Err()
		close(lines)
		<-stderrDone
		waitErr := cmd.Wait()
		done <- cliTerminalErr(ctx, r.bin, waitErr, scanErr, tail.String())
		close(done)
	}()
	return lines, done, nil
}

// cliTerminalErr decides the single terminal value a cliRunner reports on
// done. Cancellation wins over the exit status: killing the child makes it
// exit non-zero, but the operator pressing Stop is a cancellation, and
// chat.handleStreamErr discriminates on errors.Is(err, context.Canceled).
func cliTerminalErr(ctx context.Context, bin string, waitErr, scanErr error, stderrTail string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if waitErr != nil {
		if s := strings.TrimSpace(stderrTail); s != "" {
			return fmt.Errorf("%s: %w: %s", bin, waitErr, s)
		}
		return fmt.Errorf("%s: %w (no stderr output)", bin, waitErr)
	}
	if scanErr != nil {
		return fmt.Errorf("%s: reading output: %w", bin, scanErr)
	}
	return nil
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
		// Content is raw because the CLIs render it either as an array of
		// content blocks or, in some cases, as a bare string. Decoded via
		// decodeCLIContentBlocks — see cliContentBlock.
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// cliContentBlock is one element of a CLI line's message.content array,
// shared by the claude_code and codex adapters (their NDJSON shapes are
// siblings).
//
// Content (a tool_result's own body) is raw rather than a string: the real
// streams render it either as a plain string or as an array of content
// blocks, and modeling it as a string made benign polymorphism a fatal turn
// failure — after the CLI had already edited files on disk. Decode it with
// decodeCLIContentText.
type cliContentBlock struct {
	Type      string          `json:"type"` // "text" | "tool_use" | "tool_result"
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"` // tool_result's own body: string or []block
	IsError   bool            `json:"is_error"`
}

// decodeCLIContentBlocks tolerantly decodes a line's message.content. An
// array decodes directly; a bare string becomes a single text block; any
// other shape yields no blocks. Nothing here errors: a shape this adapter
// does not recognize must not abort a turn whose side effects already landed.
func decodeCLIContentBlocks(raw json.RawMessage) []cliContentBlock {
	if len(raw) == 0 {
		return nil
	}
	var blocks []cliContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		return blocks
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if s == "" {
			return nil
		}
		return []cliContentBlock{{Type: "text", Text: s}}
	}
	return nil
}

// decodeCLIContentText tolerantly decodes a tool_result's own body: a plain
// string rides verbatim, an array of content blocks joins its text parts, and
// any other shape degrades to "" rather than erroring the line.
func decodeCLIContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []cliContentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		parts := make([]string, 0, len(blocks))
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func (p *claudeCodeProvider) Stream(ctx context.Context, req ChatRequest) (<-chan Delta, error) {
	prompt := cliPrompt(req)
	// -p is passed with no value, and the prompt goes over stdin instead.
	// CONFIRMED against a real claude binary: passing a multi-line value
	// directly as -p's argv value (`-p "<multi-line prompt>"`) is silently
	// mishandled specifically when launched via Go's os/exec on Windows —
	// the same multi-line text invoked the same way from PowerShell works
	// fine, but through exec.Command the CLI starts a normal session and
	// never sees the prompt at all (it just greets the operator instead of
	// running the task). claude's own error text for a bare -p with no
	// stdin ("Input must be provided either through stdin or as a prompt
	// argument when using --print") confirms stdin is the supported
	// alternative, and a real run confirms it works end to end, including
	// a persona's multi-line system prompt.
	args := []string{"--output-format", "stream-json", "--verbose",
		"--dangerously-skip-permissions", "--model", p.modelID}
	if id, ok, _ := p.opts.Sessions.GetCLISession(p.opts.ConversationID, p.opts.PersonaID); ok && id != "" {
		args = append(args, "--resume", id)
	}
	args = append(args, "-p")
	lines, done, err := p.runner.Run(ctx, args, prompt, p.opts.WorkspaceDir)
	if err != nil {
		return nil, err
	}
	out := make(chan Delta)
	go func() {
		defer close(out)
		pending := map[string]string{} // tool_use id -> name, for pairing a later tool_result line
		sawResult := false
		for raw := range lines {
			var l claudeCodeLine
			if err := json.Unmarshal([]byte(raw), &l); err != nil {
				out <- Delta{Done: true, Err: fmt.Errorf("claude_code: malformed stream-json line %q: %w", raw, err)}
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
				for _, c := range decodeCLIContentBlocks(l.Message.Content) {
					switch c.Type {
					case "text":
						out <- Delta{Text: c.Text}
					case "tool_use":
						pending[c.ID] = c.Name
						out <- Delta{ToolCall: &ToolCall{ID: c.ID, Name: c.Name, Input: c.Input}}
					}
				}
			case "user":
				for _, c := range decodeCLIContentBlocks(l.Message.Content) {
					if c.Type != "tool_result" {
						continue
					}
					out <- Delta{ToolCall: &ToolCall{
						ID: c.ToolUseID, Name: pending[c.ToolUseID],
						Output: decodeCLIContentText(c.Content), IsError: c.IsError,
					}}
				}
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
			out <- Delta{Done: true, Err: fmt.Errorf("claude_code: %w", rErr)}
			return
		}
		if !sawResult {
			out <- Delta{Done: true, Err: fmt.Errorf("claude_code: stream ended without a terminal result event")}
		}
	}()
	return out, nil
}

// awaitCLIExit reads the single terminal value from a cliRunner's done
// channel, tolerating a nil channel so a test double may omit it.
func awaitCLIExit(done <-chan error) error {
	if done == nil {
		return nil
	}
	return <-done
}

// cliPrompt composes the single prompt string a CLI agent receives: the
// persona's own instructions and the pre-turn textbook grounding block folded
// in front of the newest user message, as a clearly delimited preamble.
//
// A CLI agent gets one prompt argument and nothing else — there is no
// verified flag for injecting a system prompt or extra context, and guessing
// one would be worse than folding the text in. Without this, a CLI-backed
// persona's markdown-authored instructions never reached the CLI at all, and
// the grounding_ready event claimed sources the CLI never saw.
//
// When neither is set the prompt stays the bare user message, so no preamble
// scaffolding appears in the common ungrounded, no-system-prompt case.
func cliPrompt(req ChatRequest) string {
	user := newestUserMessage(req.Events)
	system := strings.TrimSpace(req.System)
	grounding := strings.TrimSpace(req.Grounding)
	if system == "" && grounding == "" {
		return user
	}
	var b strings.Builder
	if system != "" {
		b.WriteString("=== System instructions ===\n")
		b.WriteString(system)
		b.WriteString("\n\n")
	}
	if grounding != "" {
		b.WriteString("=== Textbook context for this turn ===\n")
		b.WriteString(grounding)
		b.WriteString("\n\n")
	}
	b.WriteString("=== User message ===\n")
	b.WriteString(user)
	return b.String()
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
