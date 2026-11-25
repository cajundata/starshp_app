package provider

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// fakeRunner lets tests supply canned NDJSON instead of spawning a real
// claude process. See Step 3 for the cliRunner interface it implements.
type fakeRunner struct {
	lines   []string
	gotArgs []string
	gotDir  string
}

func (f *fakeRunner) Run(ctx context.Context, args []string, stdin string, dir string) (<-chan string, error) {
	f.gotArgs = args
	f.gotDir = dir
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

func TestClaudeCodeStreamResumesExistingSession(t *testing.T) {
	sessions := &fakeSessions{sessions: map[string]string{"conv1|p1": "sess-old"}}
	r := &fakeRunner{lines: []string{
		`{"type":"result","subtype":"success","session_id":"sess-old","result":"ok"}`,
	}}
	p := newClaudeCodeWithRunner("claude-opus-4-7", CLIOptions{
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

func TestClaudeCodeStreamSurfacesMalformedLineAsError(t *testing.T) {
	r := &fakeRunner{lines: []string{`not json`}}
	p := newClaudeCodeWithRunner("claude-opus-4-7", CLIOptions{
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
		Sessions:       sessions,
		ConversationID: "c",
		PersonaID:      "p",
	}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{Events: []Event{{Kind: "user_message", Text: "hi"}}})
	for range ch {
	}
	if id, ok, _ := sessions.GetCLISession("c", "p"); !ok || id != "sess-1" {
		t.Errorf("session not persisted before the later malformed-line failure: id=%q ok=%v", id, ok)
	}
}

// Review Focus: WorkspaceDir is properly wired to the subprocess's working
// directory via cmd.Dir, not left unset when a dir is provided.
func TestClaudeCodeStreamUsesWorkspaceDirAsSubprocessCwd(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		// In helper mode, print the current working directory and exit.
		wd, err := os.Getwd()
		if err != nil {
			os.Exit(1)
		}
		// Use printf-style to ensure no newline issues.
		os.Stdout.WriteString(wd)
		os.Exit(0)
	}
	if err := os.Setenv("GO_WANT_HELPER_PROCESS", "1"); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("GO_WANT_HELPER_PROCESS")

	tempDir := t.TempDir()
	r := execRunner{bin: os.Args[0]}
	ch, err := r.Run(context.Background(), []string{"-test.run=TestClaudeCodeStreamUsesWorkspaceDirAsSubprocessCwd"}, "", tempDir)
	if err != nil {
		t.Fatal(err)
	}

	var output string
	for line := range ch {
		output += line
	}

	// Normalize paths for comparison (Windows can have path variations).
	output = strings.TrimSpace(output)
	if output != tempDir {
		t.Errorf("subprocess cwd = %q, want %q", output, tempDir)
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
	ch, err := r.Run(ctx, []string{"-test.run=TestExecRunnerKillsProcessOnContextCancel"}, "", "")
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
