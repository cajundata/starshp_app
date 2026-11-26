package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestCodexStreamEmitsTextAndPersistsSession(t *testing.T) {
	sessions := &fakeSessions{}
	r := &fakeRunner{lines: []string{
		`{"type":"thread.started","thread_id":"thread-1"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Hello"}}`,
		`{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":1}}`,
	}}
	p := newCodexWithRunner("gpt-6.2-astra", CLIOptions{
		WorkspaceDir:   t.TempDir(),
		Sessions:       sessions,
		ConversationID: "conv1",
		PersonaID:      "p1",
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
	if id, ok, _ := sessions.GetCLISession("conv1", "p1"); !ok || id != "thread-1" {
		t.Errorf("session not persisted from thread_id: %q, %v", id, ok)
	}
	// Confirm --resume is omitted on a first turn (no prior session).
	for _, a := range r.gotArgs {
		if a == "--resume" {
			t.Error("--resume present on a first turn with no prior session")
		}
	}
}

// --resume is CONFIRMED invalid as a flag on `codex exec` against a real
// binary ("error: unexpected argument '--resume' found"). The real form,
// confirmed via `codex exec resume --help` against a real binary, is the
// subcommand `codex exec resume [OPTIONS] [SESSION_ID] [PROMPT]` — no bare
// `--resume` flag ever appears.
func TestCodexStreamResumesExistingSessionViaSubcommand(t *testing.T) {
	sessions := &fakeSessions{sessions: map[string]string{"conv1|p1": "thread-old"}}
	r := &fakeRunner{lines: []string{`{"type":"turn.completed"}`}}
	p := newCodexWithRunner("gpt-6.2-astra", CLIOptions{
		WorkspaceDir:   t.TempDir(),
		Sessions:       sessions,
		ConversationID: "conv1",
		PersonaID:      "p1",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		Events: []Event{{Kind: "user_message", Text: "hi again"}},
	})
	for range ch {
	}
	for _, a := range r.gotArgs {
		if a == "--resume" {
			t.Error("--resume passed as a flag, but codex exec rejects this flag outright")
		}
		// --sandbox is not among codex exec resume's documented options;
		// the resumed turn reuses the original session's sandbox
		// permissions instead.
		if a == "--sandbox" {
			t.Error("--sandbox passed on a resume turn, but codex exec resume has no such flag")
		}
	}
	if r.gotArgs[0] != "exec" || r.gotArgs[1] != "resume" {
		t.Fatalf("gotArgs = %v, want it to start with [exec resume ...]", r.gotArgs)
	}
	foundID := false
	for i, a := range r.gotArgs {
		if a == "thread-old" && i == len(r.gotArgs)-2 {
			foundID = true
		}
	}
	if !foundID {
		t.Errorf("gotArgs = %v, want session id thread-old as the second-to-last positional arg (before the prompt)", r.gotArgs)
	}
	// The PROMPT positional is "-" (read from stdin) — see
	// TestCodexStreamPassesPromptViaStdinNotArgv for why.
	if got := r.gotArgs[len(r.gotArgs)-1]; got != "-" {
		t.Errorf("last arg = %q, want \"-\" (prompt goes via stdin)", got)
	}
	if r.gotStdin != "hi again" {
		t.Errorf("stdin = %q, want the follow-up prompt", r.gotStdin)
	}
}

// codex exec's positional PROMPT argument is CONFIRMED to truncate at the
// first newline — verified against a real binary via `codex exec --json
// --model <m> --sandbox danger-full-access --skip-git-repo-check "<multi-
// line text>"`, which always returned only the first line to the model
// (e.g. a prompt starting "=== System instructions ===\n..." got the reply
// "I only received the heading"). A real binary also confirms the fix: pass
// "-" as PROMPT and the full text via stdin — `codex exec ... -` piped from
// multi-line stdin executes the complete task, including persona system
// instructions that were previously lost after the first line.
func TestCodexStreamPassesPromptViaStdinNotArgv(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"turn.completed"}`}}
	p := newCodexWithRunner("m", CLIOptions{Sessions: &fakeSessions{}, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		System: "line one\nline two",
		Events: []Event{{Kind: "user_message", Text: "do the task"}},
	})
	for range ch {
	}
	if got := r.gotArgs[len(r.gotArgs)-1]; got != "-" {
		t.Errorf("last arg = %q, want \"-\" so codex reads the prompt from stdin instead of argv", got)
	}
	for _, a := range r.gotArgs {
		if strings.Contains(a, "\n") {
			t.Errorf("gotArgs contains a multi-line argument %q — codex exec truncates PROMPT at the first newline", a)
		}
	}
	if !strings.Contains(r.gotStdin, "line one") || !strings.Contains(r.gotStdin, "line two") || !strings.Contains(r.gotStdin, "do the task") {
		t.Errorf("stdin = %q, want the full composed multi-line prompt", r.gotStdin)
	}
}

func TestCodexStreamSurfacesMalformedLineAsError(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type": not json}`}}
	p := newCodexWithRunner("gpt-6.2-astra", CLIOptions{
		WorkspaceDir:   t.TempDir(),
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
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

// TestCodexStreamSkipsInterleavedLogLines pins a real observation: codex's
// own stderr (Rust tracing output) was seen interleaved with stdout in a
// terminal view. A line that doesn't even look like a JSON object must be
// skipped, not treated as a malformed protocol line that aborts the turn.
func TestCodexStreamSkipsInterleavedLogLines(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`2026-11-26T03:38:26.278451Z ERROR codex_core::session::session: failed to load skill C:\Users\weldo\.agents\skills\react-best-practices\SKILL.md: missing YAML frontmatter delimited by ---`,
		`{"type":"thread.started","thread_id":"thread-1"}`,
		`{"type":"turn.completed"}`,
	}}
	p := newCodexWithRunner("gpt-6.2-astra", CLIOptions{
		WorkspaceDir:   t.TempDir(),
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var gotErr error
	var done bool
	for d := range ch {
		if d.Err != nil {
			gotErr = d.Err
		}
		if d.Done {
			done = true
		}
	}
	if gotErr != nil {
		t.Errorf("a non-JSON log line aborted the turn: %v", gotErr)
	}
	if !done {
		t.Error("stream never completed after the interleaved log line")
	}
}

// TestCodexStreamSurfacesErrorLineAsCleanMessage pins the exact line a real
// codex binary emitted when rejecting an unsupported --model value: a
// top-level {"type":"error","message":"<json-encoded api error>"} shape —
// confirmed real, and unrelated to the thread/turn/item event model used
// once a turn actually starts.
func TestCodexStreamSurfacesErrorLineAsCleanMessage(t *testing.T) {
	line := `{"type":"error","message":"{\"type\":\"error\",\"status\":400,\"error\":{\"type\":\"invalid_request_error\",\"message\":\"The 'codex-gpt-5.4' model is not supported when using Codex with a ChatGPT account.\",\"code\":\"model_not_found\",\"subreason\":\"model_not_in_accessible_catalog\"}}"}`
	r := &fakeRunner{lines: []string{line}}
	p := newCodexWithRunner("codex-gpt-5.4", CLIOptions{
		WorkspaceDir:   t.TempDir(),
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var gotErr error
	for d := range ch {
		if d.Err != nil {
			gotErr = d.Err
		}
	}
	if gotErr == nil {
		t.Fatal("error-type line produced no Delta.Err")
	}
	if strings.Contains(gotErr.Error(), "cannot unmarshal") {
		t.Errorf("error = %q, still failing on the line's shape instead of surfacing the CLI's message", gotErr)
	}
	want := "The 'codex-gpt-5.4' model is not supported when using Codex with a ChatGPT account."
	if !strings.Contains(gotErr.Error(), want) {
		t.Errorf("error = %q, want it to contain the CLI's human-readable message %q", gotErr, want)
	}
}

// Review Focus (C1/C2): mirrors TestClaudeCodeMissingTerminalResultIsAnError.
func TestCodexMissingTerminalTurnCompletedIsAnError(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"partial"}}`,
	}}
	p := newCodexWithRunner("m", CLIOptions{
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var gotErr error
	for d := range ch {
		if d.Err != nil {
			gotErr = d.Err
		}
	}
	if gotErr == nil {
		t.Fatal("stream ended with no terminal turn.completed line but produced no Delta.Err — the run would persist as a successful empty turn")
	}
	if !strings.Contains(gotErr.Error(), "turn.completed") {
		t.Errorf("Delta.Err = %q, want it to mention the missing turn.completed event", gotErr)
	}
}

// TestCodexStreamPairsCommandExecutionCallAndResult mirrors the real
// transcript's shell-tool pattern: item.started (status in_progress, no
// output yet) and a later item.completed (status completed, with
// aggregated_output/exit_code) share the same item id. Starshp's existing
// mergeSelfExecutingPairs (chat.go) collapses these into one persisted
// call+result by ID — this test only proves codex.go emits the right two
// deltas, not the merge itself (covered in chat_test.go).
func TestCodexStreamPairsCommandExecutionCallAndResult(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"echo hi","status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"echo hi","aggregated_output":"hi\n","exit_code":0,"status":"completed"}}`,
		`{"type":"turn.completed"}`,
	}}
	p := newCodexWithRunner("m", CLIOptions{
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var calls []*ToolCall
	for d := range ch {
		if d.Err != nil {
			t.Fatalf("unexpected error: %v", d.Err)
		}
		if d.ToolCall != nil {
			calls = append(calls, d.ToolCall)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("got %d ToolCall deltas, want 2 (call + result)", len(calls))
	}
	if calls[0].ID != "item_1" || len(calls[0].Input) == 0 || calls[0].Output != "" {
		t.Errorf("call delta = %+v, want ID item_1 with Input set and Output empty", calls[0])
	}
	if calls[1].ID != "item_1" || calls[1].Output != "hi\n" || calls[1].IsError {
		t.Errorf("result delta = %+v, want ID item_1, Output %q, IsError false", calls[1], "hi\n")
	}
}

// TestCodexStreamMarksNonZeroExitAsError confirms a failed shell command
// (exit_code != 0) is reported as IsError, not silently treated as success.
func TestCodexStreamMarksNonZeroExitAsError(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"false","aggregated_output":"","exit_code":1,"status":"completed"}}`,
		`{"type":"turn.completed"}`,
	}}
	p := newCodexWithRunner("m", CLIOptions{
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var gotResult *ToolCall
	for d := range ch {
		if d.ToolCall != nil && d.ToolCall.Output != "" || (d.ToolCall != nil && d.ToolCall.IsError) {
			gotResult = d.ToolCall
		}
	}
	if gotResult == nil || !gotResult.IsError {
		t.Errorf("result delta = %+v, want IsError true for a non-zero exit code", gotResult)
	}
}

// TestCodexStreamIgnoresUnknownItemTypes confirms an item type beyond the
// two confirmed ones (agent_message, command_execution) is ignored rather
// than failing the turn — the same degrade-don't-fail posture used for
// unrecognized content shapes elsewhere in this package.
func TestCodexStreamIgnoresUnknownItemTypes(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"item.completed","item":{"id":"item_1","type":"file_patch","text":"unused"}}`,
		`{"type":"turn.completed"}`,
	}}
	p := newCodexWithRunner("m", CLIOptions{
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	for d := range ch {
		if d.Err != nil {
			t.Fatalf("unknown item type aborted the turn: %v", d.Err)
		}
	}
}

// TestCodexStreamRealTranscriptFileCreation replays (lightly cleaned up for
// readability) the exact event sequence a real codex binary produced for
// the prompt "create an empty txt file named codex_file_test.txt in your
// workspace": an agent_message, a paired command_execution call+result, a
// second agent_message, then turn.completed.
func TestCodexStreamRealTranscriptFileCreation(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"thread.started","thread_id":"01a215ee-e027-7c02-86c0-f15f8973abd2"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"I'll create codex_file_test.txt in the workspace and verify that it's empty."}}`,
		`{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"New-Item codex_file_test.txt","status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"New-Item codex_file_test.txt","aggregated_output":"FullName: codex_file_test.txt Length: 0","exit_code":0,"status":"completed"}}`,
		`{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"codex_file_test.txt is in the workspace and verified empty (0 bytes)."}}`,
		`{"type":"turn.completed","usage":{"input_tokens":50902,"cached_input_tokens":32896,"output_tokens":177}}`,
	}}
	sessions := &fakeSessions{}
	p := newCodexWithRunner("gpt-6.2-astra", CLIOptions{
		WorkspaceDir:   t.TempDir(),
		Sessions:       sessions,
		ConversationID: "conv1",
		PersonaID:      "p1",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "create an empty txt file named codex_file_test.txt in your workspace"}}})
	var (
		text       strings.Builder
		callCount  int
		resultOut  string
		resultErr  bool
		done       bool
		stopReason string
	)
	for d := range ch {
		if d.Err != nil {
			t.Fatalf("unexpected error replaying the real transcript: %v", d.Err)
		}
		text.WriteString(d.Text)
		if d.ToolCall != nil {
			if len(d.ToolCall.Input) > 0 {
				callCount++
			}
			if d.ToolCall.Output != "" {
				resultOut = d.ToolCall.Output
				resultErr = d.ToolCall.IsError
			}
		}
		if d.Done {
			done, stopReason = true, d.StopReason
		}
	}
	if callCount != 1 {
		t.Errorf("got %d command-execution calls, want exactly 1", callCount)
	}
	if resultOut == "" || resultErr {
		t.Errorf("result output = %q, isErr = %v, want non-empty output and no error", resultOut, resultErr)
	}
	if !done || stopReason != "end_turn" {
		t.Errorf("done=%v stopReason=%q, want done with end_turn", done, stopReason)
	}
	wantTextSubstrings := []string{"I'll create codex_file_test.txt", "verified empty"}
	for _, want := range wantTextSubstrings {
		if !strings.Contains(text.String(), want) {
			t.Errorf("accumulated text %q missing %q", text.String(), want)
		}
	}
	if id, ok, _ := sessions.GetCLISession("conv1", "p1"); !ok || id != "01a215ee-e027-7c02-86c0-f15f8973abd2" {
		t.Errorf("session not persisted from the real thread_id: %q, %v", id, ok)
	}
}

// Review Focus (I1): mirrors TestClaudeCodePromptIncludesSystemAndGrounding.
func TestCodexPromptIncludesSystemAndGrounding(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"turn.completed"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newCodexWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		System:    "You are Ada, a terse accounting tutor.",
		Grounding: "[textbook] Chapter 3: revenue is recognized when earned.",
		Events:    []Event{{Kind: "user_message", Text: "when do I book revenue?"}},
	})
	for range ch {
	}
	prompt := r.gotStdin
	for _, want := range []string{
		"You are Ada, a terse accounting tutor.",
		"[textbook] Chapter 3: revenue is recognized when earned.",
		"when do I book revenue?",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt %q missing %q", prompt, want)
		}
	}
}

// Review Focus (I1): mirrors the claude_code bare-prompt regression guard.
func TestCodexPromptIsBareUserMessageWithoutSystemOrGrounding(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"turn.completed"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newCodexWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		Events: []Event{{Kind: "user_message", Text: "just this"}},
	})
	for range ch {
	}
	if got := r.gotStdin; got != "just this" {
		t.Errorf("stdin = %q, want the bare user message %q", got, "just this")
	}
}

// Review Focus (C1): mirrors TestClaudeCodeSurfacesRunnerExitErrorAsDeltaErr.
func TestCodexSurfacesRunnerExitErrorAsDeltaErr(t *testing.T) {
	r := &fakeRunner{done: errors.New("codex: exit status 1: not authenticated")}
	p := newCodexWithRunner("m", CLIOptions{
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var gotErr error
	for d := range ch {
		if d.Err != nil {
			gotErr = d.Err
		}
	}
	if gotErr == nil {
		t.Fatal("subprocess exit error produced no Delta.Err — the run would persist as a successful empty turn")
	}
	if !strings.Contains(gotErr.Error(), "not authenticated") {
		t.Errorf("Delta.Err = %q, want the CLI's own stderr reason", gotErr)
	}
}

// Review Focus (C2): mirrors TestClaudeCodeSurfacesCancellationAsContextCanceled.
func TestCodexSurfacesCancellationAsContextCanceled(t *testing.T) {
	r := &fakeRunner{done: context.Canceled}
	p := newCodexWithRunner("m", CLIOptions{
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var gotErr error
	for d := range ch {
		if d.Err != nil {
			gotErr = d.Err
		}
	}
	if !errors.Is(gotErr, context.Canceled) {
		t.Fatalf("Delta.Err = %v, want an error satisfying errors.Is(err, context.Canceled)", gotErr)
	}
}

func TestCodexSelfExecutesTools(t *testing.T) {
	p := newCodexWithRunner("m", CLIOptions{Sessions: &fakeSessions{}}, &fakeRunner{})
	se, ok := p.(SelfExecutingProvider)
	if !ok || !se.SelfExecutesTools() {
		t.Error("codexProvider must implement SelfExecutingProvider returning true")
	}
}

func TestCodexOnlyPassesNewestUserMessage(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"turn.completed"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newCodexWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{
		{Kind: "user_message", Text: "turn one"},
		{Kind: "assistant_text", Text: "reply one"},
		{Kind: "user_message", Text: "turn two"},
	}})
	for range ch {
	}
	if r.gotStdin != "turn two" {
		t.Errorf("stdin = %q, want only the newest user message", r.gotStdin)
	}
}
