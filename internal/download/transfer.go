package download

import (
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
const rateCredit = 50 * time.Millisecond

// One connection needs this many blocks to keep reading while two others wait for the disk.
const minBuffers = 3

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
}

func (e *Engine) download(ctx context.Context, j Job) (length int64, checksum string, failure error) {
	if err := e.free(j.Name); err != nil {
		return 0, "", err
	}
	t := transfer{Engine: e, job: j, client: e.client, retries: e.opt.Retries, resume: true}
	if e.db.QueryRow("SELECT url,expected,size,etag,source,total FROM jobs WHERE id=?", j.ID).Scan(&t.raw, &t.expected, &t.size, &t.rep.ETag, &t.rep.Source, &t.rep.Total) != nil {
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
	if err = t.checkBlocks(ctx, true, nil); err != nil {
		return 0, "", err
	}
	sum, err := verify(ctx, f, t.rep.Total, t.expected)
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
	if err = t.point("after-invalidate"); err != nil {
		return err
	}
	if t.file.Truncate(0) != nil || t.file.Sync() != nil {
		return ErrDisk
	}
	if err = t.point("after-reset"); err != nil {
		return err
	}
	if err = t.change("UPDATE jobs SET etag=?,source=?,total=? WHERE id=? AND state='running'", rep.ETag, rep.Source, rep.Total, t.job.ID); err != nil {
		return err
	}
	t.rep = rep
	return nil
}

func (t *transfer) start(ctx context.Context, probe bool) error {
	return t.retry(ctx, func() error {
		if probe {
			err := t.get(ctx, 0, blockSize, "", func(r *http.Response) error {
				switch r.StatusCode {
				case http.StatusOK:
					return t.whole(ctx, r)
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
					if err = t.reset(rep); err != nil {
						return err
					}
					data, err := t.block(ctx, r, 0, end, make([]byte, end+1))
					if err != nil {
						return err
					}
					return t.save(ctx, []block{{0, data}})
				default:
					return fmt.Errorf("HTTP %d", r.StatusCode)
				}
			})
			if !errors.Is(err, ErrChanged) {
				return err
			}
			probe = false
		}
		return t.get(ctx, 0, 0, "", func(r *http.Response) error { return t.whole(ctx, r) })
	})
}

func (t *transfer) whole(ctx context.Context, r *http.Response) (failure error) {
	if r.StatusCode != http.StatusOK || len(r.Header.Values("Content-Range")) > 0 {
		return ErrProtocol
	}
	if err := t.reset(representation{Total: r.ContentLength}); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var unsaved error
	saver := t.saver(ctx, 1, func(err error) {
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
		buf, err := saver.buffer(ctx)
		if err != nil {
			return err
		}
		n, err := io.ReadFull(reader, buf[:blockSize])
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		if n > 0 {
			if t.size != nil && offset+int64(n) > *t.size {
				return ErrIntegrity
			}
			saver.full <- block{offset, buf[:n]}
			offset += int64(n)
		}
		if err != nil {
			break
		}
	}
	if r.ContentLength >= 0 && offset != r.ContentLength {
		return &retryable{ErrTransfer, 0}
	}
	t.rep.Total = offset
	return nil
}

// block reads exactly one range into buf, whose spare byte exposes a body that is too long.
func (t *transfer) block(ctx context.Context, r *http.Response, start, end int64, buf []byte) ([]byte, error) {
	n, err := io.ReadFull(pacedReader{ctx, r.Body, &t.limiter}, buf[:end-start+1])
	if err == nil {
		return nil, ErrProtocol
	}
	if err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	if int64(n) < end-start {
		return nil, &retryable{ErrTransfer, 0}
	}
	return buf[:n], nil
}

type block struct {
	start int64
	data  []byte
}

// saver writes behind the connections of one transfer. Blocks that finish during a write share the next one,
// so a slow disk gets fewer flushes instead of a slower transfer.
type saver struct {
	free chan []byte
	full chan block
	done chan struct{}
}

func (t *transfer) saver(ctx context.Context, readers int, fail func(error)) *saver {
	n := max(readers+1, minBuffers)
	s := &saver{make(chan []byte, n), make(chan block, n), make(chan struct{})}
	for range cap(s.free) {
		s.free <- nil
	}
	go func() {
		defer close(s.done)
		for b := range s.full {
			batch := []block{b}
			for range len(s.full) {
				batch = append(batch, <-s.full)
			}
			if err := t.save(ctx, batch); err != nil {
				fail(err)
			}
			for _, b := range batch {
				s.free <- b.data[:cap(b.data)]
			}
		}
	}()
	return s
}

func (s *saver) buffer(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case buf := <-s.free:
		if buf == nil {
			buf = make([]byte, blockSize+1)
		}
		return buf, nil
	}
}

func (s *saver) finish() {
	close(s.full)
	<-s.done
}

func (t *transfer) save(ctx context.Context, batch []block) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var rows []any
	for _, b := range batch {
		n, err := t.file.WriteAt(b.data, b.start)
		if err != nil || n != len(b.data) {
			return ErrDisk
		}
		rows = append(rows, t.job.ID, b.start, b.start+int64(n), fmt.Sprintf("%x", sha256.Sum256(b.data)))
	}
	if err := t.point("after-write"); err != nil {
		return err
	}
	if t.file.Sync() != nil {
		return ErrDisk
	}
	if err := t.point("after-sync"); err != nil {
		return err
	}
	if err := t.checkpoint(rows); err != nil {
		return err
	}
	return t.point("after-checkpoint")
}

// checkpoints gathers the synced blocks of all transfers for one commit.
type checkpoints struct {
	mu     sync.Mutex
	rows   []any
	waits  []chan error
	commit sync.Mutex
	next   time.Time
}

// checkpoint returns once the blocks are recorded. A commit costs several flushes whatever its size, so each one
// waits as long as the previous one took. Commits then share a slow disk with the data, and a fast one hardly waits.
func (e *Engine) checkpoint(rows []any) error {
	c, done := &e.checkpoints, make(chan error, 1)
	c.mu.Lock()
	c.rows, c.waits = append(c.rows, rows...), append(c.waits, done)
	c.mu.Unlock()
	c.commit.Lock()
	defer c.commit.Unlock()
	select {
	case err := <-done:
		return err
	default:
	}
	time.Sleep(time.Until(c.next))
	c.mu.Lock()
	rows, waits := c.rows, c.waits
	c.rows, c.waits = nil, nil
	c.mu.Unlock()
	err := func() error {
		tx, err := e.turn(context.Background())
		if err != nil {
			return err
		}
		defer tx.Rollback()
		start := time.Now()
		_, err = tx.Exec("INSERT INTO blocks(id,start,end,digest) VALUES(?,?,?,?)"+strings.Repeat(",(?,?,?,?)", len(rows)/4-1), rows...)
		if err != nil || tx.Commit() != nil {
			return ErrDisk
		}
		c.next = time.Now().Add(min(time.Since(start), rateCredit))
		return nil
	}()
	for _, wait := range waits {
		wait <- err
	}
	return err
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
	readers := min(t.job.Parts, t.opt.Connections)
	saver := t.saver(work, readers, fail)
	for range readers {
		group.Go(func() {
			for start := range starts {
				end := blockEnd(start, t.rep.Total)
				buf, err := saver.buffer(work)
				if err == nil {
					err = t.retry(work, func() error {
						return t.get(work, start, end, t.rep.ETag, func(r *http.Response) error {
							if e := validateRange(r, t.rep, start, end); e != nil {
								return e
							}
							data, e := t.block(work, r, start, end, buf)
							if e == nil {
								saver.full <- block{start, data}
							}
							return e
						})
					})
				}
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
