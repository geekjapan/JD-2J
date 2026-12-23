package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/geekjapan/JD-2J/internal/network"
)

const blockSize = int64(1 << 20)

// Time the transfers lose to disk and timers is made up by later reads, up to this long.
const rateCredit = 30 * time.Millisecond

// Beyond one block per connection, this many let the connections keep reading while the disk is busy.
const spareBuffers = 2

// The next job reads while a file up to this size is checked. It then holds its first block for a moment only.
const quickCheck = 256 << 20

type limiter struct {
	mu   sync.Mutex
	rate int64
	next time.Time
}

func delay(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// start keeps an idle engine from beginning with a burst.
func (l *limiter) start() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := time.Now(); l.next.Before(now.Add(-rateCredit)) {
		l.next = now
	}
}

// wait keeps one schedule for all transfers. Waiting per read would add every late timer and slow write to the total.
func (l *limiter) wait(ctx context.Context, n int) error {
	if l.rate == 0 || n == 0 {
		return ctx.Err()
	}
	l.mu.Lock()
	now := time.Now()
	if earliest := now.Add(-rateCredit); l.next.Before(earliest) {
		l.next = earliest
	}
	l.next = l.next.Add(time.Duration(n) * time.Second / time.Duration(l.rate))
	pause := l.next.Sub(now)
	l.mu.Unlock()
	return delay(ctx, pause)
}

type pacedReader struct {
	ctx     context.Context
	r       io.Reader
	limiter *limiter
}

func (p pacedReader) Read(b []byte) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	limit := int64(32 * 1024)
	if p.limiter.rate > 0 {
		limit = min(limit, max(1, p.limiter.rate/20))
	}
	n, err := p.r.Read(b[:min(len(b), int(limit))])
	if e := p.limiter.wait(p.ctx, n); e != nil {
		return 0, e
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return n, &retryable{ErrTransfer, 0}
	}
	return n, err
}

type stage interface {
	io.ReaderAt
	io.WriterAt
	Sync() error
	Truncate(int64) error
	Stat() (os.FileInfo, error)
}

type transfer struct {
	*Engine
	job           Job
	claimed       func() error // Waits until the job is recorded as running.
	received      func()       // Lets the next job start to read.
	stage         *os.File
	file          stage
	sums          map[int64][sha256.Size]byte // Of the written blocks, by their start.
	saver         *saver
	raw, expected string
	size          *int64
	rep           representation
	client        *http.Client
	retries       int
	resume        bool
	fresh         bool
	ending        bool
}

func (e *Engine) load(j Job) (*transfer, error) {
	t := &transfer{Engine: e, job: j, client: e.client, retries: e.opt.Retries, resume: true, sums: map[int64][sha256.Size]byte{}}
	if e.db.QueryRow(`SELECT url,expected,size,etag,source,total,
 etag='' AND source='' AND total=-1 AND NOT EXISTS(SELECT 1 FROM blocks WHERE id=jobs.id) FROM jobs WHERE id=?`, j.ID).Scan(&t.raw, &t.expected, &t.size, &t.rep.ETag, &t.rep.Source, &t.rep.Total, &t.fresh) != nil {
		return nil, ErrDisk
	}
	return t, nil
}

// download ends with the publishing state. finished reports that change as enlisted.
func (t *transfer) download(ctx context.Context, finished func()) (length int64, checksum string, failure error) {
	j := t.job
	if err := t.free(j.Name); err != nil {
		return 0, "", err
	}
	if j.Parts < 1 || j.Parts > 16 {
		return 0, "", ErrState
	}
	if t.raw == acceptedPlan {
		expires, err := t.authorize()
		if err == nil {
			err = t.claimed() // Each request of a plan checks that its job is running.
		}
		if err != nil {
			return 0, "", err
		}
		defer t.client.CloseIdleConnections()
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, expires)
		defer cancel()
	} else if target, ok := strings.CutPrefix(t.raw, confirmedURL); ok {
		u, err := network.Parse(target)
		if err != nil {
			return 0, "", err
		}
		t.raw = target
		t.client = t.opt.directClient(u)
		defer t.client.CloseIdleConnections()
	}
	t.limiter.start()
	defer func() {
		if t.stage != nil && t.stage.Close() != nil {
			failure = ErrDisk
		}
	}()
	defer func() {
		failure = worse(failure, t.settled())
		if t.ending {
			t.Engine.ending.Add(-1)
		}
	}()
	started := !t.resume || !strong(t.rep.ETag) || t.rep.Total < 1
	if started {
		if err := t.start(ctx, t.resume); err != nil {
			return 0, "", err
		}
	}
	if strong(t.rep.ETag) && t.rep.Total > 0 {
		err := t.ranges(ctx, started)
		if errors.Is(err, ErrChanged) {
			err = t.start(ctx, false)
		}
		if err != nil {
			return 0, "", err
		}
	}
	if t.size != nil && *t.size != t.rep.Total {
		return 0, "", ErrIntegrity
	}
	if t.rep.Total <= quickCheck {
		t.received()
	}
	// The last flush may still run. It neither changes what the checks read nor depends on them.
	checked := make(chan error, 1)
	go func() { checked <- t.checkSums(ctx) }()
	sum, err := verify(ctx, t.stage, t.rep.Total, t.expected)
	if e := <-checked; e != nil {
		return 0, "", e
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = t.saver.flushed()
	}
	// Saving a block flushes the file, but an empty one has none.
	if err == nil && t.rep.Total == 0 && t.file.Sync() != nil {
		err = ErrDisk
	}
	if err != nil {
		return 0, "", err
	}
	// The last blocks share this commit.
	w := t.enlist(context.Background(), "UPDATE jobs SET state='publishing',sha=?,total=? WHERE id=? AND state='running'", sum, t.rep.Total, j.ID)
	finished()
	return t.rep.Total, sum, t.settle(w, urgent)
}

// end announces the commit that will publish the job.
func (t *transfer) end() {
	if !t.ending {
		t.ending = true
		t.Engine.ending.Add(1)
	}
}

// open waits for the claim, because a control may still remove the files of a queued job.
func (t *transfer) open() error {
	if t.file != nil {
		return nil
	}
	if err := t.claimed(); err != nil {
		return err
	}
	f, err := t.openStage(t.job.ID, true)
	if err != nil {
		return err
	}
	t.stage = f
	t.file = f
	if t.wrapStage != nil {
		t.file = t.wrapStage(f)
	}
	return nil
}

// settled waits for the records that a finished transfer left to the next commit.
func (t *transfer) settled() error {
	if t.saver == nil {
		return nil
	}
	s := t.saver
	t.saver = nil
	return s.finish()
}

func (t *transfer) retry(ctx context.Context, op func() error) error {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := op()
		if errors.Is(err, ErrDisk) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var transient *retryable
		if !errors.As(err, &transient) || attempt >= t.retries {
			return err
		}
		wait := max(transient.wait, 100*time.Millisecond<<attempt)
		if wait > 30*time.Second {
			return err
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
			return err
		}
		if err := t.claimed(); err != nil {
			return err
		}
		e := t.change("UPDATE jobs SET retries=retries+1 WHERE id=? AND retries<? AND state='running'", t.job.ID, t.retries)
		if e != nil {
			if errors.Is(e, ErrState) {
				return err
			}
			return e
		}
		if err = delay(ctx, wait); err != nil {
			return err
		}
	}
}

func (t *transfer) get(ctx context.Context, start, end int64, tag string, use func(*http.Response) error) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case t.slots <- struct{}{}:
	}
	defer func() { <-t.slots }()
	if err := ctx.Err(); err != nil {
		return err
	}
	resp, err := request(ctx, t.client, t.raw, start, end, tag)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return use(resp)
}

// reset leaves the new source to the next commit. No block counts before it, because the changes keep their order.
func (t *transfer) reset(rep representation) (*write, error) {
	if t.size != nil && rep.Total >= 0 && *t.size != rep.Total {
		return nil, ErrIntegrity
	}
	if err := t.open(); err != nil {
		return nil, err
	}
	if !t.fresh {
		if err := t.invalidate(); err != nil {
			return nil, err
		}
	}
	t.fresh = false
	clear(t.sums)
	if err := t.point("after-invalidate"); err != nil {
		return nil, err
	}
	// The flush of the first block covers this too. Nothing refers to the old contents any more.
	if t.file.Truncate(0) != nil {
		return nil, ErrDisk
	}
	if err := t.point("after-reset"); err != nil {
		return nil, err
	}
	t.rep = rep
	return t.enlist(context.Background(), "UPDATE jobs SET etag=?,source=?,total=? WHERE id=? AND state='running'", rep.ETag, rep.Source, rep.Total, t.job.ID), nil
}

// invalidate forgets the recorded blocks before the stage loses them.
func (t *transfer) invalidate() error {
	tx, err := t.turn(context.Background())
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec("DELETE FROM blocks WHERE id=?", t.job.ID); err != nil {
		return ErrDisk
	}
	if _, err = tx.Exec("UPDATE jobs SET etag='',source='',total=-1,sha='' WHERE id=?", t.job.ID); err != nil {
		return ErrDisk
	}
	if tx.Commit() != nil {
		return ErrDisk
	}
	return nil
}

func (t *transfer) start(ctx context.Context, probe bool) error {
	job := ctx
	return t.retry(job, func() error {
		ctx, cancel := context.WithCancel(job)
		defer cancel()
		if probe {
			err := t.get(ctx, 0, blockSize, "", func(r *http.Response) error {
				switch r.StatusCode {
				case http.StatusOK:
					return t.whole(ctx, job, cancel, r)
				case http.StatusRequestedRangeNotSatisfiable:
					return ErrChanged
				case http.StatusPartialContent:
					etag := r.Header.Get("ETag")
					if !strong(etag) {
						return ErrChanged
					}
					_, totalText, _ := strings.Cut(r.Header.Get("Content-Range"), "/")
					total, err := strconv.ParseInt(totalText, 10, 64)
					if err != nil || total <= 0 {
						return ErrProtocol
					}
					rep := representation{ETag: etag, Total: total, Source: fingerprint(r.Request.URL.String())}
					end := min(blockSize, total)
					if err = validateRange(r, rep, 0, end); err != nil {
						return err
					}
					// Claiming the job and its new source takes several flushes. The first block arrives meanwhile.
					ready := make(chan error, 1)
					described := make(chan error, 1)
					go func() {
						w, err := t.reset(rep)
						ready <- err
						if err == nil {
							// The first block shares this commit, unless it is slow to arrive.
							err = t.settle(w, nil)
						}
						described <- err
					}()
					b, err := t.block(ctx, r, 0, end)
					e := <-ready
					if err != nil {
						return worse(<-described, err)
					}
					defer t.buffers.give(b.data)
					if e != nil {
						return e
					}
					x, err := t.put(ctx, b)
					var w *write
					if err == nil {
						w, err = t.flush(ctx, []extent{x})
					}
					if err == nil {
						err = t.record(w, urgent)
					}
					return worse(<-described, err)
				default:
					return fmt.Errorf("HTTP %d", r.StatusCode)
				}
			})
			if !errors.Is(err, ErrChanged) {
				return err
			}
			probe = false
		}
		return t.get(ctx, 0, 0, "", func(r *http.Response) error { return t.whole(ctx, job, cancel, r) })
	})
}

// whole needs the cancel of the request, because a stalled origin would otherwise hide a failed save.
// The last flush outlives the request, but not the job.
func (t *transfer) whole(ctx, job context.Context, cancel context.CancelFunc, r *http.Response) (failure error) {
	if r.StatusCode != http.StatusOK || len(r.Header.Values("Content-Range")) > 0 {
		return ErrProtocol
	}
	w, err := t.reset(representation{Total: r.ContentLength})
	if err == nil {
		err = t.settle(w, urgent)
	}
	if err != nil {
		return err
	}
	saver := t.startSaver(job, cancel)
	defer func() {
		err := saver.drain()
		if failure != nil {
			err = t.settled() // A retry starts over, so nothing of this attempt may be recorded later.
		}
		if err != nil {
			failure = err
		}
	}()
	reader := pacedReader{ctx, r.Body, &t.limiter}
	var offset int64
	for {
		buf, err := t.buffers.take(ctx)
		if err != nil {
			return err
		}
		n, err := io.ReadFull(reader, buf[:blockSize])
		ended := err == io.EOF || err == io.ErrUnexpectedEOF
		if err == nil || ended {
			err = nil
			if t.size != nil && offset+int64(n) > *t.size {
				err = ErrIntegrity
			}
		}
		if err != nil || n == 0 {
			t.buffers.give(buf)
		} else {
			saver.full <- block{offset, buf[:n]}
			offset += int64(n)
		}
		if err != nil {
			return err
		}
		if ended {
			break
		}
	}
	if r.ContentLength >= 0 && offset != r.ContentLength {
		return &retryable{ErrTransfer, 0}
	}
	t.rep.Total = offset
	t.end()
	return nil
}

// block reads exactly one range. The spare byte of its buffer exposes a body that is too long.
func (t *transfer) block(ctx context.Context, r *http.Response, start, end int64) (block, error) {
	buf, err := t.buffers.take(ctx)
	if err != nil {
		return block{}, err
	}
	n, err := io.ReadFull(pacedReader{ctx, r.Body, &t.limiter}, buf[:end-start+1])
	switch {
	case err == nil:
		err = ErrProtocol
	case err != io.EOF && err != io.ErrUnexpectedEOF:
	case int64(n) < end-start:
		err = &retryable{ErrTransfer, 0}
	default:
		return block{start, buf[:n]}, nil
	}
	t.buffers.give(buf)
	return block{}, err
}

type block struct {
	start int64
	data  []byte
}

type extent struct {
	start, end int64
	sum        [sha256.Size]byte
}

// buffers bounds the blocks that all transfers hold together, whatever the number of jobs and parts.
// Taking one while holding a connection cannot deadlock, because saving a block needs no connection.
type buffers struct {
	used chan struct{}
	mu   sync.Mutex
	free [][]byte
}

func (b *buffers) take(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case b.used <- struct{}{}:
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n := len(b.free); n > 0 {
		buf := b.free[n-1]
		b.free = b.free[:n-1]
		return buf, nil
	}
	return make([]byte, blockSize+1), nil
}

func (b *buffers) give(buf []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.free = append(b.free, buf[:cap(buf)])
	<-b.used
	if len(b.used) == 0 {
		b.free = nil // An idle engine keeps nothing.
	}
}

// A slow flush holds up a transfer once this many of its blocks wait for one. They no longer occupy buffers then.
const maxUnsynced = 16

// saver writes behind the connections of one transfer. Blocks that finish during a flush share the next one, and
// blocks that finish during a commit share the next commit, so a slow disk gets fewer flushes instead of a slower transfer.
type saver struct {
	cancel context.CancelFunc
	full   chan block
	last   chan struct{}
	placed chan struct{}
	saved  chan struct{}
	done   chan struct{}
	mu     sync.Mutex
	err    error
}

// startSaver takes the context of the job. A failure ends the saver and calls cancel, which ends the requests.
func (t *transfer) startSaver(ctx context.Context, cancel context.CancelFunc) *saver {
	ctx, stop := context.WithCancel(ctx)
	s := &saver{cancel: func() { stop(); cancel() }, full: make(chan block, cap(t.buffers.used)), last: make(chan struct{}), placed: make(chan struct{}), saved: make(chan struct{}), done: make(chan struct{})}
	written := make(chan extent, maxUnsynced)
	go func() {
		defer close(s.placed)
		defer close(written)
		for b := range s.full {
			x, err := t.put(ctx, b)
			t.buffers.give(b.data)
			if err != nil {
				s.fail(err)
			} else {
				written <- x
			}
		}
	}()
	synced := make(chan *write, maxUnsynced)
	go func() {
		defer close(s.saved)
		defer close(synced)
		for x := range written {
			batch := []extent{x}
			for range len(written) {
				batch = append(batch, <-written)
			}
			if w, err := t.flush(ctx, batch); err != nil {
				s.fail(err)
			} else {
				select {
				case synced <- w:
				default:
					t.writes.hasten(w) // The transfer is about to wait for these records.
					synced <- w
				}
			}
		}
	}()
	go func() {
		defer close(s.done)
		for w := range synced {
			if err := t.record(w, s.last); err != nil {
				s.fail(err)
			}
		}
	}()
	t.saver = s
	return s
}

// worse returns the first failure, but never lets a cancellation or another failure hide one of the storage.
func worse(first, second error) error {
	if first == nil || errors.Is(second, ErrDisk) {
		return second
	}
	return first
}

// fail stops the transfer.
func (s *saver) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = worse(s.err, err)
	s.cancel()
}

func (s *saver) failure() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// drain waits until every block is in the file, where the checks can read it.
func (s *saver) drain() error {
	close(s.full)
	<-s.placed
	return s.failure()
}

// flushed waits until every block is durable. Their records may remain for the commit that finishes the job.
func (s *saver) flushed() error {
	<-s.saved
	return s.failure()
}

func (s *saver) finish() error {
	close(s.last)
	<-s.done
	defer s.cancel()
	return s.failure()
}

// put leaves the block to the file system. Only its flush makes it count.
func (t *transfer) put(ctx context.Context, b block) (extent, error) {
	if ctx.Err() != nil {
		return extent{}, ctx.Err()
	}
	if n, err := t.file.WriteAt(b.data, b.start); err != nil || n != len(b.data) {
		return extent{}, ErrDisk
	}
	x := extent{b.start, b.start + int64(len(b.data)), sha256.Sum256(b.data)}
	t.sums[x.start] = x.sum
	return x, t.point("after-write")
}

// flush makes written blocks durable and adds them to the next commit.
func (t *transfer) flush(ctx context.Context, batch []extent) (*write, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if t.file.Sync() != nil {
		return nil, ErrDisk
	}
	if err := t.point("after-sync"); err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var rows []any
	for _, x := range batch {
		rows = append(rows, t.job.ID, x.start, x.end, hex.EncodeToString(x.sum[:]))
	}
	query := "INSERT INTO blocks(id,start,end,digest) VALUES(?,?,?,?)" + strings.Repeat(",(?,?,?,?)", len(batch)-1)
	return t.enlist(context.WithoutCancel(ctx), query, rows...), nil
}

func (t *transfer) record(w *write, now <-chan struct{}) error {
	if err := t.settle(w, now); err != nil {
		return err
	}
	return t.point("after-checkpoint")
}

func blockEnd(start, total int64) int64 { return start + min(blockSize, total-start) }

// checkSums compares the whole stage with what the transfer has written.
func (t *transfer) checkSums(ctx context.Context) error {
	if err := t.point("before-check"); err != nil {
		return err
	}
	for start := int64(0); start < t.rep.Total; start = blockEnd(start, t.rep.Total) {
		actual, err := digest(ctx, t.file, start, blockEnd(start, t.rep.Total)-start)
		if err != nil {
			return err
		}
		if sum, ok := t.sums[start]; !ok || actual != hex.EncodeToString(sum[:]) {
			return ErrIntegrity
		}
	}
	return nil
}

// loadBlocks keeps the recorded blocks that are still intact.
func (t *transfer) loadBlocks(ctx context.Context) error {
	rows, err := t.db.Query("SELECT start,end,digest FROM blocks WHERE id=? ORDER BY start", t.job.ID)
	if err != nil {
		return ErrDisk
	}
	defer rows.Close()
	var next int64
	type checkpoint struct {
		start, end int64
		sum        string
	}
	var saved []checkpoint
	for rows.Next() {
		var start, end int64
		var sum string
		if rows.Scan(&start, &end, &sum) != nil {
			return ErrDisk
		}
		if start < next || start%blockSize != 0 || start >= t.rep.Total || end != blockEnd(start, t.rep.Total) {
			return ErrIntegrity
		}
		saved = append(saved, checkpoint{start, end, sum})
		next = end
	}
	if rows.Err() != nil || rows.Close() != nil {
		return ErrDisk
	}
	if err := t.point("before-check"); err != nil {
		return err
	}
	for _, b := range saved {
		actual, e := digest(ctx, t.file, b.start, b.end-b.start)
		if e != nil && !errors.Is(e, ErrIntegrity) {
			return e
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sum, _ := hex.DecodeString(b.sum)
		if e != nil || actual != b.sum || len(sum) != sha256.Size {
			if err = t.change("DELETE FROM blocks WHERE id=? AND start=?", t.job.ID, b.start); err != nil {
				return err
			}
		} else {
			t.sums[b.start] = [sha256.Size]byte(sum)
		}
	}
	return nil
}

func (t *transfer) ranges(ctx context.Context, started bool) error {
	if err := t.open(); err != nil {
		return err
	}
	if !started {
		if err := t.loadBlocks(ctx); err != nil {
			return err
		}
	}
	info, err := t.file.Stat()
	if err != nil {
		return ErrDisk
	}
	if info.Size() > t.rep.Total {
		return ErrIntegrity
	}
	var missing []int64
	for start := int64(0); start < t.rep.Total; start = blockEnd(start, t.rep.Total) {
		if _, ok := t.sums[start]; !ok {
			missing = append(missing, start)
		}
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	starts := make(chan int64)
	var group sync.WaitGroup
	saver := t.startSaver(ctx, cancel)
	for range min(t.job.Parts, t.opt.Connections) {
		group.Go(func() {
			for start := range starts {
				end := blockEnd(start, t.rep.Total)
				err := t.retry(work, func() error {
					return t.get(work, start, end, t.rep.ETag, func(r *http.Response) error {
						if e := validateRange(r, t.rep, start, end); e != nil {
							return e
						}
						b, e := t.block(work, r, start, end)
						if e == nil {
							saver.full <- b
						}
						return e
					})
				})
				if err != nil {
					saver.fail(err)
					return
				}
			}
		})
	}
send:
	for _, start := range missing {
		select {
		case <-work.Done():
			break send
		case starts <- start:
		}
	}
	close(starts)
	t.end()
	group.Wait()
	err = saver.drain()
	if err == nil && ctx.Err() == nil {
		return nil
	}
	err = t.settled()
	if ctx.Err() != nil && !errors.Is(err, ErrDisk) {
		return ctx.Err()
	}
	return err
}
