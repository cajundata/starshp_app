package store

import "testing"

func TestCLISessionRoundTrip(t *testing.T) {
	st := openTestStore(t)
	c, _ := st.CreateConversation("c")
	if _, ok, err := st.GetCLISession(c.ID, "coder"); err != nil || ok {
		t.Fatalf("expected no session yet, got ok=%v err=%v", ok, err)
	}
	if err := st.SetCLISession(c.ID, "coder", "sess-1"); err != nil {
		t.Fatal(err)
	}
	id, ok, err := st.GetCLISession(c.ID, "coder")
	if err != nil || !ok || id != "sess-1" {
		t.Fatalf("GetCLISession = %q, %v, %v", id, ok, err)
	}
}

func TestSetCLISessionOverwrites(t *testing.T) {
	st := openTestStore(t)
	c, _ := st.CreateConversation("c")
	_ = st.SetCLISession(c.ID, "coder", "sess-1")
	_ = st.SetCLISession(c.ID, "coder", "sess-2")
	id, _, _ := st.GetCLISession(c.ID, "coder")
	if id != "sess-2" {
		t.Errorf("id = %q, want sess-2 (overwritten)", id)
	}
}

func TestCLISessionScopedPerPersona(t *testing.T) {
	st := openTestStore(t)
	c, _ := st.CreateConversation("c")
	_ = st.SetCLISession(c.ID, "coder", "sess-coder")
	_ = st.SetCLISession(c.ID, "reviewer", "sess-reviewer")
	id, _, _ := st.GetCLISession(c.ID, "coder")
	if id != "sess-coder" {
		t.Errorf("coder session = %q, want sess-coder", id)
	}
}
