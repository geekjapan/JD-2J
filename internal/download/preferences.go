package download

import (
	"database/sql"
	"errors"
)

// Console settings share the private queue's permissions and transaction handling.
func (e *Engine) ConsoleSettings() ([]byte, error) {
	if _, err := e.db.Exec(`CREATE TABLE IF NOT EXISTS console(
		id INTEGER PRIMARY KEY CHECK(id=1), config BLOB NOT NULL CHECK(length(config)<=65536))`); err != nil {
		return nil, ErrDisk
	}
	var raw []byte
	err := e.db.QueryRow("SELECT config FROM console WHERE id=1").Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || len(raw) == 0 || len(raw) > 65536 {
		return nil, ErrDisk
	}
	return raw, nil
}

func (e *Engine) SaveConsoleSettings(raw []byte) error {
	if len(raw) == 0 || len(raw) > 65536 {
		return ErrState
	}
	if _, err := e.db.Exec(`INSERT INTO console(id,config) VALUES(1,?)
		ON CONFLICT(id) DO UPDATE SET config=excluded.config`, raw); err != nil {
		return ErrDisk
	}
	return nil
}
