package provider

// CLIOptions carries the per-send state a CLI-agent provider (claude_code,
// codex) needs: the workspace directory to run in and where to persist/
// resume its native session ID. The zero value is safe for every other
// provider — New ignores it entirely unless the resolved model's provider
// is claude_code or codex.
type CLIOptions struct {
	WorkspaceDir   string
	Sessions       CLISessionStore
	ConversationID string
	PersonaID      string
}

// CLISessionStore persists the native CLI session ID per (conversation,
// persona) pair, so a multi-turn CLI conversation resumes the CLI's own
// session instead of replaying transcript. Implemented structurally by
// *store.Store (internal/store does not import this package).
type CLISessionStore interface {
	GetCLISession(convID, personaID string) (sessionID string, ok bool, err error)
	SetCLISession(convID, personaID, sessionID string) error
}
