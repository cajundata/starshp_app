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
		`{"type":"system","subtype":"init","session_id":"sess-1"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hello"}]}}`,
		`{"type":"result","subtype":"success","session_id":"sess-1","result":"Hello"}`,
	}}
	p := newCodexWithRunner("gpt-5-codex", CLIOptions{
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

func TestCodexStreamResumesExistingSession(t *testing.T) {
	sessions := &fakeSessions{sessions: map[string]string{"conv1|p1": "sess-old"}}
	r := &fakeRunner{lines: []string{
		`{"type":"result","subtype":"success","session_id":"sess-old","result":"ok"}`,
	}}
	p := newCodexWithRunner("gpt-5-codex", CLIOptions{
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

func TestCodexStreamSurfacesMalformedLineAsError(t *testing.T) {
	r := &fakeRunner{lines: []string{`not json`}}
	p := newCodexWithRunner("gpt-5-codex", CLIOptions{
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

// TestCodexStreamSurfacesErrorLineAsCleanMessage pins the exact line a real
// codex binary emitted when rejecting an unsupported --model value: a
// top-level {"type":"error","message":"<json-encoded api error>"} shape
// codexLine never modeled (its "message" field was only ever an object with
// "content", not a string). Before this fix, that shape hard-failed with a
// generic "cannot unmarshal string into ... codexLine.message" error instead
// of surfacing the CLI's own, much more actionable message.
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
func TestCodexMissingTerminalResultIsAnError(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"partial"}]}}`,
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
		t.Fatal("stream ended with no terminal result line but produced no Delta.Err — the run would persist as a successful empty turn")
	}
	if !strings.Contains(gotErr.Error(), "terminal result") {
		t.Errorf("Delta.Err = %q, want it to mention the missing terminal result event", gotErr)
	}
}

// Review Focus (I3): mirrors TestClaudeCodeToleratesPolymorphicContentShapes.
func TestCodexToleratesPolymorphicContentShapes(t *testing.T) {
	cases := []struct {
		name       string
		line       string
		wantOutput string
	}{
		{
			name:       "tool_result content as a plain string",
			line:       `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"wrote main.go"}]}}`,
			wantOutput: "wrote main.go",
		},
		{
			name:       "tool_result content as an array of content blocks",
			line:       `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"wrote main.go"}]}]}}`,
			wantOutput: "wrote main.go",
		},
		{
			name: "tool_result content as an unknown shape",
			line: `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":{"weird":true}}]}}`,
		},
		{
			name: "message.content as a bare string on a user line",
			line: `{"type":"user","message":{"content":"a bare string"}}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{lines: []string{
				`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Write","input":{}}]}}`,
				tc.line,
				`{"type":"result","subtype":"success","session_id":"s","result":"done"}`,
			}}
			p := newCodexWithRunner("m", CLIOptions{
				Sessions:       &fakeSessions{},
				ConversationID: "c",
				PersonaID:      "p",
			}, r)
			ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
			var (
				done    bool
				reason  string
				outputs []string
			)
			for d := range ch {
				if d.Err != nil {
					t.Fatalf("shape mismatch aborted the turn: %v", d.Err)
				}
				if d.ToolCall != nil && d.ToolCall.Output != "" {
					outputs = append(outputs, d.ToolCall.Output)
				}
				if d.Done {
					done, reason = true, d.StopReason
				}
			}
			if !done || reason != "end_turn" {
				t.Fatalf("turn did not complete cleanly: done=%v reason=%q", done, reason)
			}
			if tc.wantOutput != "" && (len(outputs) != 1 || outputs[0] != tc.wantOutput) {
				t.Errorf("tool_result outputs = %q, want exactly [%q]", outputs, tc.wantOutput)
			}
		})
	}
}

// Review Focus (I3): mirrors TestClaudeCodeToleratesBareStringAssistantContent.
func TestCodexToleratesBareStringAssistantContent(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"assistant","message":{"content":"plain text reply"}}`,
		`{"type":"result","subtype":"success","session_id":"s","result":"done"}`,
	}}
	p := newCodexWithRunner("m", CLIOptions{
		Sessions:       &fakeSessions{},
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	var text strings.Builder
	for d := range ch {
		if d.Err != nil {
			t.Fatalf("bare-string assistant content aborted the turn: %v", d.Err)
		}
		text.WriteString(d.Text)
	}
	if text.String() != "plain text reply" {
		t.Errorf("text = %q, want %q", text.String(), "plain text reply")
	}
}

// Review Focus (I1): mirrors TestClaudeCodePromptIncludesSystemAndGrounding.
func TestCodexPromptIncludesSystemAndGrounding(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"result","subtype":"success","session_id":"s","result":"ok"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newCodexWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		System:    "You are Ada, a terse accounting tutor.",
		Grounding: "[textbook] Chapter 3: revenue is recognized when earned.",
		Events:    []Event{{Kind: "user_message", Text: "when do I book revenue?"}},
	})
	for range ch {
	}
	prompt := r.gotArgs[len(r.gotArgs)-1]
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
	r := &fakeRunner{lines: []string{`{"type":"result","subtype":"success","session_id":"s","result":"ok"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newCodexWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		Events: []Event{{Kind: "user_message", Text: "just this"}},
	})
	for range ch {
	}
	if got := r.gotArgs[len(r.gotArgs)-1]; got != "just this" {
		t.Errorf("prompt = %q, want the bare user message %q", got, "just this")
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
	r := &fakeRunner{lines: []string{`{"type":"result","subtype":"success","session_id":"s","result":"ok"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newCodexWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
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
