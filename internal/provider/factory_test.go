package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// helper: a registry containing a single openai_compat model pointing at the
// given URL, optionally requiring an env-var API key.
func compatReg(id, baseURL, apiKeyEnv string) Registry {
	return Registry{Models: []ModelInfo{{
		Display:   id,
		ID:        id,
		Provider:  "openai_compat",
		BaseURL:   baseURL,
		APIKeyEnv: apiKeyEnv,
	}}}
}

func TestFactoryOpenAICompatPointsAtBaseURL(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		flush := w.(http.Flusher)
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"index\":0}]}\n\n")
		flush.Flush()
		fmt.Fprint(w, "data: [DONE]\n\n")
		flush.Flush()
	}))
	defer srv.Close()

	reg := compatReg("llama3.2", srv.URL, "")

	// Cloud keys are irrelevant for openai_compat; pass empty to prove they're ignored.
	p, err := New(reg, "llama3.2", Keys{}, CLIOptions{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch, err := p.Stream(context.Background(), ChatRequest{
		Model: "llama3.2", Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	var sb strings.Builder
	for d := range ch {
		if d.Err != nil {
			t.Fatalf("delta err: %v", d.Err)
		}
		sb.WriteString(d.Text)
	}
	if sb.String() != "ok" {
		t.Fatalf("assembled = %q, want %q", sb.String(), "ok")
	}
	if gotAuth != "Bearer local" {
		t.Errorf("Authorization = %q, want \"Bearer local\" (dummy key)", gotAuth)
	}
}

func TestFactoryOpenAICompatHonorsAPIKeyEnv(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		flush := w.(http.Flusher)
		fmt.Fprint(w, "data: [DONE]\n\n")
		flush.Flush()
	}))
	defer srv.Close()

	t.Setenv("LM_STUDIO_TOKEN", "lms-secret-42")
	reg := compatReg("qwen2.5", srv.URL, "LM_STUDIO_TOKEN")

	p, err := New(reg, "qwen2.5", Keys{}, CLIOptions{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch, err := p.Stream(context.Background(), ChatRequest{
		Model: "qwen2.5", Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range ch {
	}
	if gotAuth != "Bearer lms-secret-42" {
		t.Errorf("Authorization = %q, want \"Bearer lms-secret-42\"", gotAuth)
	}
}

func TestFactoryOpenAICompatFallsBackWhenEnvUnset(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		flush := w.(http.Flusher)
		fmt.Fprint(w, "data: [DONE]\n\n")
		flush.Flush()
	}))
	defer srv.Close()

	// APIKeyEnv names an env var that is empty; resolveCompatKey treats
	// "" the same as "unset" and falls back to the dummy key.
	t.Setenv("SOME_UNSET_TOKEN_VAR", "")
	reg := compatReg("custom", srv.URL, "SOME_UNSET_TOKEN_VAR")

	p, err := New(reg, "custom", Keys{}, CLIOptions{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ch, err := p.Stream(context.Background(), ChatRequest{
		Model: "custom", Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	for range ch {
	}
	if gotAuth != "Bearer local" {
		t.Errorf("Authorization = %q, want fallback \"Bearer local\"", gotAuth)
	}
}

func TestNewGeminiFromRegistry(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "gemini-3-pro", Provider: "gemini"}}}
	p, err := New(reg, "gemini-3-pro", Keys{Gemini: "k"}, CLIOptions{})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p == nil {
		t.Fatal("New returned nil provider")
	}
}

func TestNewGeminiRequiresKey(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "gemini-3-pro", Provider: "gemini"}}}
	_, err := New(reg, "gemini-3-pro", Keys{}, CLIOptions{})
	ae, ok := err.(AppError)
	if !ok || ae.Code != "auth" {
		t.Fatalf("err = %v, want AppError{auth}", err)
	}
}

func TestNewClaudeCodeRequiresWorkspace(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "m", Provider: "claude_code"}}}
	_, err := New(reg, "m", Keys{}, CLIOptions{})
	if err == nil {
		t.Fatal("want error for empty WorkspaceDir, got nil")
	}
}

func TestNewClaudeCodeSucceedsWithWorkspace(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "m", Provider: "claude_code"}}}
	p, err := New(reg, "m", Keys{}, CLIOptions{WorkspaceDir: t.TempDir(), Sessions: &fakeSessions{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(SelfExecutingProvider); !ok {
		t.Error("want a SelfExecutingProvider")
	}
}

// TestNewClaudeCodePassesCLIModelNotRegistryID proves factory.New actually
// sends ModelInfo.CLIModelArg() to the provider, not the bare registry id —
// the whole point of the CLIModel field is defeated if New forwards m.ID
// regardless of CLIModel being set.
func TestNewClaudeCodePassesCLIModelNotRegistryID(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "claude-code-opus", Provider: "claude_code", CLIModel: "opus"}}}
	p, err := New(reg, "claude-code-opus", Keys{}, CLIOptions{WorkspaceDir: t.TempDir(), Sessions: &fakeSessions{}})
	if err != nil {
		t.Fatal(err)
	}
	cp, ok := p.(*claudeCodeProvider)
	if !ok {
		t.Fatalf("New returned %T, want *claudeCodeProvider", p)
	}
	if cp.modelID != "opus" {
		t.Errorf("modelID = %q, want opus (the registry id %q must never reach the CLI)", cp.modelID, "claude-code-opus")
	}
}

func TestNewCodexPassesCLIModelNotRegistryID(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "codex-gpt-5.4", Provider: "codex", CLIModel: "gpt-5.4"}}}
	p, err := New(reg, "codex-gpt-5.4", Keys{}, CLIOptions{WorkspaceDir: t.TempDir(), Sessions: &fakeSessions{}})
	if err != nil {
		t.Fatal(err)
	}
	cp, ok := p.(*codexProvider)
	if !ok {
		t.Fatalf("New returned %T, want *codexProvider", p)
	}
	if cp.modelID != "gpt-5.4" {
		t.Errorf("modelID = %q, want gpt-5.4 (the registry id %q must never reach the CLI)", cp.modelID, "codex-gpt-5.4")
	}
}

func TestNewCodexRequiresWorkspace(t *testing.T) {
	reg := Registry{Models: []ModelInfo{{ID: "m", Provider: "codex"}}}
	_, err := New(reg, "m", Keys{}, CLIOptions{})
	if err == nil {
		t.Fatal("want error for empty WorkspaceDir, got nil")
	}
}
