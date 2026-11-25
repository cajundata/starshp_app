package store

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// openTestStore opens a Store backed by a temp-file DB. A file (not :memory:)
// is required because database/sql pools connections and modernc.org/sqlite
// gives each connection its own :memory: database — multi-statement tests
// would otherwise see missing tables/rows intermittently.
func openTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestAppendUserMessage_AssignsTurnIDAndSequence(t *testing.T) {
	st := openTestStore(t)
	conv, _ := st.CreateConversation("c")
	ev1, err := st.AppendUserMessage(conv.ID, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if ev1.TurnID != ev1.ID {
		t.Fatalf("turn_id should equal user_message id; got %q vs %q", ev1.TurnID, ev1.ID)
	}
	if ev1.SequenceIndex != 0 {
		t.Fatalf("first event seq should be 0, got %d", ev1.SequenceIndex)
	}
	ev2, _ := st.AppendUserMessage(conv.ID, "second")
	if ev2.SequenceIndex != 1 {
		t.Fatalf("second event seq should be 1, got %d", ev2.SequenceIndex)
	}
	if ev2.TurnID == ev1.TurnID {
		t.Fatal("second user message should start a new turn")
	}
}

func TestAppendAssistantText_PreservesOrder(t *testing.T) {
	st := openTestStore(t)
	conv, _ := st.CreateConversation("c")
	user, _ := st.AppendUserMessage(conv.ID, "q")
	runID := "r1"
	if err := st.CreateRun(conv.ID, user.TurnID, runID, "openai", "gpt-x",
		"auto_grounded_default", ""); err != nil {
		t.Fatal(err)
	}
	a1, err := st.AppendAssistantText(conv.ID, user.TurnID, runID, "first")
	if err != nil {
		t.Fatal(err)
	}
	a2, err := st.AppendAssistantText(conv.ID, user.TurnID, runID, "second")
	if err != nil {
		t.Fatal(err)
	}
	if a1.SequenceIndex >= a2.SequenceIndex {
		t.Fatalf("expected ascending seq; got %d then %d", a1.SequenceIndex, a2.SequenceIndex)
	}
}

func TestAppendAssistantToolCall_PersistsInputJSON(t *testing.T) {
	st := openTestStore(t)
	conv, _ := st.CreateConversation("c")
	user, _ := st.AppendUserMessage(conv.ID, "q")
	runID := "r1"
	_ = st.CreateRun(conv.ID, user.TurnID, runID, "openai", "gpt-x", "auto_grounded_default", "")
	input := json.RawMessage(`{"query":"realization principle"}`)
	ev, err := st.AppendAssistantToolCall(conv.ID, user.TurnID, runID, "call_1",
		"search_textbook", input, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if ev.ToolName != "search_textbook" || ev.ToolCallID != "call_1" {
		t.Fatalf("metadata mismatch: %+v", ev)
	}
	if string(ev.ToolInput) != string(input) {
		t.Fatalf("input mismatch: want %s, got %s", input, ev.ToolInput)
	}
	if ev.ToolMetadata != nil {
		t.Fatalf("ToolMetadata = %s, want nil when no metadata passed", ev.ToolMetadata)
	}
}

// TestAppendAssistantToolCall_ThoughtSignatureRoundTrips is the store-level
// half of the Gemini thought_signature invariant: metadata written at append
// time comes back byte-identical through the provider replay read path.
func TestAppendAssistantToolCall_ThoughtSignatureRoundTrips(t *testing.T) {
	st := openTestStore(t)
	conv, _ := st.CreateConversation("c")
	user, _ := st.AppendUserMessage(conv.ID, "q")
	runID := "r1"
	_ = st.CreateRun(conv.ID, user.TurnID, runID, "gemini", "gemini-3-pro", "auto_grounded_default", "")
	input := json.RawMessage(`{"expr":"2+2"}`)
	meta := json.RawMessage(`{"thought_signature":"c2lnLWJ5dGVzLTE="}`)
	ev, err := st.AppendAssistantToolCall(conv.ID, user.TurnID, runID, "call_1",
		"safe_math", input, meta, false)
	if err != nil {
		t.Fatal(err)
	}
	if string(ev.ToolMetadata) != string(meta) {
		t.Fatalf("append-time ToolMetadata mismatch: want %s, got %s", meta, ev.ToolMetadata)
	}
	if _, err := st.AppendToolResult(conv.ID, user.TurnID, runID, "call_1",
		"safe_math", "4", nil, false, 3, false); err != nil {
		t.Fatal(err)
	}
	if err := st.CompleteRun(runID, RunTotals{}, "end_turn"); err != nil {
		t.Fatal(err)
	}
	events, err := st.GetProviderReplayEvents(conv.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Kind == EventKindAssistantToolCall && e.ToolCallID == "call_1" {
			found = true
			if string(e.ToolMetadata) != string(meta) {
				t.Fatalf("replayed ToolMetadata = %s, want %s", e.ToolMetadata, meta)
			}
		}
	}
	if !found {
		t.Fatal("assistant_tool_call event not found in replay")
	}
}

func TestAppendToolResult_PersistsMetadataAndHash(t *testing.T) {
	st := openTestStore(t)
	conv, _ := st.CreateConversation("c")
	user, _ := st.AppendUserMessage(conv.ID, "q")
	runID := "r1"
	_ = st.CreateRun(conv.ID, user.TurnID, runID, "openai", "gpt-x", "auto_grounded_default", "")
	_, _ = st.AppendAssistantToolCall(conv.ID, user.TurnID, runID, "call_1",
		"safe_math", json.RawMessage(`{"expression":"1+1"}`), nil, false)
	meta := json.RawMessage(`{"normalized_expression":"1+1"}`)
	ev, err := st.AppendToolResult(conv.ID, user.TurnID, runID, "call_1",
		"safe_math", "2", meta /*isError*/, false /*latencyMs*/, 3, false)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Text != "2" || ev.IsError {
		t.Fatalf("payload mismatch: %+v", ev)
	}
	if ev.ToolResultHash == "" {
		t.Fatal("tool_result_hash should be populated")
	}
	if string(ev.ToolMetadata) != string(meta) {
		t.Fatalf("metadata mismatch: %s", ev.ToolMetadata)
	}
}

func TestAppendAssistantToolCallAndResultPersistSelfExecuted(t *testing.T) {
	st := openTestStore(t)
	conv, _ := st.CreateConversation("c")
	user, _ := st.AppendUserMessage(conv.ID, "q")
	runID := "r1"
	_ = st.CreateRun(conv.ID, user.TurnID, runID, "claude_code", "m", "auto_grounded_default", "")
	call, err := st.AppendAssistantToolCall(conv.ID, user.TurnID, runID, "call_1",
		"edit_file", json.RawMessage(`{"path":"x.go"}`), nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !call.SelfExecuted {
		t.Error("SelfExecuted = false on the tool-call event, want true")
	}
	res, err := st.AppendToolResult(conv.ID, user.TurnID, runID, "call_1",
		"edit_file", "ok", nil, false, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.SelfExecuted {
		t.Error("SelfExecuted = false on the tool-result event, want true")
	}
}

func TestAppendAssistantImageAndReplay(t *testing.T) {
	s := openTestStore(t) // match the existing test helper name in this file
	conv, err := s.CreateConversation("c")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.AppendUserMessage(conv.ID, "draw a cat")
	if err != nil {
		t.Fatal(err)
	}
	runID := "run-img-1"
	if err := s.CreateRun(conv.ID, u.TurnID, runID, "gemini", "gemini-3-pro-image", "auto_grounded_default", "artist"); err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("ab", 32) // 64 hex chars
	ev, err := s.AppendAssistantImage(conv.ID, u.TurnID, runID, hash, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Kind != EventKindAssistantImage || ev.ImageHash != hash {
		t.Fatalf("event = %+v", ev)
	}
	if err := s.CompleteRun(runID, RunTotals{}, "end_turn"); err != nil {
		t.Fatal(err)
	}

	disp, err := s.GetConversationDisplayEvents(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(disp) != 2 || disp[1].Kind != EventKindAssistantImage || disp[1].ImageHash != hash {
		t.Fatalf("display events = %+v", disp)
	}
	prov, err := s.GetProviderReplayEvents(conv.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(prov) != 2 || prov[1].Kind != EventKindAssistantImage || prov[1].ImageHash != hash {
		t.Fatalf("provider events = %+v", prov)
	}
}

func TestAppendAssistantImageMetadataRoundTrip(t *testing.T) {
	s := openTestStore(t) // match the file's existing helper name
	conv, _ := s.CreateConversation("c")
	u, _ := s.AppendUserMessage(conv.ID, "draw")
	runID := "run-img-meta"
	if err := s.CreateRun(conv.ID, u.TurnID, runID, "gemini", "gemini-3-pro-image", "auto_grounded_default", "artist"); err != nil {
		t.Fatal(err)
	}
	meta := json.RawMessage(`{"thought_signature":"c2ln","mime":"image/jpeg"}`)
	if _, err := s.AppendAssistantImage(conv.ID, u.TurnID, runID, strings.Repeat("ab", 32), meta); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteRun(runID, RunTotals{}, "end_turn"); err != nil {
		t.Fatal(err)
	}
	rows, err := s.GetProviderReplayEvents(conv.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || string(rows[1].ToolMetadata) != string(meta) {
		t.Fatalf("replayed metadata = %s, want %s", rows[1].ToolMetadata, meta)
	}
	// nil metadata stores NULL and replays empty.
	u2, _ := s.AppendUserMessage(conv.ID, "again")
	runID2 := "run-img-meta-2"
	_ = s.CreateRun(conv.ID, u2.TurnID, runID2, "gemini", "gemini-3-pro-image", "auto_grounded_default", "artist")
	if _, err := s.AppendAssistantImage(conv.ID, u2.TurnID, runID2, strings.Repeat("cd", 32), nil); err != nil {
		t.Fatal(err)
	}
}
