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
