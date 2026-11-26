package provider

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeRunner lets tests supply canned NDJSON instead of spawning a real
// claude process. See Step 3 for the cliRunner interface it implements.
// done is the terminal value the fake reports after its lines are consumed:
// nil models a clean exit 0, non-nil models a failed/cancelled subprocess.
type fakeRunner struct {
	lines    []string
	done     error
	gotArgs  []string
	gotDir   string
	gotStdin string
}

func (f *fakeRunner) Run(ctx context.Context, args []string, stdin string, dir string) (<-chan string, <-chan error, error) {
	f.gotArgs = args
	f.gotDir = dir
	f.gotStdin = stdin
	ch := make(chan string, len(f.lines))
	for _, l := range f.lines {
		ch <- l
	}
	close(ch)
	done := make(chan error, 1)
	done <- f.done
	close(done)
	return ch, done, nil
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

// A multi-line value passed directly as -p's argv value is CONFIRMED
// mishandled specifically when launched via Go's os/exec on Windows — a
// real binary invoked this way just starts a normal interactive-style
// session and never runs the task, even though the identical multi-line
// text passed the identical way from PowerShell works correctly (ruling
// out the CLI's own parser in isolation; this is specific to how Go's
// exec.Command builds the Windows command line). The fix, also confirmed
// against a real binary: pass -p with no value and send the prompt over
// stdin instead — claude's own error text for a bare -p with no stdin
// ("Input must be provided either through stdin or as a prompt argument
// when using --print") confirms stdin is the supported channel.
func TestClaudeCodeStreamPassesPromptViaStdinNotArgv(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"result","subtype":"success","session_id":"s","result":"ok"}`}}
	p := newClaudeCodeWithRunner("m", CLIOptions{Sessions: &fakeSessions{}, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		System: "line one\nline two",
		Events: []Event{{Kind: "user_message", Text: "do the task"}},
	})
	for range ch {
	}
	if got := r.gotArgs[len(r.gotArgs)-1]; got != "-p" {
		t.Errorf("last arg = %q, want \"-p\" with no following value, so claude reads the prompt from stdin", got)
	}
	for _, a := range r.gotArgs {
		if strings.Contains(a, "\n") {
			t.Errorf("gotArgs contains a multi-line argument %q — confirmed mishandled via Go's os/exec on Windows", a)
		}
	}
	if !strings.Contains(r.gotStdin, "line one") || !strings.Contains(r.gotStdin, "line two") || !strings.Contains(r.gotStdin, "do the task") {
		t.Errorf("stdin = %q, want the full composed multi-line prompt", r.gotStdin)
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

// Review Focus (C1/C2): a stream that ends without the CLI ever emitting a
// terminal "result" line must surface an error, not fall through runLoop's
// completeRunSuccess path and persist a successful empty turn.
func TestClaudeCodeMissingTerminalResultIsAnError(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"assistant","message":{"content":[{"type":"text","text":"partial"}]}}`,
	}}
	p := newClaudeCodeWithRunner("m", CLIOptions{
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
	if r.gotStdin != "turn two" {
		t.Errorf("stdin = %q, want only the newest user message", r.gotStdin)
	}
}

// Review Focus (I3): the real CLI streams render tool_result.content either
// as a plain string or as an array of content blocks, and a user line's
// message.content can be a bare string. Before this fix any of those shapes
// hard-failed json.Unmarshal and aborted the whole turn — after the CLI had
// already made real file edits on disk.
func TestClaudeCodeToleratesPolymorphicContentShapes(t *testing.T) {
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
			p := newClaudeCodeWithRunner("m", CLIOptions{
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

// Review Focus (I3): a bare-string message.content on an assistant line is
// still surfaced as assistant text rather than dropped on the floor.
func TestClaudeCodeToleratesBareStringAssistantContent(t *testing.T) {
	r := &fakeRunner{lines: []string{
		`{"type":"assistant","message":{"content":"plain text reply"}}`,
		`{"type":"result","subtype":"success","session_id":"s","result":"done"}`,
	}}
	p := newClaudeCodeWithRunner("m", CLIOptions{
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

// Review Focus (I1): the persona's own system prompt and the pre-turn RAG
// grounding block must actually reach the CLI. Both were dropped entirely
// before this fix — and because runPreTurnRetrieval still emitted
// grounding_ready, the UI claimed the turn was grounded in N sources that
// were never sent.
func TestClaudeCodePromptIncludesSystemAndGrounding(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"result","subtype":"success","session_id":"s","result":"ok"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newClaudeCodeWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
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

// Review Focus (I1): with no system prompt and no grounding, the prompt stays
// exactly the bare newest user message — no preamble scaffolding leaks in.
func TestClaudeCodePromptIsBareUserMessageWithoutSystemOrGrounding(t *testing.T) {
	r := &fakeRunner{lines: []string{`{"type":"result","subtype":"success","session_id":"s","result":"ok"}`}}
	sessions := &fakeSessions{sessions: map[string]string{"c|p": "s"}}
	p := newClaudeCodeWithRunner("m", CLIOptions{Sessions: sessions, ConversationID: "c", PersonaID: "p"}, r)
	ch, _ := p.Stream(context.Background(), ChatRequest{
		Events: []Event{{Kind: "user_message", Text: "just this"}},
	})
	for range ch {
	}
	if got := r.gotStdin; got != "just this" {
		t.Errorf("stdin = %q, want the bare user message %q", got, "just this")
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
	ch, done, err := r.Run(context.Background(), []string{"-test.run=TestClaudeCodeStreamUsesWorkspaceDirAsSubprocessCwd"}, "", tempDir)
	if err != nil {
		t.Fatal(err)
	}

	var output string
	for line := range ch {
		output += line
	}
	if exitErr := <-done; exitErr != nil {
		t.Fatalf("helper process reported %v, want a clean exit", exitErr)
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
	ch, done, err := r.Run(ctx, []string{"-test.run=TestExecRunnerKillsProcessOnContextCancel"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("Run's output channel did not close within 2s of context cancellation — process likely not killed")
	}
	// Review Focus (C2): cancellation must be reported as context.Canceled,
	// not swallowed — chat.handleStreamErr keys MarkRunCancelled off it, and
	// without it the run persists as a successful empty turn.
	select {
	case exitErr := <-done:
		if !errors.Is(exitErr, context.Canceled) {
			t.Fatalf("done reported %v, want an error satisfying errors.Is(err, context.Canceled)", exitErr)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run's done channel never reported a terminal value after cancellation")
	}
}

// Review Focus (I6): cancelling must take out the WHOLE process tree, not
// just the direct child. claude/codex are launcher shims (typically around a
// Node runtime), so killing the tracked PID alone orphans the real worker,
// which keeps running with unrestricted permissions after Starshp has
// reported the run stopped.
//
// Uses the stdlib TestHelperProcess self-reinvocation pattern: no real
// claude/codex binary is involved. The helper (level 1) spawns a grandchild
// (level 2, its own stdout so it never holds the parent's pipe open), prints
// both PIDs, then sleeps. After cancellation both PIDs must be gone.
func TestExecRunnerKillsWholeProcessTreeOnContextCancel(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		if os.Getenv("GO_HELPER_LEVEL") == "2" {
			time.Sleep(60 * time.Second)
			os.Exit(0)
		}
		grandchild := exec.Command(os.Args[0], "-test.run=TestExecRunnerKillsWholeProcessTreeOnContextCancel")
		grandchild.Env = append(os.Environ(), "GO_HELPER_LEVEL=2")
		if err := grandchild.Start(); err != nil {
			os.Stderr.WriteString("helper: " + err.Error() + "\n")
			os.Exit(1)
		}
		os.Stdout.WriteString("child=" + strconv.Itoa(os.Getpid()) + "\n")
		os.Stdout.WriteString("grandchild=" + strconv.Itoa(grandchild.Process.Pid) + "\n")
		time.Sleep(60 * time.Second)
		os.Exit(0)
	}
	if err := os.Setenv("GO_WANT_HELPER_PROCESS", "1"); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("GO_WANT_HELPER_PROCESS")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := execRunner{bin: os.Args[0]}
	lines, done, err := r.Run(ctx, []string{"-test.run=TestExecRunnerKillsWholeProcessTreeOnContextCancel"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	pids := map[string]int{}
	deadline := time.After(20 * time.Second)
	for len(pids) < 2 {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("helper exited before reporting both PIDs (got %v)", pids)
			}
			k, v, found := strings.Cut(strings.TrimSpace(line), "=")
			if !found {
				continue
			}
			pid, convErr := strconv.Atoi(v)
			if convErr != nil {
				continue
			}
			pids[k] = pid
		case <-deadline:
			t.Fatalf("helper never reported both PIDs (got %v)", pids)
		}
	}
	cancel()
	// Drain so the producer goroutine can reap the child.
	go func() {
		for range lines {
		}
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("Run's done channel never reported after cancellation")
	}
	for _, name := range []string{"child", "grandchild"} {
		if waitForProcessExit(pids[name], 15*time.Second) {
			continue
		}
		t.Errorf("%s process %d survived context cancellation — the process tree was not killed", name, pids[name])
		killPIDBestEffort(pids[name])
	}
}

// waitForProcessExit polls until pid is gone or the timeout elapses.
func waitForProcessExit(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if !processAlive(pid) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// processAlive reports whether pid currently exists. The grandchild is not a
// child of the test process (its parent was killed), so os/exec's own
// bookkeeping cannot answer this — ask the OS.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/NH").Output()
		if err != nil {
			return false
		}
		return strings.Contains(string(out), strconv.Itoa(pid))
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), strconv.Itoa(pid))
}

// killPIDBestEffort cleans up a leaked helper so a failing assertion does not
// leave a 60s sleeper behind.
func killPIDBestEffort(pid int) {
	if pid <= 0 {
		return
	}
	if runtime.GOOS == "windows" {
		_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
		return
	}
	if proc, err := os.FindProcess(pid); err == nil {
		_ = proc.Kill()
	}
}

// Review Focus (C1): a CLI that exits non-zero with its reason on stderr (not
// logged in, bad model ID, bad flag) must surface that reason. Before the fix
// execRunner discarded cmd.Wait()'s error and never read stderr at all.
func TestExecRunnerReportsNonZeroExitWithStderrTail(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") == "1" {
		os.Stderr.WriteString("Invalid API key · Please run /login\n")
		os.Exit(3)
	}
	if err := os.Setenv("GO_WANT_HELPER_PROCESS", "1"); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("GO_WANT_HELPER_PROCESS")
	r := execRunner{bin: os.Args[0]}
	ch, done, err := r.Run(context.Background(), []string{"-test.run=TestExecRunnerReportsNonZeroExitWithStderrTail"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	exitErr := <-done
	if exitErr == nil {
		t.Fatal("a non-zero subprocess exit reported no error")
	}
	if !strings.Contains(exitErr.Error(), "Please run /login") {
		t.Errorf("error = %q, want it to carry the subprocess's stderr output", exitErr)
	}
	if !strings.Contains(exitErr.Error(), "exit status 3") {
		t.Errorf("error = %q, want it to carry the exit status", exitErr)
	}
}

// Review Focus (C1): the stderr tail buffer must keep the END of a long
// stderr stream (where the actual failure message lands) and stay bounded.
func TestTailBufferKeepsOnlyTheTail(t *testing.T) {
	tb := &tailBuffer{max: 8}
	if _, err := tb.Write([]byte("abcdefghijkl")); err != nil {
		t.Fatal(err)
	}
	if got := tb.String(); got != "efghijkl" {
		t.Errorf("String() = %q, want %q", got, "efghijkl")
	}
	if _, err := tb.Write([]byte("mn")); err != nil {
		t.Fatal(err)
	}
	if got := tb.String(); got != "ghijklmn" {
		t.Errorf("String() = %q, want %q", got, "ghijklmn")
	}
}

// Review Focus (C1): a failing subprocess's exit error must reach the caller
// as a Delta.Err so chat.runLoop errors the run instead of completing it.
func TestClaudeCodeSurfacesRunnerExitErrorAsDeltaErr(t *testing.T) {
	r := &fakeRunner{done: errors.New("claude: exit status 1: Invalid API key · Please run /login")}
	p := newClaudeCodeWithRunner("m", CLIOptions{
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
	if !strings.Contains(gotErr.Error(), "Please run /login") {
		t.Errorf("Delta.Err = %q, want the CLI's own stderr reason", gotErr)
	}
}

// Review Focus (C2): a cancelled run must produce an error chat's
// handleStreamErr recognizes as context.Canceled, hitting MarkRunCancelled.
func TestClaudeCodeSurfacesCancellationAsContextCanceled(t *testing.T) {
	r := &fakeRunner{done: context.Canceled}
	p := newClaudeCodeWithRunner("m", CLIOptions{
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
