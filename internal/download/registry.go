package download

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

// Registry rows share the queue's private directory and synchronous SQLite commits.
type Installed struct {
	Sequence int64
	Highest  int
	Previous string
	Signed   []byte
}

func (e *Engine) Installed(ctx context.Context, slot string) (Installed, error) {
	return installed(ctx, e.db, slot)
}

type registryReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func installed(ctx context.Context, db registryReader, slot string) (Installed, error) {
	var i Installed
	err := db.QueryRowContext(ctx, "SELECT sequence, highest, previous, signed FROM installed WHERE slot=?", slot).
		Scan(&i.Sequence, &i.Highest, &i.Previous, &i.Signed)
	if errors.Is(err, sql.ErrNoRows) {
		return Installed{}, nil
	}
	if err != nil || i.Sequence < 1 || i.Highest < 1 || len(i.Signed) == 0 {
		return Installed{}, ErrDisk
	}
	return i, nil
}

// Admission describes only the candidate for this transaction, not the current package.
type Admission struct {
	Revision       int
	Signer, Retire string
}

func withheld(ctx context.Context, db registryReader, slot string, a Admission) error {
	if a.Revision < 1 || a.Signer == "" || a.Signer == a.Retire {
		return ErrState
	}
	var blocked bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM withheld WHERE slot=? AND item IN (?,?))`,
		slot, "r:"+strconv.Itoa(a.Revision), "k:"+a.Signer).Scan(&blocked); err != nil {
		return ErrDisk
	}
	if blocked {
		return api.Denied
	}
	return nil
}

// CheckAdmission avoids running the probe for a previously rejected candidate.
func (e *Engine) CheckAdmission(ctx context.Context, slot string, a Admission) error {
	return withheld(ctx, e.db, slot, a)
}

// WithholdRevision only records a decision against the version of the registry that was inspected.
func (e *Engine) WithholdRevision(ctx context.Context, slot string, prior int64, revision int) error {
	if prior < 1 || revision < 1 {
		return ErrState
	}
	result, err := e.db.ExecContext(ctx, `INSERT INTO withheld(slot,item)
		SELECT slot,? FROM installed WHERE slot=? AND sequence=?
		ON CONFLICT(slot,item) DO UPDATE SET item=excluded.item`, "r:"+strconv.Itoa(revision), slot, prior)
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

// Activate never overwrites a newer decision made while the candidate was being checked.
func (e *Engine) Activate(ctx context.Context, slot string, prior int64, next Installed, admission Admission, authorize func() error) error {
	if next.Sequence <= prior || prior < 0 || authorize == nil {
		return ErrState
	}
	// Take the exclusive lock before checking expiry so COMMIT never waits for a reader.
	tx, err := e.db.Conn(ctx)
	if err != nil {
		return ErrDisk
	}
	defer tx.Close()
	if _, err = tx.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		_ = tx.Raw(func(any) error { return driver.ErrBadConn })
		return ErrDisk
	}
	committed := false
	defer func() {
		if !committed {
			if _, err := tx.ExecContext(context.Background(), "ROLLBACK"); err != nil {
				_ = tx.Raw(func(any) error { return driver.ErrBadConn })
			}
		}
	}()
	if err := authorize(); err != nil {
		return err
	}
	if err := withheld(ctx, tx, slot, admission); err != nil {
		return err
	}
	if admission.Retire != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO withheld(slot,item) VALUES(?,?)`, slot, "k:"+admission.Retire); err != nil {
			return ErrDisk
		}
	}
	var result sql.Result
	if prior == 0 {
		result, err = tx.ExecContext(ctx, `INSERT INTO installed(slot,sequence,highest,previous,signed) VALUES(?,?,?,?,?) ON CONFLICT(slot) DO NOTHING`, slot, next.Sequence, next.Highest, next.Previous, next.Signed)
	} else {
		result, err = tx.ExecContext(ctx, `UPDATE installed SET sequence=?,highest=?,previous=?,signed=? WHERE slot=? AND sequence=? AND highest<=?`, next.Sequence, next.Highest, next.Previous, next.Signed, slot, prior, next.Highest)
	}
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
	if err := authorize(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "COMMIT"); err != nil {
		return ErrDisk
	}
	committed = true
	return nil
}
