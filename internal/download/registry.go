package download

import (
	"context"
	"database/sql"
	"errors"
)

// Registry rows share the queue's private directory and synchronous SQLite commits.
type Installed struct {
	Sequence int64
	Highest  int
	Previous string
	Signed   []byte
}

func (e *Engine) Installed(ctx context.Context, slot string) (Installed, error) {
	if _, err := e.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS installed(
		slot TEXT PRIMARY KEY, sequence INTEGER NOT NULL CHECK(sequence>0),
		highest INTEGER NOT NULL CHECK(highest>0), previous TEXT NOT NULL,
		signed BLOB NOT NULL CHECK(length(signed) BETWEEN 1 AND 1048704))`); err != nil {
		return Installed{}, ErrDisk
	}
	var i Installed
	err := e.db.QueryRowContext(ctx, "SELECT sequence, highest, previous, signed FROM installed WHERE slot=?", slot).
		Scan(&i.Sequence, &i.Highest, &i.Previous, &i.Signed)
	if errors.Is(err, sql.ErrNoRows) {
		return Installed{}, nil
	}
	if err != nil || i.Sequence < 1 || i.Highest < 1 || len(i.Signed) == 0 {
		return Installed{}, ErrDisk
	}
	return i, nil
}

// Activate never overwrites a newer decision made while the candidate was being checked.
func (e *Engine) Activate(ctx context.Context, slot string, prior int64, next Installed) error {
	if next.Sequence <= prior {
		return ErrState
	}
	result, err := e.db.ExecContext(ctx, `INSERT INTO installed(slot,sequence,highest,previous,signed) VALUES(?,?,?,?,?)
	ON CONFLICT(slot) DO UPDATE SET sequence=excluded.sequence,highest=excluded.highest,
	previous=excluded.previous,signed=excluded.signed WHERE installed.sequence=? AND installed.highest<=excluded.highest`,
		slot, next.Sequence, next.Highest, next.Previous, next.Signed, prior)
	if err != nil {
		return ErrDisk
	}
	n, err := result.RowsAffected()
	if err != nil {
		return ErrDisk
	}
	if n != 1 {
		return ErrState
	}
	return nil
}
