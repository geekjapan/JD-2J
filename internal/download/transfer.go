package download

import (
	"context"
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

type limiter struct {
	gate chan struct{}
	rate int64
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
func (l *limiter) wait(ctx context.Context, n int) error {
	if l.rate == 0 || n == 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case l.gate <- struct{}{}:
	}
	defer func() { <-l.gate }()
	return delay(ctx, time.Duration(n)*time.Second/time.Duration(l.rate))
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
		t.client = e.opt.directClient([]string{network.Origin(u)})
		defer t.client.CloseIdleConnections()
	}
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
	if err := t.yieldControl(context.Background()); err != nil {
		return err
	}
	tx, err := t.beginWrite()
	if err != nil {
		return ErrDisk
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
					return t.block(ctx, r, 0, end)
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

func (t *transfer) whole(ctx context.Context, r *http.Response) error {
	if r.StatusCode != http.StatusOK || len(r.Header.Values("Content-Range")) > 0 {
		return ErrProtocol
	}
	if err := t.reset(representation{Total: r.ContentLength}); err != nil {
		return err
	}
	reader := pacedReader{ctx, r.Body, &t.limiter}
	buf := make([]byte, blockSize)
	var offset int64
	for {
		n, err := io.ReadFull(reader, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		if n > 0 {
			if t.size != nil && offset+int64(n) > *t.size {
				return ErrIntegrity
			}
			if e := t.save(ctx, offset, buf[:n]); e != nil {
				return e
			}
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

func (t *transfer) block(ctx context.Context, r *http.Response, start, end int64) error {
	reader := pacedReader{ctx, r.Body, &t.limiter}
	data, err := io.ReadAll(io.LimitReader(reader, end-start+1))
	if err != nil {
		return err
	}
	if int64(len(data)) < end-start {
		return &retryable{ErrTransfer, 0}
	}
	if int64(len(data)) != end-start {
		return ErrProtocol
	}
	return t.save(ctx, start, data)
}

func (t *transfer) save(ctx context.Context, off int64, b []byte) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	n, err := t.file.WriteAt(b, off)
	if err != nil || n != len(b) {
		return ErrDisk
	}
	if err = t.point("after-write"); err != nil {
		return err
	}
	if t.file.Sync() != nil {
		return ErrDisk
	}
	if err = t.point("after-sync"); err != nil {
		return err
	}
	if err = t.yieldControl(ctx); err != nil {
		return err
	}
	if _, err = t.db.Exec("INSERT INTO blocks(id,start,end,digest) VALUES(?,?,?,?)", t.job.ID, off, off+int64(n), fingerprint(string(b))); err != nil {
		return ErrDisk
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
	for range min(t.job.Parts, t.opt.Connections) {
		group.Go(func() {
			for start := range starts {
				end := blockEnd(start, t.rep.Total)
				err := t.retry(work, func() error {
					return t.get(work, start, end, t.rep.ETag, func(r *http.Response) error {
						if e := validateRange(r, t.rep, start, end); e != nil {
							return e
						}
						return t.block(work, r, start, end)
					})
				})
				if err != nil {
					mu.Lock()
					if first == nil || errors.Is(err, ErrDisk) {
						first = err
					}
					mu.Unlock()
					cancel()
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
	if ctx.Err() != nil && !errors.Is(first, ErrDisk) {
		return ctx.Err()
	}
	return first
}
