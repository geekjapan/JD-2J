package download

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/geekjapan/JD-2J/internal/filename"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

type Options struct {
	Jobs, Connections, Retries int
	BytesPerSecond             int64
	RequireFresh               bool
	FixtureOrigin              string
	FixtureRoots               *x509.CertPool
	Timeout                    time.Duration
	Authority                  Authority
}

type Job struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Priority int    `json:"priority"`
	Parts    int    `json:"parts"`
	Total    int64  `json:"total"`
	Received int64  `json:"received"`
	SHA256   string `json:"sha256,omitempty"`
	Failure  string `json:"error,omitempty"`
	Retries  int    `json:"retries"`
}

type Engine struct {
	*storage
	db        *sql.DB
	reads     *sql.DB
	snapshots atomic.Bool
	opt       Options
	client    *http.Client
	slots     chan struct{}
	next      chan struct{}
	running   chan struct{}
	added     chan struct{}
	limiter   limiter
	buffers   buffers
	writes    writes
	busy      atomic.Int32 // Jobs that may still change something.
	ending    atomic.Int32 // Jobs that will soon publish.
	fault     func(string) error
	wrapStage func(*os.File) stage
}

const schema = `
CREATE TABLE IF NOT EXISTS jobs(
 id TEXT PRIMARY KEY, name TEXT NOT NULL, url TEXT NOT NULL, expected TEXT NOT NULL, size INTEGER,
 priority INTEGER NOT NULL, parts INTEGER NOT NULL, state TEXT NOT NULL, created INTEGER NOT NULL,
 total INTEGER NOT NULL DEFAULT -1, source TEXT NOT NULL DEFAULT '', etag TEXT NOT NULL DEFAULT '',
 sha TEXT NOT NULL DEFAULT '', failure TEXT NOT NULL DEFAULT '', retries INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX IF NOT EXISTS active_name ON jobs(name)
 WHERE state NOT IN ('cancelled','complete');
CREATE TABLE IF NOT EXISTS blocks(
 id TEXT NOT NULL REFERENCES jobs(id), start INTEGER NOT NULL, end INTEGER NOT NULL, digest TEXT NOT NULL,
 PRIMARY KEY(id,start), CHECK(0<=start AND start<end)
);
CREATE TABLE IF NOT EXISTS operations(
 principal TEXT NOT NULL, ticket TEXT NOT NULL, id TEXT NOT NULL UNIQUE, intent BLOB NOT NULL,
 state TEXT NOT NULL, attempt INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(principal,ticket)
);
CREATE TABLE IF NOT EXISTS installed(
 slot TEXT PRIMARY KEY, sequence INTEGER NOT NULL CHECK(sequence>0),
 highest INTEGER NOT NULL CHECK(highest>0), previous TEXT NOT NULL,
 signed BLOB NOT NULL CHECK(length(signed) BETWEEN 1 AND 1048704));
CREATE TABLE IF NOT EXISTS withheld(
 slot TEXT NOT NULL, item TEXT NOT NULL,
 PRIMARY KEY(slot,item)
);
PRAGMA user_version=3;`

const schemaVersion = 3

// refuseNewer looks at the version without locks or side files. Opening a WAL database to write folds the log into it,
// even if nothing is written, and storage without shared memory leaves no way to read the log through SQLite.
func (s *storage) refuseNewer() error {
	// A running daemon moves its log into the main file, so look at the log first.
	if log, err := s.root.Open(filepath.Join(privateDir, "queue.db-wal")); err == nil {
		v := loggedVersion(bufio.NewReader(log))
		log.Close()
		if err = supported(v); err != nil {
			return err
		}
	}
	// Leave the main file to SQLite. Closing another descriptor for it can release the locks of this process.
	c, err := s.connect("queue.db", "?immutable=1")
	if err != nil {
		return nil
	}
	db := sql.OpenDB(c)
	defer db.Close()
	if _, err = userVersion(db); errors.Is(err, ErrVersion) {
		return err
	}
	return nil
}

// loggedVersion returns the schema version in the last commit of a write-ahead log, or 0 if the log has none.
// See https://www.sqlite.org/fileformat2.html#the_write_ahead_log
func loggedVersion(log io.Reader) int {
	var head [32]byte
	if _, err := io.ReadFull(log, head[:]); err != nil {
		return 0
	}
	var order binary.ByteOrder
	switch binary.BigEndian.Uint32(head[:]) {
	case 0x377f0682:
		order = binary.LittleEndian
	case 0x377f0683:
		order = binary.BigEndian
	default:
		return 0
	}
	size := binary.BigEndian.Uint32(head[8:])
	if size < 512 || size > 65536 || size&(size-1) != 0 {
		return 0
	}
	var x, y uint32
	matches := func(sum []byte, parts ...[]byte) bool {
		for _, p := range parts {
			for ; len(p) > 0; p = p[8:] {
				x += order.Uint32(p) + y
				y += order.Uint32(p[4:]) + x
			}
		}
		return x == binary.BigEndian.Uint32(sum) && y == binary.BigEndian.Uint32(sum[4:])
	}
	if !matches(head[24:], head[:24]) {
		return 0
	}
	var written, committed int32
	frame := make([]byte, 24+size)
	for {
		if _, err := io.ReadFull(log, frame); err != nil {
			break
		}
		// Frames that an earlier use of the file left behind have another salt.
		if !bytes.Equal(frame[8:16], head[16:24]) || !matches(frame[16:], frame[:8], frame[24:]) {
			break
		}
		if binary.BigEndian.Uint32(frame) == 1 {
			written = int32(binary.BigEndian.Uint32(frame[24+60:]))
		}
		if binary.BigEndian.Uint32(frame[4:]) != 0 {
			committed = written
		}
	}
	return int(committed)
}

func userVersion(db *sql.DB) (v int, err error) {
	if err = db.QueryRow("PRAGMA user_version").Scan(&v); err == nil {
		err = supported(v)
	}
	return v, err
}

func supported(v int) error {
	if v > schemaVersion {
		return fmt.Errorf("queue schema %d, supported up to %d: %w", v, schemaVersion, ErrVersion)
	}
	return nil
}

func (s *storage) checkPrivate(file string) error {
	name := filepath.Join(privateDir, file)
	for attempt := 0; ; attempt++ {
		err := s.privateFile(name)
		if err == nil || file != "queue.db" && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if errors.Is(err, ErrName) {
			return err
		}
		// A journal may be busy, unlinked or replaced while a different worker commits.
		if attempt == 5 || !strings.HasPrefix(file, "queue.db-") {
			return ErrDisk
		}
		time.Sleep(time.Millisecond << attempt)
	}
}

func Open(dir string, opt Options) (*Engine, error) {
	if opt.Jobs == 0 {
		opt.Jobs = 2
	}
	if opt.Connections == 0 {
		opt.Connections = 4
	}
	if opt.Timeout == 0 {
		opt.Timeout = 24 * time.Hour
	}
	if opt.Jobs < 1 || opt.Jobs > 32 || opt.Connections < 1 || opt.Connections > 32 || opt.BytesPerSecond < 0 || opt.Retries < 0 || opt.Retries > 10 || opt.Timeout < 0 {
		return nil, ErrState
	}
	s, err := openStorage(dir, opt.RequireFresh)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			s.root.Close()
		}
	}()
	skipAtime(s.root)
	dbPath := filepath.Join(privateDir, "queue.db")
	for _, file := range []string{"queue.db", "control.lock", "worker.lock"} {
		f, createErr := s.root.OpenFile(filepath.Join(privateDir, file), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if createErr == nil {
			if f.Close() != nil {
				return nil, ErrDisk
			}
		} else if !errors.Is(createErr, fs.ErrExist) {
			return nil, ErrDisk
		}
	}
	for _, name := range []string{"queue.db", "queue.db-journal", "queue.db-wal", "queue.db-shm", "worker.lock", "control.lock"} {
		if err = s.checkPrivate(name); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	// The writable connection below reads the version again.
	if err = s.refuseNewer(); err != nil {
		return nil, err
	}
	// All Begin calls are writers. Acquire the reader barrier before validating deadlines.
	const options = "?_txlock=exclusive&_pragma=synchronous(FULL)&_pragma=foreign_keys(ON)&_pragma="
	base, err := s.connect("queue.db", options+"busy_timeout(5000)")
	alone, ae := s.connect("queue.db", options+"locking_mode(EXCLUSIVE)")
	if err != nil || ae != nil {
		return nil, ErrDisk
	}
	queue := connector{base, alone}
	e := &Engine{storage: s, db: sql.OpenDB(queue), reads: sql.OpenDB(queue), opt: opt, client: opt.directClient(nil), slots: make(chan struct{}, opt.Connections), next: make(chan struct{}, 1), running: make(chan struct{}, opt.Jobs), added: make(chan struct{}, 1), limiter: limiter{rate: opt.BytesPerSecond},
		buffers: buffers{used: make(chan struct{}, opt.Connections+spareBuffers)},
		writes:  writes{turn: make(chan struct{}, 1), hurry: make(chan struct{}, 1)},
	}
	db := e.db
	defer func() {
		if !ok {
			db.Close()
			e.reads.Close()
		}
	}()
	db.SetMaxOpenConns(1)
	e.reads.SetMaxOpenConns(2)
	var v int
	err = e.patient(func() (err error) {
		v, err = userVersion(db)
		return err
	})
	if errors.Is(err, ErrVersion) {
		return nil, err
	}
	if err != nil {
		return nil, ErrDisk
	}
	if v < 0 {
		return nil, ErrState
	}
	if v < schemaVersion {
		if _, err = db.Exec("BEGIN IMMEDIATE;" + schema + "COMMIT;"); err != nil {
			return nil, ErrDisk
		}
	}
	if err = s.checkPrivate("queue.db"); err != nil {
		return nil, err
	}
	named, err := os.Lstat(filepath.Join(s.dir, dbPath))
	actual, ae := s.root.Lstat(dbPath)
	if err != nil || ae != nil || !os.SameFile(actual, named) {
		return nil, ErrName
	}
	if err = e.prepareHistory(); err != nil {
		return nil, err
	}
	ok = true
	return e, nil
}

func (s *storage) connect(file, options string) (driver.Connector, error) {
	path := filepath.ToSlash(filepath.Join(s.dir, privateDir, file))
	if runtime.GOOS == "windows" {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path}
	return sqlite.NewConnector(u.String() + options)
}

type connector struct {
	driver.Connector
	alone driver.Connector // Keeps every other process out.
}

// Connect leaves a write-ahead log to the daemon that chose it. If the storage has no shared memory for one, as
// after a move of a killed daemon's queue, it returns the queue to the rollback journal. SQLite reads a log
// without shared memory only while no other process has the queue open.
func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := journaled(ctx, c.Connector, false)
	if !memoryFault(err) {
		return conn, err
	}
	// Two such connections would block each other for as long as they wait, so close each one before a retry.
	undo := whileBusy(func() error {
		conn, err := journaled(ctx, c.alone, true)
		if err != nil {
			return err
		}
		return conn.Close()
	})
	if undo != nil {
		return nil, err
	}
	return journaled(ctx, c.Connector, false)
}

func memoryFault(err error) bool {
	var cause *sqlite.Error
	if !errors.As(err, &cause) {
		return false
	}
	switch cause.Code() {
	case sqlite3.SQLITE_IOERR_SHMOPEN, sqlite3.SQLITE_IOERR_SHMSIZE, sqlite3.SQLITE_IOERR_SHMLOCK, sqlite3.SQLITE_IOERR_SHMMAP:
		return true
	}
	// The reason, where SQLite knows one, is in the higher bits.
	return cause.Code()&255 == sqlite3.SQLITE_CANTOPEN
}

// journaled applies the rollback journal, which belongs to a connection, and replaces a log only if asked to.
func journaled(ctx context.Context, c driver.Connector, replace bool) (driver.Conn, error) {
	conn, err := c.Connect(ctx)
	if err != nil {
		return nil, err
	}
	mode, err := pragma(ctx, conn, "journal_mode")
	if err == nil && (mode != "wal" || replace) {
		mode, err = pragma(ctx, conn, "journal_mode=TRUNCATE")
		if err == nil && mode != "truncate" {
			err = ErrDisk
		}
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func pragma(ctx context.Context, conn driver.Conn, text string) (string, error) {
	rows, err := conn.(driver.QueryerContext).QueryContext(ctx, "PRAGMA "+text, nil)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	value := make([]driver.Value, 1)
	if err = rows.Next(value); err != nil {
		return "", err
	}
	return fmt.Sprint(value[0]), nil
}

// shareReads gives readers the last commit while the next one is written. Under a rollback journal each commit
// locks them out for five flushes. If the format cannot change, readers wait as before.
func (e *Engine) shareReads() error {
	if e.dropJournal() && e.setJournal("wal") == nil {
		e.reads.SetMaxIdleConns(2)
		e.snapshots.Store(true)
		return nil
	}
	err := e.setJournal("truncate")
	if err != nil {
		// A connection that has begun to use a log keeps asking for shared memory. Connect does without it.
		e.db.SetMaxIdleConns(-1)
		e.db.SetMaxIdleConns(1)
		err = e.setJournal("truncate")
	}
	return err
}

// sharesMemory writes to a log beside the queue. SQLite first asks for shared memory after the change of format has
// committed, and from then on no process can open the queue on storage that refuses it.
func (e *Engine) sharesMemory() bool {
	const file = "probe.db"
	path := filepath.Join(privateDir, file)
	remove := func() {
		for _, suffix := range []string{"-shm", "-wal", "-journal", ""} {
			_ = e.root.Remove(path + suffix)
		}
	}
	remove()
	defer remove()
	f, err := e.root.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil || f.Close() != nil {
		return false
	}
	base, err := e.connect(file, "?_pragma=synchronous(OFF)")
	if err != nil {
		return false
	}
	db := sql.OpenDB(base)
	defer db.Close()
	db.SetMaxOpenConns(1)
	var mode string
	if db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode) != nil || mode != "wal" {
		return false
	}
	_, err = db.Exec("CREATE TABLE probe(id)")
	return err == nil
}

// dropJournal reports whether the storage can hold a write-ahead log and the change to it can commit, which SQLite
// does by removing the journal. Windows refuses that while another process that has written to the queue has it
// open. After a failed change, processes that open the queue fail until the journal is rolled back, so try while
// it is empty.
func (e *Engine) dropJournal() bool {
	tx, err := e.beginWrite()
	if err != nil {
		return false
	}
	defer tx.Rollback()
	var mode string
	if err = tx.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode == "wal" {
		return err == nil
	}
	if !e.sharesMemory() {
		return false
	}
	// SQLite removes the journal of the old mode here, and ignores a failure.
	if tx.QueryRow("PRAGMA journal_mode=DELETE").Scan(&mode) != nil {
		return false
	}
	_, err = e.root.Lstat(filepath.Join(privateDir, "queue.db-journal"))
	return errors.Is(err, fs.ErrNotExist)
}

// setJournal changes the format and checks it. After a failure the connection can report the format it was
// asked for, so only the answer after an access to the file counts. Setting "truncate" undoes a failed change.
func (e *Engine) setJournal(want string) error {
	var mode string
	err := whileBusy(func() error { return e.db.QueryRow("PRAGMA journal_mode=" + want).Scan(&mode) })
	if err != nil {
		return storageFault("journal", err)
	}
	var v int
	if err = e.db.QueryRow("PRAGMA user_version").Scan(&v); err == nil {
		err = e.db.QueryRow("PRAGMA journal_mode").Scan(&mode)
	}
	if err != nil || mode != want {
		return storageFault("journal", err)
	}
	return nil
}

// restoreJournal puts the queue back into the format that released versions use. If another process still
// reads it, the log stays and the next daemon to stop removes it. Commits are durable in both formats.
func (e *Engine) restoreJournal() {
	if !e.snapshots.Swap(false) {
		return
	}
	e.reads.SetMaxIdleConns(-1)
	var mode string
	_ = e.db.QueryRow("PRAGMA journal_mode=TRUNCATE").Scan(&mode)
}

// read runs a query on the snapshot connections of a running daemon, or on the writer's connection.
func (e *Engine) read(query func(*sql.DB) error) error {
	if e.snapshots.Load() {
		return query(e.reads)
	}
	return e.patient(func() error { return query(e.db) })
}

// patient asks the workers of every process to pause if a read has to wait. SQLite only polls for the lock,
// at most ten times a second, while workers release it for about a millisecond between commits.
func (e *Engine) patient(read func() error) error {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	timer := time.AfterFunc(50*time.Millisecond, func() {
		defer close(done)
		if f, err := e.controlLock(ctx); err == nil {
			<-ctx.Done()
			f.Close()
		}
	})
	defer func() {
		cancel()
		if !timer.Stop() {
			<-done
		}
	}()
	return read()
}

func (opt Options) directClient(confirmed *url.URL) *http.Client {
	return network.Client(network.Policy{
		FixtureOrigin: opt.FixtureOrigin, FixtureRoots: opt.FixtureRoots,
		MaxConnections: opt.Connections, Confirmed: confirmed,
	})
}

func (e *Engine) Close() error {
	e.client.CloseIdleConnections()
	return errors.Join(e.reads.Close(), e.db.Close(), e.root.Close())
}

// A confirmed direct transfer remains origin-bound across process restarts.
const confirmedURL = "jd2j:confirmed:"

func (e *Engine) Add(spec Spec) (Job, error) {
	return e.add(spec, 0)
}

func (e *Engine) AddConfirmed(spec Spec, approveBy int64) (Job, error) {
	if approveBy <= 0 {
		return Job{}, api.Expired
	}
	return e.add(spec, approveBy)
}

func (e *Engine) add(spec Spec, approveBy int64) (Job, error) {
	if err := spec.Validate(); err != nil {
		return Job{}, err
	}
	if err := e.free(spec.Name); err != nil {
		return Job{}, err
	}
	if spec.Parts == 0 {
		spec.Parts = 1
	}
	id := rand.Text()
	if approveBy != 0 {
		tx, err := e.beginWrite()
		if err != nil {
			return Job{}, ErrDisk
		}
		defer tx.Rollback()
		spec.URL = confirmedURL + spec.URL
		if err := enqueue(tx, id, spec); err != nil {
			return Job{}, err
		}
		if time.Now().UnixMilli() >= approveBy {
			return Job{}, api.Expired
		}
		if tx.Commit() != nil {
			return Job{}, ErrDisk
		}
	} else if err := enqueue(e.db, id, spec); err != nil {
		return Job{}, err
	}
	e.wake()
	return e.Get(id)
}

// wake starts a new job without waiting for the next poll, which still finds jobs added by other processes.
func (e *Engine) wake() {
	select {
	case e.added <- struct{}{}:
	default:
	}
}

func enqueue(db interface {
	Exec(string, ...any) (sql.Result, error)
}, id string, spec Spec) error {
	r, err := db.Exec(`INSERT INTO jobs(id,name,url,expected,size,priority,parts,state,created)
 VALUES(?,?,?,?,?,?,?,'queued',?) ON CONFLICT DO NOTHING`, id, spec.Name, spec.URL, strings.ToLower(spec.SHA256), spec.Size, spec.Priority, spec.Parts, time.Now().UnixNano())
	if err != nil {
		return ErrDisk
	}
	n, err := r.RowsAffected()
	if err != nil {
		return ErrDisk
	}
	if n != 1 {
		return ErrCollision
	}
	return nil
}

const jobColumns = `SELECT id,name,state,priority,parts,total,
 CASE WHEN state='complete' THEN total ELSE COALESCE((SELECT sum(end-start) FROM blocks b WHERE b.id=jobs.id),0) END,
 sha,failure,retries,
 CASE WHEN url='` + acceptedPlan + `' AND state IN ('queued','paused','failed')
 THEN (SELECT intent FROM operations o WHERE o.id=jobs.id) END FROM jobs `

func scan(row interface{ Scan(...any) error }) (Job, error) {
	var j Job
	var data []byte
	err := row.Scan(&j.ID, &j.Name, &j.State, &j.Priority, &j.Parts, &j.Total, &j.Received, &j.SHA256, &j.Failure, &j.Retries, &data)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Job{}, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrState
	}
	if err != nil {
		return Job{}, storageFault("read job", err)
	}
	if data != nil {
		x, err := api.Decode[Intent](data)
		if err == nil && x.Plan != nil && x.Plan.ExpiresMS <= time.Now().UnixMilli() {
			j.Failure = api.Expired.Error()
		}
	}
	return j, nil
}

func (e *Engine) Get(id string) (j Job, err error) {
	err = e.read(func(db *sql.DB) error {
		j, err = scan(db.QueryRow(jobColumns+"WHERE id=?", id))
		return err
	})
	return j, err
}

func (e *Engine) List() (jobs []Job, err error) {
	err = e.read(func(db *sql.DB) error {
		jobs, err = collect(db.Query(jobColumns + "ORDER BY created,id"))
		return err
	})
	return jobs, err
}

func (e *Engine) change(query string, args ...any) error {
	return e.changeContext(context.Background(), query, args...)
}

func (e *Engine) changeContext(ctx context.Context, query string, args ...any) error {
	return e.write(ctx, urgent, query, args...)
}

// writes gathers the changes of all jobs for one commit.
type writes struct {
	mu    sync.Mutex
	queue []*write
	turn  chan struct{}
	hurry chan struct{}
	ended time.Time
	took  time.Duration
}

type write struct {
	ctx    context.Context
	query  string
	args   []any
	urgent bool
	done   chan error
}

// A commit costs several flushes whatever its size, so changes that hold up nothing wait this long for others.
const commitEvery = 200 * time.Millisecond

var urgent = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// write returns once the change is durable. ErrState means that it matched no row.
func (e *Engine) write(ctx context.Context, now <-chan struct{}, query string, args ...any) error {
	return e.settle(e.enlist(ctx, query, args...), now)
}

// enlist adds a change to the next commit. A change enlisted later is never durable before it.
func (e *Engine) enlist(ctx context.Context, query string, args ...any) *write {
	w := &write{ctx: ctx, query: query, args: args, done: make(chan error, 1)}
	e.writes.mu.Lock()
	defer e.writes.mu.Unlock()
	e.writes.queue = append(e.writes.queue, w)
	return w
}

// settle waits for the commit of w, and makes it if no other caller does. Closing now makes w urgent, because
// something waits for it.
func (e *Engine) settle(w *write, now <-chan struct{}) error {
	q, stop := &e.writes, w.ctx.Done()
	hasten := func() {
		now = nil
		q.hasten(w)
	}
	for mine := false; !mine; {
		select {
		case err := <-w.done:
			return err
		case q.turn <- struct{}{}:
			mine = true
		case <-now:
			hasten()
		case <-stop:
			stop = nil
			if q.withdraw(w) {
				return context.Cause(w.ctx)
			}
		}
	}
	defer func() { <-q.turn }()
	select {
	case err := <-w.done:
		return err // The commit before this turn included the change.
	default:
	}
	timer := time.NewTimer(time.Until(q.ended.Add(commitEvery)))
	defer timer.Stop()
	held := false
	for waiting := true; waiting && !q.pressing(); {
		select {
		case <-now:
			hasten()
		case <-q.hurry: // It may be left from a change that is already durable.
		case <-stop:
			waiting = false
		case <-timer.C:
			// A job that ends needs a commit of its own, which would have to wait for this one. Let it take these along.
			waiting = !held && e.ending.Load() > 0
			held = true
			timer.Reset(commitEvery)
		}
	}
	// Jobs that work in step share their commits after a short rest.
	if e.busy.Load() > 1 {
		time.Sleep(min(q.took, commitEvery) / 8)
	}
	e.commit(w)
	return <-w.done
}

// hasten makes w urgent, because something waits for it.
func (q *writes) hasten(w *write) {
	q.mu.Lock()
	w.urgent = true
	q.mu.Unlock()
	select {
	case q.hurry <- struct{}{}:
	default:
	}
}

func (q *writes) pressing() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.ContainsFunc(q.queue, func(w *write) bool { return w.urgent })
}

// withdraw reports whether no commit had taken the change yet.
func (q *writes) withdraw(w *write) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	i := slices.Index(q.queue, w)
	if i >= 0 {
		q.queue = slices.Delete(q.queue, i, i+1)
	}
	return i >= 0
}

// commit records what has gathered by the time that the control requests let it begin. The caller holds the turn of
// the writes. If its change w is cancelled before that, the others stay for the next caller.
func (e *Engine) commit(w *write) {
	q := &e.writes
	tx, err := e.turn(w.ctx)
	if err != nil && w.ctx.Err() != nil && errors.Is(err, w.ctx.Err()) {
		q.withdraw(w)
		w.done <- context.Cause(w.ctx)
		return
	}
	q.mu.Lock()
	queue := q.queue
	q.queue = nil
	q.mu.Unlock()
	results := make([]error, len(queue))
	if err == nil {
		start := time.Now()
		err = e.apply(tx, queue, results)
		q.ended = time.Now()
		q.took = q.ended.Sub(start)
	}
	for i, w := range queue {
		if err != nil {
			results[i] = err
		}
		w.done <- results[i]
	}
}

func (e *Engine) apply(tx *sql.Tx, queue []*write, results []error) error {
	defer tx.Rollback()
	for i, w := range queue {
		if w.ctx.Err() != nil {
			results[i] = context.Cause(w.ctx)
			continue
		}
		r, err := tx.Exec(w.query, w.args...)
		if err != nil {
			return ErrDisk
		}
		if n, err := r.RowsAffected(); err != nil {
			return ErrDisk
		} else if n == 0 {
			results[i] = ErrState
		}
	}
	if e.point("before-commit") != nil || tx.Commit() != nil {
		return ErrDisk
	}
	return nil
}

// turn starts a worker's write behind the control requests that came first. It keeps their signal while SQLite
// polls for the end of the commit before it, and releases it before the flushes of its own.
// Only the next worker of this process waits for the signal. The others wait here without a time limit, since
// their number times one slow commit can exceed the limit for control requests.
func (e *Engine) turn(ctx context.Context) (*sql.Tx, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case e.next <- struct{}{}:
	}
	defer func() { <-e.next }()
	f, err := e.controlLock(ctx)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return e.beginWrite()
}

func queryError(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return context.Cause(ctx)
	}
	return ErrDisk
}

func storageFault(stage string, err error) error {
	var cause *sqlite.Error
	if errors.As(err, &cause) {
		return fmt.Errorf("%s (sqlite %d): %w", stage, cause.Code(), ErrDisk)
	}
	return fmt.Errorf("%s: %w", stage, ErrDisk)
}

// Retry only acquiring the writer lock. Never replay a statement or a commit.
func (e *Engine) beginWrite() (tx *sql.Tx, err error) {
	err = whileBusy(func() error {
		tx, err = e.db.Begin()
		return err
	})
	if err != nil {
		return nil, storageFault("begin", err)
	}
	return tx, nil
}

func whileBusy(try func() error) error {
	end := time.Now().Add(6 * time.Second)
	for delay := 8 * time.Millisecond; ; delay = min(2*delay, 250*time.Millisecond) {
		err := try()
		var cause *sqlite.Error
		if err == nil || !errors.As(err, &cause) || cause.Code()&255 != sqlite3.SQLITE_BUSY || time.Now().After(end) {
			return err
		}
		time.Sleep(delay)
	}
}

func (e *Engine) Control(id, action string) (Job, error) {
	var expr string
	switch action {
	case "pause":
		expr = `SET state=CASE state WHEN 'running' THEN 'pausing' WHEN 'queued' THEN 'paused' ELSE state END WHERE id=? AND state IN ('queued','running','pausing','paused')`
	case "cancel":
		expr = `SET state=CASE WHEN state IN ('running','pausing','cancelling') THEN 'cancelling' ELSE 'cancelled' END WHERE id=? AND state NOT IN ('publishing','complete')`
	case "resume":
		expr = `SET state='queued',failure='',retries=0 WHERE id=? AND state IN ('paused','failed','queued')`
	default:
		return Job{}, ErrState
	}
	return e.control(id, action, expr)
}

func (e *Engine) control(id, action, expr string) (Job, error) {
	request, err := e.controlLock(context.Background())
	if err != nil {
		return Job{}, err
	}
	defer request.Close()
	tx, err := e.beginWrite()
	if err != nil {
		return Job{}, err
	}
	defer tx.Rollback()
	r, err := tx.Exec("UPDATE jobs "+expr, id)
	if err != nil {
		return Job{}, storageFault("control", err)
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return Job{}, ErrState
	}
	j, err := scan(tx.QueryRow(jobColumns+"WHERE id=?", id))
	if err != nil {
		return Job{}, err
	}
	if action == "resume" && j.Failure == api.Expired.Error() {
		return Job{}, ErrState
	}
	if err = tx.Commit(); err != nil {
		return Job{}, storageFault("commit", err)
	}
	if j.State == "cancelled" {
		err = e.discard(id)
	}
	return j, err
}

// Holder reads the unfinished job that keeps name. It returns ErrState when no job does.
func (e *Engine) Holder(name string) (Job, error) {
	return scan(e.reads.QueryRow(jobColumns+"WHERE name=? AND state NOT IN ('cancelled','complete')", name))
}

// Retry requeues the failed job that made exactly this request, as resume does. It returns ErrState when there is none.
func (e *Engine) Retry(spec Spec) (Job, error) {
	if spec.Parts == 0 {
		spec.Parts = 1
	}
	var id string
	err := e.reads.QueryRow(`SELECT id FROM jobs WHERE name=? AND state='failed' AND url=? AND expected=? AND size IS ? AND priority=? AND parts=?`,
		spec.Name, spec.URL, strings.ToLower(spec.SHA256), spec.Size, spec.Priority, spec.Parts).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrState
	}
	if err != nil {
		return Job{}, storageFault("read job", err)
	}
	// Only the first of two identical retries requeues the job. The other finds it no longer failed.
	return e.control(id, "resume", `SET state='queued',failure='',retries=0 WHERE id=? AND state='failed'`)
}

// A pending control holds this signal while waiting for SQLite and until its commit. Workers take it to start a
// write and never hold it during their flushes. The system queues the waiters, so none is passed over for long.
func (e *Engine) controlLock(ctx context.Context) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := e.openLock("control.lock")
	if err != nil {
		return nil, err
	}
	locked := make(chan error, 1)
	go func() { locked <- lockFile(f, true) }()
	limit := time.NewTimer(6 * time.Second)
	defer limit.Stop()
	select {
	case err = <-locked:
		if err != nil {
			f.Close()
			return nil, ErrDisk
		}
		return f, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-limit.C:
		err = storageFault("control wait", ErrBusy)
	}
	go func() {
		<-locked
		f.Close()
	}()
	return nil, err
}

func (e *Engine) lock(name string) (*os.File, error) {
	f, err := e.openLock(name)
	if err != nil {
		return nil, err
	}
	if err = lockFile(f, false); err != nil {
		f.Close()
		if err != ErrBusy {
			return nil, ErrDisk
		}
		return nil, err
	}
	return f, nil
}

func (e *Engine) openLock(name string) (*os.File, error) {
	if err := e.checkPrivate(name); err != nil {
		return nil, err
	}
	path := filepath.Join(privateDir, name)
	f, err := e.root.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, ErrDisk
	}
	if err = e.checkFile(f, path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (e *Engine) point(k string) error {
	if e.fault != nil {
		return e.fault(k)
	}
	return nil
}

const recoverQuery = `UPDATE jobs INDEXED BY active_name SET state=CASE state WHEN 'pausing' THEN 'paused' WHEN 'cancelling' THEN 'cancelled' ELSE 'queued' END
 WHERE ` + unfinished + ` AND state IN ('running','pausing','cancelling')`

func (e *Engine) recover() error {
	if _, err := e.db.Exec(recoverQuery); err != nil {
		return ErrDisk
	}
	return e.sweep()
}

// The partial index keeps this check, made five times a second, independent of the finished jobs.
const pendingQuery = `SELECT id FROM jobs INDEXED BY active_name WHERE ` + unfinished + ` AND state IN ('queued','publishing') AND (?='' OR id=?)
 ORDER BY state='publishing' DESC,priority DESC,created,id`

func (e *Engine) pending(ctx context.Context, id string) ([]string, error) {
	rows, err := e.db.QueryContext(ctx, pendingQuery, id, id)
	if err != nil {
		return nil, queryError(ctx, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, queryError(ctx, err)
		}
		ids = append(ids, key)
	}
	if err := rows.Err(); err != nil {
		return nil, queryError(ctx, err)
	}
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	if id != "" && len(ids) == 0 {
		j, err := scan(e.db.QueryRowContext(ctx, jobColumns+"WHERE id=?", id))
		if err != nil {
			return nil, err
		}
		if j.State != "complete" {
			return nil, ErrState
		}
	}
	return ids, nil
}

// Run drains a finite priority-ordered snapshot so new arrivals cannot starve earlier jobs.
func (e *Engine) Run(ctx context.Context, id string) error {
	lock, err := e.lock("worker.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = e.recover(); err != nil {
		return err
	}
	return e.drain(ctx, id, nil, nil)
}

// Watch holds the worker lock from recovery through the last write by the owner's handlers.
func (e *Engine) Watch(ctx context.Context, ready func(context.Context) error, shutdown func()) error {
	lock, err := e.lock("worker.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = e.recover(); err != nil {
		return err
	}
	if ready == nil {
		return ErrState
	}
	if err = e.shareReads(); err != nil {
		return err
	}
	defer e.restoreJournal()
	return e.drain(ctx, "", ready, shutdown)
}

func (e *Engine) drain(ctx context.Context, id string, ready func(context.Context) error, shutdown func()) (failure error) {
	type result struct {
		id       string
		received bool
		err      error
	}
	// A job that has read everything only waits for the disk, so the next one starts to read meanwhile.
	// Its running state follows the publishing state of the first one, often in the same commit.
	active, reading := make(map[string]bool), 0
	limit := 2 * e.opt.Jobs
	results := make(chan result, 2*limit)
	ctx, cancel := context.WithCancelCause(ctx)
	var poll <-chan time.Time
	if ready != nil {
		if err := ready(ctx); err != nil {
			cancel(err)
			return err
		}
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		poll = tick.C
	}
	if shutdown != nil {
		shutdown = sync.OnceFunc(shutdown)
		unregister := context.AfterFunc(ctx, shutdown)
		defer unregister()
	}
	defer func() {
		cancel(nil)
		if shutdown != nil {
			shutdown()
		}
		for left := len(active); left > 0; {
			r := <-results
			if !r.received {
				left--
			}
			if errors.Is(r.err, ErrDisk) {
				failure = r.err
			}
		}
	}()
	stopOnDisk := func(err error) {
		if poll != nil && errors.Is(err, ErrDisk) {
			cancel(err)
		}
	}
	ids, err := e.pending(ctx, id)
	if err != nil {
		return err
	}
	var first error
	// Preserve the current priority snapshot, then fill free slots without reissuing a live publish.
	refill := func() error {
		if poll == nil || len(ids) > 0 || reading >= e.opt.Jobs {
			return nil
		}
		ids, err = e.pending(ctx, "")
		ids = slices.DeleteFunc(ids, func(key string) bool { _, live := active[key]; return live })
		return err
	}
	for ctx.Err() == nil {
		if n := min(len(ids), e.opt.Jobs-reading, limit-len(active)); n > 0 && ctx.Err() == nil {
			var batch sync.WaitGroup
			batch.Add(n)
			for _, key := range ids[:n] {
				active[key] = true
				reading++
				go func() {
					err := e.runJob(ctx, key, stopOnDisk, func() { results <- result{id: key, received: true} }, &batch)
					stopOnDisk(err)
					results <- result{id: key, err: err}
				}()
			}
			ids = ids[n:]
		}
		if poll == nil && len(active) == 0 {
			return first
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-poll:
			if err := refill(); err != nil {
				return err
			}
		case <-e.added:
			if err := refill(); err != nil {
				return err
			}
		case done := <-results:
			if active[done.id] {
				reading--
			}
			if active[done.id] = false; !done.received {
				delete(active, done.id)
			}
			if done.err == nil {
				if err := refill(); err != nil {
					return err
				}
				continue
			}
			if poll == nil {
				if first == nil || errors.Is(done.err, ErrDisk) {
					first = done.err
				}
				continue
			}
			if errors.Is(done.err, ErrDisk) {
				return done.err
			}
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			job, err := scan(e.db.QueryRowContext(ctx, jobColumns+"WHERE id=?", done.id))
			if err != nil {
				return err
			}
			if job.State == "publishing" {
				return done.err
			}
		}
	}
	return context.Cause(ctx)
}

func (e *Engine) watch(ctx context.Context, id string, cancel context.CancelFunc, stopOnDisk func(error), done chan<- error) {
	defer close(done)
	t := time.NewTicker(75 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			var state string
			err := e.db.QueryRowContext(ctx, "SELECT state FROM jobs WHERE id=?", id).Scan(&state)
			if err != nil && errors.Is(queryError(ctx, err), ErrDisk) {
				stopOnDisk(ErrDisk)
				cancel()
				done <- ErrDisk
				return
			}
			if state != "running" {
				cancel()
				return
			}
		}
	}
}

// claim records the job as running once fewer than the allowed number are. The caller ends that with leave.
func (e *Engine) claim(ctx context.Context, id string) (leave func(), err error) {
	select {
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	case e.running <- struct{}{}:
	}
	leave = sync.OnceFunc(func() { <-e.running })
	if err = e.changeContext(ctx, "UPDATE jobs SET state='running' WHERE id=? AND state='queued'", id); err != nil {
		leave()
	}
	return leave, err
}

// runJob reads what the first request needs and leaves the batch. The claims wait for the whole batch, because a commit
// keeps every other job from the database.
func (e *Engine) runJob(parent context.Context, id string, stopOnDisk func(error), received func(), batch *sync.WaitGroup) error {
	e.busy.Add(1)
	defer e.busy.Add(-1)
	loaded := sync.OnceFunc(batch.Done)
	defer loaded()
	job, err := scan(e.db.QueryRowContext(parent, jobColumns+"WHERE id=?", id))
	if err != nil {
		return err
	}
	if parent.Err() != nil {
		return context.Cause(parent)
	}
	if job.State == "publishing" {
		loaded()
		return e.finish(parent, job)
	}
	if job.State != "queued" {
		return nil
	}
	t, err := e.load(job)
	if err != nil {
		return err
	}
	loaded()
	ctx, cancel := context.WithTimeout(parent, e.opt.Timeout)
	received = sync.OnceFunc(received)
	// The first request does not wait for the commit that claims the job. Its response does, before it touches a file.
	var leave func()
	var refused error
	claimed, done := make(chan struct{}), make(chan error)
	go func() {
		batch.Wait()
		leave, refused = e.claim(parent, id)
		close(claimed)
		if refused != nil {
			cancel()
			close(done)
			return
		}
		e.watch(ctx, id, cancel, stopOnDisk, done)
	}()
	t.claimed = func() error { <-claimed; return refused }
	t.received = received
	size, sum, err := t.download(ctx, func() { received(); leave() })
	<-claimed
	if refused != nil {
		cancel()
		if refused == ErrState {
			return nil // A control came first.
		}
		return refused
	}
	defer leave()
	// A control request may affect the job state, but must not suppress a storage failure.
	stopOnDisk(err)
	cancel()
	if monitor := <-done; monitor != nil {
		if err == nil {
			return monitor
		}
		err = monitor
	}
	if err == nil {
		job.Total = size
		job.SHA256 = sum
		return e.finish(parent, job)
	}
	reason := err.Error()
	state := "failed"
	if errors.Is(err, context.Canceled) {
		state = "paused"
		reason = ""
	}
	if e.change(`UPDATE jobs SET state=CASE state WHEN 'pausing' THEN 'paused' WHEN 'cancelling' THEN 'cancelled' ELSE ? END,
 failure=CASE WHEN state='running' THEN ? ELSE '' END WHERE id=? AND state IN ('running','pausing','cancelling')`, state, reason, id) != nil {
		return ErrDisk
	}
	latest, check := e.Get(id)
	if check != nil {
		return check
	}
	if latest.State == "cancelled" {
		if cleanup := e.discard(id); cleanup != nil {
			return cleanup
		}
	}
	if (latest.State == "paused" || latest.State == "cancelled") && !errors.Is(err, ErrDisk) {
		return nil
	}
	return err
}

func (e *Engine) finish(ctx context.Context, j Job) error {
	if err := e.point("before-link"); err != nil {
		return err
	}
	if err := e.publish(ctx, j.ID, j.Name, j.Total, j.SHA256); err != nil {
		if errors.Is(err, ErrCollision) || errors.Is(err, ErrIntegrity) || errors.Is(err, ErrName) {
			if update := e.change("UPDATE jobs SET state='failed',failure=? WHERE id=? AND state='publishing'", err.Error(), j.ID); update != nil {
				return update
			}
		}
		return err
	}
	if err := e.point("after-link"); err != nil {
		return err
	}
	if err := e.change("UPDATE jobs SET state='complete' WHERE id=? AND state='publishing'", j.ID); err != nil {
		return err
	}
	if err := e.point("after-complete"); err != nil {
		return err
	}
	return e.discard(j.ID)
}
func (e *Engine) discard(id string) error {
	if !filename.Valid(id) {
		return ErrName
	}
	for _, path := range []string{stageName(id) + ".verified", stageName(id)} {
		if err := e.root.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return ErrDisk
		}
	}
	return nil
}
