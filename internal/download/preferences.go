package download

import (
	"database/sql"
	"errors"

	"github.com/geekjapan/JD-2J/pkg/sdk"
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

// The console accepts replayable GETs in one transaction. On a lost reply, inspect the queue.
func (e *Engine) AddPlan(principal string, x Intent, priority int, approveBy int64) (Job, error) {
	if x.Plan == nil || priority < -10 || priority > 10 {
		return Job{}, ErrState
	}
	var receipt Receipt
	var failure error
	_, err := sdk.Begin(func(k string) error {
		receipt, failure = e.accept(principal, k, x, priority, true, approveBy)
		return failure
	})
	if failure != nil {
		return Job{}, failure
	}
	if err != nil {
		return Job{}, err
	}
	return e.Get(receipt.ID)
}
