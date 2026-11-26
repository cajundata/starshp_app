package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRegistryWithMaxContext(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "models.yaml")
	os.WriteFile(p, []byte(`models:
  - display: Claude Opus 4.7
    id: claude-opus-4-7
    provider: anthropic
    max_context: 200000
  - display: GPT-5.4
    id: gpt-5.4-2026-03-05
    provider: openai
`), 0o600)
	reg, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	claude, _ := reg.ByID("claude-opus-4-7")
	if claude.MaxContext != 200000 {
		t.Fatalf("MaxContext = %d, want 200000", claude.MaxContext)
	}
	gpt, _ := reg.ByID("gpt-5.4-2026-03-05")
	if gpt.MaxContext != 0 {
		t.Fatalf("omitted max_context should yield 0, got %d", gpt.MaxContext)
	}
}

func TestLoadRegistry(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "models.yaml")
	os.WriteFile(p, []byte(`models:
  - display: Claude Opus 4.7
    id: claude-opus-4-7
    provider: anthropic
  - display: GPT-5.4
    id: gpt-5.4-2026-03-05
    provider: openai
`), 0o600)
	reg, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	if len(reg.Models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(reg.Models))
	}
	m, ok := reg.ByID("claude-opus-4-7")
	if !ok || m.Provider != "anthropic" {
		t.Fatalf("ByID lookup failed: %+v ok=%v", m, ok)
	}
}

func TestLoadRegistryParsesOpenAICompatFields(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "models.yaml")
	os.WriteFile(p, []byte(`models:
  - display: Llama 3.2 (local)
    id: llama3.2
    provider: openai_compat
    base_url: http://localhost:11434/v1
    max_context: 131072
  - display: LM Studio Qwen
    id: qwen2.5
    provider: openai_compat
    base_url: http://localhost:1234/v1
    api_key_env: LM_STUDIO_TOKEN
`), 0o600)
	reg, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	if len(reg.Models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(reg.Models))
	}
	llama, ok := reg.ByID("llama3.2")
	if !ok {
		t.Fatal("llama3.2 not in registry")
	}
	if llama.Provider != "openai_compat" {
		t.Errorf("llama.Provider = %q, want openai_compat", llama.Provider)
	}
	if llama.BaseURL != "http://localhost:11434/v1" {
		t.Errorf("llama.BaseURL = %q, want http://localhost:11434/v1", llama.BaseURL)
	}
	if llama.APIKeyEnv != "" {
		t.Errorf("llama.APIKeyEnv = %q, want empty (omitted in yaml)", llama.APIKeyEnv)
	}
	qwen, ok := reg.ByID("qwen2.5")
	if !ok {
		t.Fatal("qwen2.5 not in registry")
	}
	if qwen.APIKeyEnv != "LM_STUDIO_TOKEN" {
		t.Errorf("qwen.APIKeyEnv = %q, want LM_STUDIO_TOKEN", qwen.APIKeyEnv)
	}
}

func TestLoadRegistryRejectsOpenAICompatMissingBaseURL(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "models.yaml")
	os.WriteFile(p, []byte(`models:
  - display: Llama 3.2 (local)
    id: llama3.2
    provider: openai_compat
`), 0o600)
	_, err := LoadRegistry(p)
	if err == nil {
		t.Fatal("expected error for openai_compat entry missing base_url, got nil")
	}
	if !strings.Contains(err.Error(), "base_url") {
		t.Errorf("error %q does not mention base_url", err)
	}
	if !strings.Contains(err.Error(), "llama3.2") {
		t.Errorf("error %q does not mention the offending model id", err)
	}
}

func TestLoadRegistryRejectsCloudProvidersWithBaseURL(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "models.yaml")
	os.WriteFile(p, []byte(`models:
  - display: Claude Opus 4.7
    id: claude-opus-4-7
    provider: anthropic
    base_url: http://example.com
`), 0o600)
	_, err := LoadRegistry(p)
	if err == nil {
		t.Fatal("expected error for anthropic entry with stray base_url, got nil")
	}
	if !strings.Contains(err.Error(), "base_url") {
		t.Errorf("error %q does not mention base_url", err)
	}

	// Same check for openai.
	os.WriteFile(p, []byte(`models:
  - display: GPT-5.4
    id: gpt-5.4-2026-03-05
    provider: openai
    base_url: http://example.com
`), 0o600)
	_, err = LoadRegistry(p)
	if err == nil {
		t.Fatal("expected error for openai entry with stray base_url, got nil")
	}
	if !strings.Contains(err.Error(), "base_url") {
		t.Errorf("openai error %q does not mention base_url", err)
	}
}

func writeRegistry(t *testing.T, yaml string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "models.yaml")
	if err := os.WriteFile(p, []byte(yaml), 0o600); err != nil {
		t.Fatalf("write models.yaml: %v", err)
	}
	return p
}

func TestLoadRegistryAcceptsGemini(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Gemini 3 Pro
    id: gemini-3-pro
    provider: gemini
    max_context: 1000000
`)
	r, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	m, ok := r.ByID("gemini-3-pro")
	if !ok || m.Provider != "gemini" || m.MaxContext != 1000000 {
		t.Fatalf("ByID = %+v, %v; want gemini model with max_context 1000000", m, ok)
	}
}

func TestLoadRegistryRejectsBaseURLOnGemini(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Gemini 3 Pro
    id: gemini-3-pro
    provider: gemini
    base_url: http://localhost:1234/v1
`)
	if _, err := LoadRegistry(p); err == nil {
		t.Fatal("LoadRegistry accepted base_url on a gemini model; want error")
	}
}

func TestLoadRegistryRejectsAPIKeyEnvOnGemini(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Gemini 3 Pro
    id: gemini-3-pro
    provider: gemini
    api_key_env: MY_KEY
`)
	if _, err := LoadRegistry(p); err == nil {
		t.Fatal("LoadRegistry accepted api_key_env on a gemini model; want error")
	}
}

func TestLoadRegistryAcceptsReasoningEffortOnOpenAI(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: GPT-5.6 Sol
    id: gpt-5.6-sol
    provider: openai
    reasoning_effort: none
`)
	r, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	m, ok := r.ByID("gpt-5.6-sol")
	if !ok || m.ReasoningEffort != "none" {
		t.Fatalf("ByID = %+v, %v; want ReasoningEffort=none", m, ok)
	}
}

func TestLoadRegistryAcceptsReasoningEffortOnOpenAICompat(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: LM Studio Local
    id: local-model
    provider: openai_compat
    base_url: http://localhost:1234/v1
    reasoning_effort: low
`)
	r, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	m, ok := r.ByID("local-model")
	if !ok || m.ReasoningEffort != "low" {
		t.Fatalf("ByID = %+v, %v; want ReasoningEffort=low", m, ok)
	}
}

func TestLoadRegistryRejectsReasoningEffortOnGemini(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Gemini 3 Pro
    id: gemini-3-pro
    provider: gemini
    reasoning_effort: none
`)
	_, err := LoadRegistry(p)
	if err == nil {
		t.Fatal("LoadRegistry accepted reasoning_effort on a gemini model; want error")
	}
	if !strings.Contains(err.Error(), "reasoning_effort") {
		t.Errorf("error %q does not mention reasoning_effort", err)
	}
	if !strings.Contains(err.Error(), "gemini-3-pro") {
		t.Errorf("error %q does not mention the offending model id", err)
	}
}

func TestLoadRegistryRejectsReasoningEffortOnAnthropic(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Claude Opus 4.7
    id: claude-opus-4-7
    provider: anthropic
    reasoning_effort: none
`)
	_, err := LoadRegistry(p)
	if err == nil {
		t.Fatal("LoadRegistry accepted reasoning_effort on an anthropic model; want error")
	}
	if !strings.Contains(err.Error(), "reasoning_effort") {
		t.Errorf("error %q does not mention reasoning_effort", err)
	}
}

func TestLoadRegistryDefaultsModalitiesToText(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: GPT-5.4
    id: gpt-5.4-2026-03-05
    provider: openai
`)
	r, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	m, ok := r.ByID("gpt-5.4-2026-03-05")
	if !ok {
		t.Fatal("gpt-5.4-2026-03-05 not in registry")
	}
	if len(m.InputModalities) != 1 || m.InputModalities[0] != "text" {
		t.Errorf("InputModalities = %v, want [text]", m.InputModalities)
	}
	if len(m.OutputModalities) != 1 || m.OutputModalities[0] != "text" {
		t.Errorf("OutputModalities = %v, want [text]", m.OutputModalities)
	}
}

func TestLoadRegistryParsesExplicitModalities(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Nano Banana 2
    id: nano-banana-2
    provider: gemini
    input_modalities: [text, image]
    output_modalities: [image]
`)
	r, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("LoadRegistry: %v", err)
	}
	m, ok := r.ByID("nano-banana-2")
	if !ok {
		t.Fatal("nano-banana-2 not in registry")
	}
	if len(m.InputModalities) != 2 || m.InputModalities[0] != "text" || m.InputModalities[1] != "image" {
		t.Errorf("InputModalities = %v, want [text image]", m.InputModalities)
	}
	if len(m.OutputModalities) != 1 || m.OutputModalities[0] != "image" {
		t.Errorf("OutputModalities = %v, want [image]", m.OutputModalities)
	}
}

func TestLoadRegistryRejectsUnsupportedModality(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Some Model
    id: some-model
    provider: openai
    output_modalities: [audio]
`)
	_, err := LoadRegistry(p)
	if err == nil {
		t.Fatal("LoadRegistry accepted an unsupported modality; want error")
	}
	if !strings.Contains(err.Error(), "audio") {
		t.Errorf("error %q does not mention the offending modality", err)
	}
	if !strings.Contains(err.Error(), "some-model") {
		t.Errorf("error %q does not mention the offending model id", err)
	}
}

func TestOutputsImage(t *testing.T) {
	if (ModelInfo{OutputModalities: []string{"text"}}).OutputsImage() {
		t.Fatal("text-only model reports image output")
	}
	if !(ModelInfo{OutputModalities: []string{"text", "image"}}).OutputsImage() {
		t.Fatal("text+image model does not report image output")
	}
	if (ModelInfo{}).OutputsImage() {
		t.Fatal("empty modalities must not report image output")
	}
}

func TestLoadRegistryAcceptsClaudeCodeAndCodexProviders(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Claude Code
    id: claude-opus-4-7
    provider: claude_code
  - display: Codex
    id: gpt-5.4
    provider: codex
`)
	reg, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(reg.Models) != 2 {
		t.Fatalf("want 2 models, got %d", len(reg.Models))
	}
}

func TestLoadRegistryRejectsBaseURLOnClaudeCodeAndCodex(t *testing.T) {
	for _, provider := range []string{"claude_code", "codex"} {
		p := writeRegistry(t, fmt.Sprintf(`models:
  - display: X
    id: x
    provider: %s
    base_url: http://localhost:1
`, provider))
		if _, err := LoadRegistry(p); err == nil {
			t.Errorf("provider %s: base_url accepted, want rejection", provider)
		}
	}
}

// TestLoadRegistryParsesCLIModel confirms cli_model round-trips and
// CLIModelArg falls back to id when cli_model is unset — the two
// claude_code/codex entries need this to pin a registry id Starshp can key
// on uniquely while still sending the real CLI model name on the wire.
func TestLoadRegistryParsesCLIModel(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Claude Code (Opus)
    id: claude-code-opus
    provider: claude_code
    cli_model: opus
  - display: Codex (GPT-5.4)
    id: codex-gpt-5.4
    provider: codex
`)
	reg, err := LoadRegistry(p)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	withAlias, _ := reg.ByID("claude-code-opus")
	if withAlias.CLIModel != "opus" {
		t.Errorf("CLIModel = %q, want opus", withAlias.CLIModel)
	}
	if got := withAlias.CLIModelArg(); got != "opus" {
		t.Errorf("CLIModelArg() = %q, want opus", got)
	}
	noAlias, _ := reg.ByID("codex-gpt-5.4")
	if noAlias.CLIModel != "" {
		t.Errorf("CLIModel = %q, want empty", noAlias.CLIModel)
	}
	if got := noAlias.CLIModelArg(); got != "codex-gpt-5.4" {
		t.Errorf("CLIModelArg() = %q, want fallback to id", got)
	}
}

func TestLoadRegistryRejectsCLIModelOnNonCLIProviders(t *testing.T) {
	for _, provider := range []string{"anthropic", "openai", "gemini"} {
		p := writeRegistry(t, fmt.Sprintf(`models:
  - display: X
    id: x
    provider: %s
    cli_model: opus
`, provider))
		if _, err := LoadRegistry(p); err == nil {
			t.Errorf("provider %s: cli_model accepted, want rejection", provider)
		}
	}
}

// TestLoadRegistryRejectsDuplicateIDs guards against the exact failure mode
// a duplicate id silently causes: ByID returns the first match, so a second
// entry reusing an id already claimed by an earlier provider (e.g. the same
// model exposed once via a direct API provider and once via claude_code/
// codex) becomes permanently unreachable with no warning. Mirrors
// persona.LoadRegistry's existing duplicate-id rejection.
func TestLoadRegistryRejectsDuplicateIDs(t *testing.T) {
	p := writeRegistry(t, `models:
  - display: Claude Opus 4.7
    id: claude-opus-4-7
    provider: anthropic
  - display: Claude Code (Opus)
    id: claude-opus-4-7
    provider: claude_code
`)
	_, err := LoadRegistry(p)
	if err == nil {
		t.Fatal("expected error for duplicate model id, got nil")
	}
	if !strings.Contains(err.Error(), "claude-opus-4-7") {
		t.Errorf("error %q does not name the duplicated id", err)
	}
	if !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("error %q does not say \"duplicate\"", err)
	}
}
