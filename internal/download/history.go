package download

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// A window holds at most this many rows however long the history is.
const (
	ActiveRows   = 500
	FinishedRows = 50
)

// Counts covers every job, including those outside the window.
type Counts struct {
	Active    int `json:"active"`
	Running   int `json:"running"`
	Failed    int `json:"failed"`
	Complete  int `json:"complete"`
	Cancelled int `json:"cancelled"`
}

func (c *Counts) Add(state string, n int) {
	switch state {
	case "complete":
		c.Complete += n
		return
	case "cancelled":
		c.Cancelled += n
		return
	case "running":
		c.Running += n
	case "failed":
		c.Failed += n
	}
	c.Active += n
}

// Queue lists unfinished jobs in creation order, then the latest finished ones, newest first.
// Older names the last finished row when earlier ones exist.
type Queue struct {
	Jobs   []Job  `json:"jobs"`
	Counts Counts `json:"counts"`
	Older  string `json:"older"`
}

// Page continues the finished jobs of a Queue, newest first.
type Page struct {
	Jobs  []Job  `json:"jobs"`
	Older string `json:"older"`
}

func (j Job) Finished() bool { return j.State == "complete" || j.State == "cancelled" }

const (
	unfinished = "state NOT IN ('cancelled','complete')"
	finished   = "state IN ('cancelled','complete')"
	finishedAt = "COALESCE(finished,created)"
)

// The version stays 3 because released clients can open and change the result. Triggers keep the time
// and the counts right when they do. Jobs that finished before this step are ordered by creation time.
const historySchema = `
ALTER TABLE jobs ADD COLUMN finished INTEGER;
CREATE INDEX jobs_finished ON jobs(` + finishedAt + `,id) WHERE ` + finished + `;
CREATE TABLE tally(state TEXT PRIMARY KEY, total INTEGER NOT NULL);
INSERT INTO tally SELECT state,count(*) FROM jobs GROUP BY state;
CREATE TRIGGER job_added AFTER INSERT ON jobs BEGIN
 INSERT INTO tally VALUES(NEW.state,1) ON CONFLICT(state) DO UPDATE SET total=total+1;
END;
CREATE TRIGGER job_moved AFTER UPDATE OF state ON jobs WHEN NEW.state<>OLD.state BEGIN
 UPDATE tally SET total=total-1 WHERE state=OLD.state;
 INSERT INTO tally VALUES(NEW.state,1) ON CONFLICT(state) DO UPDATE SET total=total+1;
END;
CREATE TRIGGER job_finished AFTER UPDATE OF state ON jobs WHEN NEW.state<>OLD.state AND NEW.` + finished + ` BEGIN
 UPDATE jobs SET finished=CAST(unixepoch('subsec')*1000 AS INTEGER)*1000000 WHERE id=NEW.id;
END;`

// prepareHistory runs on every Open, so like other reads it must not miss the gaps between a worker's commits.
func (e *Engine) prepareHistory() error { return e.patient(e.addHistory) }

func (e *Engine) addHistory() error {
	const ready = "SELECT count(*) FROM sqlite_master WHERE type='index' AND name='jobs_finished'"
	var n int
	if err := e.db.QueryRow(ready).Scan(&n); err != nil {
		return storageFault("inspect history", err)
	}
	if n == 1 {
		return nil
	}
	tx, err := e.beginWrite()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Another process may have finished the same step while this one waited.
	if err = tx.QueryRow(ready).Scan(&n); err != nil {
		return storageFault("inspect history", err)
	}
	if n == 1 {
		return nil
	}
	if _, err = tx.Exec(historySchema); err != nil {
		return storageFault("prepare history", err)
	}
	if err = tx.Commit(); err != nil {
		return storageFault("commit", err)
	}
	return nil
}

// When more jobs wait than fit, keep the ones being worked on, then those a person has to act on.
const activeQuery = jobColumns + `WHERE id IN (SELECT id FROM jobs INDEXED BY active_name WHERE ` + unfinished + `
 ORDER BY CASE WHEN state IN ('running','publishing','pausing','cancelling') THEN 0 WHEN state IN ('failed','paused') THEN 1 ELSE 2 END,
 priority DESC,created,id LIMIT ?) ORDER BY created,id`

const (
	finishedQuery = jobColumns + "INDEXED BY jobs_finished WHERE " + finished
	newestFirst   = " ORDER BY " + finishedAt + " DESC,id DESC LIMIT ?"
	recentQuery   = finishedQuery + newestFirst
	// The first bound looks redundant, but SQLite seeks an expression index only through a plain comparison.
	olderQuery = finishedQuery + " AND " + finishedAt + "<=?1 AND (" + finishedAt + ",id)<(?1,?2)" + newestFirst
)

// Queue reads the window and the counts from one snapshot, so a job that ends meanwhile appears once.
func (e *Engine) Queue() (q Queue, err error) {
	err = e.read(func(db *sql.DB) error {
		q, err = window(db)
		return err
	})
	return q, err
}

func window(db *sql.DB) (Queue, error) {
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Queue{}, storageFault("begin", err)
	}
	defer tx.Rollback()
	var q Queue
	if q.Counts, err = count(tx); err != nil {
		return Queue{}, err
	}
	if q.Jobs, err = collect(tx.Query(activeQuery, ActiveRows)); err != nil {
		return Queue{}, err
	}
	recent, err := page(tx.Query(recentQuery, FinishedRows+1))
	q.Jobs, q.Older = append(q.Jobs, recent.Jobs...), recent.Older
	return q, err
}

// Older returns the finished jobs that ended before ID. An unknown or unfinished ID is ErrState.
func (e *Engine) Older(id string) (p Page, err error) {
	err = e.read(func(db *sql.DB) error {
		p, err = older(db, id)
		return err
	})
	return p, err
}

func older(db *sql.DB, id string) (Page, error) {
	var at int64
	err := db.QueryRow("SELECT "+finishedAt+" FROM jobs WHERE id=? AND "+finished, id).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return Page{}, ErrState
	}
	if err != nil {
		return Page{}, storageFault("read job", err)
	}
	return page(db.Query(olderQuery, at, id, FinishedRows+1))
}

func count(tx *sql.Tx) (c Counts, err error) {
	rows, err := tx.Query("SELECT state,total FROM tally")
	if err != nil {
		return c, storageFault("count jobs", err)
	}
	defer rows.Close()
	for rows.Next() {
		var state string
		var n int
		if err = rows.Scan(&state, &n); err != nil {
			return c, storageFault("count jobs", err)
		}
		c.Add(state, n)
	}
	if err = rows.Err(); err != nil {
		return c, storageFault("count jobs", err)
	}
	return c, nil
}

func page(rows *sql.Rows, err error) (Page, error) {
	jobs, err := collect(rows, err)
	p := Page{Jobs: jobs}
	if len(jobs) > FinishedRows {
		p.Jobs = jobs[:FinishedRows]
		p.Older = p.Jobs[FinishedRows-1].ID
	}
	return p, err
}

func collect(rows *sql.Rows, err error) ([]Job, error) {
	if err != nil {
		return nil, ErrDisk
	}
	defer rows.Close()
	jobs := []Job{}
	for rows.Next() {
		j, err := scan(rows)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	if rows.Err() != nil {
		return nil, ErrDisk
	}
	return jobs, nil
}

// sweep removes working files left by jobs that ended just before a stop. It looks up the files that
// exist instead of asking for the files of every finished job. Files without a job stay untouched.
func (e *Engine) sweep() error {
	d, err := e.root.Open(privateDir)
	if err != nil {
		return ErrDisk
	}
	names, err := d.Readdirnames(-1)
	if errors.Join(err, d.Close()) != nil {
		return ErrDisk
	}
	for _, name := range names {
		id, ok := strings.CutSuffix(strings.TrimSuffix(name, ".verified"), ".part")
		if !ok {
			continue
		}
		var found int
		err := e.db.QueryRow("SELECT 1 FROM jobs WHERE id=? AND "+finished, id).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return storageFault("read job", err)
		}
		if err = e.discard(id); err != nil {
			return err
		}
	}
	return nil
}
