package store

import (
	"database/sql"
	"time"
)

// GetCLISession and SetCLISession satisfy provider.CLISessionStore
// structurally (internal/provider does not import this package).

func (s *Store) GetCLISession(convID, personaID string) (string, bool, error) {
	var id string
	err := s.db.QueryRow(
		`SELECT session_id FROM cli_sessions WHERE conversation_id=? AND persona_id=?`,
		convID, personaID).Scan(&id)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

func (s *Store) SetCLISession(convID, personaID, sessionID string) error {
	_, err := s.db.Exec(
		`INSERT INTO cli_sessions(conversation_id, persona_id, session_id, updated_at)
         VALUES(?,?,?,?)
         ON CONFLICT(conversation_id, persona_id)
         DO UPDATE SET session_id=excluded.session_id, updated_at=excluded.updated_at`,
		convID, personaID, sessionID, time.Now().Unix())
	return err
}
