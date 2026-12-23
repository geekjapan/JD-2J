package download

import (
	"cmp"
	"context"
	"crypto/sha256"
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
	file          stage
	raw, expected string
	size          *int64
	rep           representation
	client        *http.Client
	retries       int
	resume        bool
	fresh         bool
}

func (e *Engine) download(ctx context.Context, j Job) (length int64, checksum string, failure error) {
	if err := e.free(j.Name); err != nil {
		return 0, "", err
	}
	t := transfer{Engine: e, job: j, client: e.client, retries: e.opt.Retries, resume: true}
	if e.db.QueryRow(`SELECT url,expected,size,etag,source,total,
 etag='' AND source='' AND total=-1 AND NOT EXISTS(SELECT 1 FROM blocks WHERE id=jobs.id) FROM jobs WHERE id=?`, j.ID).Scan(&t.raw, &t.expected, &t.size, &t.rep.ETag, &t.rep.Source, &t.rep.Total, &t.fresh) != nil {
		return 0, "", ErrDisk
	}
	if j.Parts < 1 || j.Parts > 16 {
		return 0, "", ErrState
	}
	if t.raw == acceptedPlan {
		expires, err := t.authorize()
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
		t.client = e.opt.directClient(u)
		defer t.client.CloseIdleConnections()
	}
	t.limiter.start()
	f, err := e.openStage(j.ID, true)
	if err != nil {
		return 0, "", err
	}
	t.file = f
	if e.wrapStage != nil {
		t.file = e.wrapStage(f)
	}
	defer func() {
		if f.Close() != nil {
			failure = ErrDisk
		}
	}()
	if !t.resume || !strong(t.rep.ETag) || t.rep.Total < 1 {
		if err = t.start(ctx, t.resume); err != nil {
			return 0, "", err
		}
	}
	if strong(t.rep.ETag) && t.rep.Total > 0 {
		err = t.ranges(ctx)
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
	if err = f.Sync(); err != nil {
		return 0, "", ErrDisk
	}
	checked := make(chan error, 1)
	go func() { checked <- t.checkBlocks(ctx, true, nil) }()
	sum, err := verify(ctx, f, t.rep.Total, t.expected)
	if e := <-checked; e != nil {
		return 0, "", e
	}
	return t.rep.Total, sum, err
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

func (t *transfer) reset(rep representation) error {
	if t.size != nil && rep.Total >= 0 && *t.size != rep.Total {
		return ErrIntegrity
	}
	if !t.fresh {
		if err := t.invalidate(); err != nil {
			return err
		}
	}
	t.fresh = false
	if err := t.point("after-invalidate"); err != nil {
		return err
	}
	if t.file.Truncate(0) != nil || t.file.Sync() != nil {
		return ErrDisk
	}
	if err := t.point("after-reset"); err != nil {
		return err
	}
	if err := t.change("UPDATE jobs SET etag=?,source=?,total=? WHERE id=? AND state='running'", rep.ETag, rep.Source, rep.Total, t.job.ID); err != nil {
		return err
	}
	t.rep = rep
	return nil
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
	return t.retry(ctx, func() error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		if probe {
			err := t.get(ctx, 0, blockSize, "", func(r *http.Response) error {
				switch r.StatusCode {
				case http.StatusOK:
					return t.whole(ctx, cancel, r)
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
					// Recording the new source takes several flushes. The first block arrives meanwhile.
					ready := make(chan error, 1)
					go func() { ready <- t.reset(rep) }()
					b, err := t.block(ctx, r, 0, end)
					e := <-ready
					if err != nil {
						return cmp.Or(e, err)
					}
					defer t.buffers.give(b.data)
					if e != nil {
						return e
					}
					w, err := t.save(ctx, []block{b})
					if err != nil {
						return err
					}
					return t.record(w, urgent)
				default:
					return fmt.Errorf("HTTP %d", r.StatusCode)
				}
			})
			if !errors.Is(err, ErrChanged) {
				return err
			}
			probe = false
		}
		return t.get(ctx, 0, 0, "", func(r *http.Response) error { return t.whole(ctx, cancel, r) })
	})
}

// whole needs the cancel of the request, because a stalled origin would otherwise hide a failed save.
func (t *transfer) whole(ctx context.Context, cancel context.CancelFunc, r *http.Response) (failure error) {
	if r.StatusCode != http.StatusOK || len(r.Header.Values("Content-Range")) > 0 {
		return ErrProtocol
	}
	if err := t.reset(representation{Total: r.ContentLength}); err != nil {
		return err
	}
	var mu sync.Mutex
	var unsaved error
	saver := t.saver(ctx, func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if unsaved == nil {
			unsaved = err
		}
		cancel()
	})
	defer func() {
		saver.finish()
		if unsaved != nil {
			failure = unsaved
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

// saver writes behind the connections of one transfer. Blocks that finish during a write share the next flush, and
// blocks that finish during a commit share the next commit, so a slow disk gets fewer flushes instead of a slower transfer.
type saver struct {
	full chan block
	last chan struct{}
	done chan struct{}
}

func (t *transfer) saver(ctx context.Context, fail func(error)) *saver {
	s := &saver{make(chan block, cap(t.buffers.used)), make(chan struct{}), make(chan struct{})}
	synced := make(chan *write, cap(t.buffers.used))
	go func() {
		defer close(synced)
		for b := range s.full {
			batch := []block{b}
			for range len(s.full) {
				batch = append(batch, <-s.full)
			}
			w, err := t.save(ctx, batch)
			for _, b := range batch {
				t.buffers.give(b.data)
			}
			if err != nil {
				fail(err)
			} else {
				synced <- w
			}
		}
	}()
	go func() {
		defer close(s.done)
		for w := range synced {
			if err := t.record(w, s.last); err != nil {
				fail(err)
			}
		}
	}()
	return s
}

func (s *saver) finish() {
	close(s.last)
	close(s.full)
	<-s.done
}

// save makes the blocks durable and adds them to the next commit.
func (t *transfer) save(ctx context.Context, batch []block) (*write, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var rows []any
	for _, b := range batch {
		n, err := t.file.WriteAt(b.data, b.start)
		if err != nil || n != len(b.data) {
			return nil, ErrDisk
		}
		rows = append(rows, t.job.ID, b.start, b.start+int64(n), fmt.Sprintf("%x", sha256.Sum256(b.data)))
	}
	if err := t.point("after-write"); err != nil {
		return nil, err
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

func (t *transfer) checkBlocks(ctx context.Context, complete bool, have map[int64]bool) error {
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
		if start < next || start%blockSize != 0 || start >= t.rep.Total || end != blockEnd(start, t.rep.Total) || complete && start != next {
			return ErrIntegrity
		}
		saved = append(saved, checkpoint{start, end, sum})
		next = end
	}
	if rows.Err() != nil || rows.Close() != nil {
		return ErrDisk
	}
	if complete && next != t.rep.Total {
		return ErrIntegrity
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
		if e != nil || actual != b.sum {
			if complete {
				return ErrIntegrity
			}
			if err = t.change("DELETE FROM blocks WHERE id=? AND start=?", t.job.ID, b.start); err != nil {
				return err
			}
		} else if have != nil {
			have[b.start] = true
		}
	}
	return nil
}

func (t *transfer) ranges(ctx context.Context) error {
	have := map[int64]bool{}
	if err := t.checkBlocks(ctx, false, have); err != nil {
		return err
	}
	info, err := t.file.Stat()
	if err != nil {
		return ErrDisk
	}
	if info.Size() > t.rep.Total {
		return ErrIntegrity
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	starts := make(chan int64)
	var group sync.WaitGroup
	var first error
	var mu sync.Mutex
	fail := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if first == nil || errors.Is(err, ErrDisk) {
			first = err
		}
		cancel()
	}
	saver := t.saver(work, fail)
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
					fail(err)
					return
				}
			}
		})
	}
send:
	for start := int64(0); start < t.rep.Total; start = blockEnd(start, t.rep.Total) {
		if have[start] {
			continue
		}
		select {
		case <-work.Done():
			break send
		case starts <- start:
		}
	}
	close(starts)
	group.Wait()
	saver.finish()
	if ctx.Err() != nil && !errors.Is(first, ErrDisk) {
		return ctx.Err()
	}
	return first
}
