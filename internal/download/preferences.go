package download

import (
	"database/sql"
	"errors"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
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

// AddPlan persists the Core's receipt key before accepting a console transfer.
func (e *Engine) AddPlan(principal string, x Intent, priority int) (Job, error) {
	if x.Plan == nil || priority < -10 || priority > 10 {
		return Job{}, ErrState
	}
	if err := e.check(principal, x); err != nil {
		return Job{}, err
	}
	if err := e.free(x.Plan.Name); err != nil {
		return Job{}, err
	}
	if _, err := e.db.Exec(`CREATE TABLE IF NOT EXISTS console_tickets(
 id TEXT PRIMARY KEY REFERENCES operations(id), key TEXT NOT NULL UNIQUE)`); err != nil {
		return Job{}, ErrDisk
	}
	key, err := sdk.Begin(func(k string) error {
		if err := e.Reserve(principal, k, x); err != nil {
			return err
		}
		res, err := e.db.Exec(`INSERT INTO console_tickets(id,key)
    SELECT id,? FROM operations WHERE principal=? AND ticket=? AND state='reserved'`, k, principal, api.Sum([]byte(k)))
		if err != nil {
			return ErrDisk
		}
		n, err := res.RowsAffected()
		if err != nil || n != 1 {
			return ErrDisk
		}
		return nil
	})
	if err != nil {
		return Job{}, err
	}
	receipt, err := e.accept(principal, key, x, priority)
	if err != nil {
		return Job{}, err
	}
	return e.Get(receipt.ID)
}
