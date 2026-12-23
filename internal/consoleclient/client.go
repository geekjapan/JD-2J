// Package consoleclient pairs with one daemon and keeps credentials out of display code.
package consoleclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/internal/download"
)

var ErrRemote = errors.New("daemon unavailable or invalid response")

// ErrOutdated means that the history no longer fits in one event of a daemon that sends all of it.
var ErrOutdated = errors.New("history too long for this daemon version, update the daemon")

// A reply is held in memory whole, so it has a limit. Long lists are read one job at a time instead.
const (
	replyLimit = 8 << 20
	jobLimit   = 1 << 20
)

// ErrCollision is the one conflict a user resolves by renaming. Older daemons report only the status.
var ErrCollision = fmt.Errorf("%w, a file or an active job already uses this name, choose another name", HTTPError(http.StatusConflict))

type Client struct {
	client        *http.Client
	origin, token string
	released      bool // The daemon predates /v1/queue. It cannot change without ending this session.
}

func (p *Client) request(ctx context.Context, path, body string) (*http.Response, error) {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r, err := http.NewRequestWithContext(ctx, method, p.origin+"/v1/"+path, strings.NewReader(body))
	if err != nil {
		return nil, ErrRemote
	}
	r.Header.Set("Origin", p.origin)
	if p.token != "" {
		r.Header.Set("Authorization", "Bearer "+p.token)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-JD2J", "1")
	}
	res, err := p.client.Do(r)
	if err != nil {
		return nil, ErrRemote
	}
	return res, nil
}

func (p *Client) Call(ctx context.Context, path, body string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := p.request(ctx, path, body)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if path == "leave" && res.StatusCode == http.StatusUnauthorized {
		return nil, nil
	}
	if res.StatusCode == http.StatusConflict {
		var reply struct{ Reason string }
		if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&reply) == nil && reply.Reason == "collision" {
			return nil, ErrCollision
		}
	}
	if res.StatusCode/100 != 2 {
		return nil, HTTPError(res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, replyLimit+1))
	if err != nil || len(data) > replyLimit || !json.Valid(data) || p.token != "" && bytes.Contains(data, []byte(p.token)) {
		return nil, ErrRemote
	}
	return data, nil
}

// quota fails a read that asks for more than one job may take.
type quota struct {
	r           io.Reader
	left, total int
}

func (q *quota) Read(b []byte) (int, error) {
	if q.left <= 0 {
		return 0, ErrRemote
	}
	n, err := q.r.Read(b[:min(len(b), q.left)])
	q.left -= n
	q.total += n
	return n, err
}

// each passes every job of the daemon to use, in creation order, and returns the size of the reply.
func (p *Client) each(ctx context.Context, use func(json.RawMessage) error) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := p.request(ctx, "jobs", "")
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return 0, HTTPError(res.StatusCode)
	}
	body := &quota{r: res.Body, left: jobLimit}
	jobs := json.NewDecoder(body)
	if start, err := jobs.Token(); err != nil || start != json.Delim('[') {
		return 0, ErrRemote
	}
	for jobs.More() {
		var job json.RawMessage
		if jobs.Decode(&job) != nil || bytes.Contains(job, []byte(p.token)) {
			return 0, ErrRemote
		}
		if err := use(job); err != nil {
			return 0, err
		}
		body.left = jobLimit
	}
	if _, err := jobs.Token(); err != nil {
		return 0, ErrRemote
	}
	if _, err := jobs.Token(); err != io.EOF {
		return 0, ErrRemote
	}
	return body.total, nil
}

// List writes every job as one line of JSON. Up to the size of a single reply nothing is written unless
// all of it is valid. A longer list is passed on as it arrives, and an error leaves it unfinished.
// ErrOutdated follows a complete list that a daemon without a bounded window can no longer display.
func (p *Client) List(ctx context.Context, w io.Writer) error {
	out := bufio.NewWriterSize(w, replyLimit)
	separator := "["
	size, err := p.each(ctx, func(job json.RawMessage) error {
		out.WriteString(separator)
		separator = ","
		_, err := out.Write(job)
		return err
	})
	if err != nil {
		return err
	}
	if separator == "[" {
		out.WriteString(separator)
	}
	out.WriteString("]\n")
	if err = out.Flush(); err != nil || size <= replyLimit {
		return err
	}
	if _, err = p.Call(ctx, "queue", ""); errors.Is(err, HTTPError(http.StatusNotFound)) {
		return ErrOutdated
	}
	return err
}

// Queue returns the bounded window. From a daemon that lacks it, Queue reads every job and keeps the
// same rows, except that the finished ones are the latest created. The error is ErrOutdated, with a
// usable window, once that list has outgrown a single reply.
func (p *Client) Queue(ctx context.Context) (download.Queue, error) {
	var q download.Queue
	if !p.released {
		raw, err := p.Call(ctx, "queue", "")
		if err == nil && json.Unmarshal(raw, &q) != nil {
			err = ErrRemote
		}
		if !errors.Is(err, HTTPError(http.StatusNotFound)) {
			return q, err
		}
		p.released = true
	}
	q.Jobs = []download.Job{}
	var ended []download.Job
	size, err := p.each(ctx, func(raw json.RawMessage) error {
		var j download.Job
		if json.Unmarshal(raw, &j) != nil {
			return ErrRemote
		}
		q.Counts.Add(j.State, 1)
		if !j.Finished() {
			if len(q.Jobs) < download.ActiveRows {
				q.Jobs = append(q.Jobs, j)
			}
			return nil
		}
		if len(ended) == 2*download.FinishedRows {
			ended = append(ended[:0], ended[download.FinishedRows:]...)
		}
		ended = append(ended, j)
		return nil
	})
	if err != nil {
		return download.Queue{}, err
	}
	for i := len(ended) - 1; i >= max(0, len(ended)-download.FinishedRows); i-- {
		q.Jobs = append(q.Jobs, ended[i])
	}
	if size > replyLimit {
		return q, ErrOutdated
	}
	return q, nil
}

// Older continues the finished jobs of a window from its Older field.
func (p *Client) Older(ctx context.Context, id string) (download.Page, error) {
	var page download.Page
	if strings.ContainsFunc(id, func(c rune) bool { return (c < '0' || c > '9') && (c < 'A' || c > 'Z') }) {
		return page, ErrRemote
	}
	raw, err := p.Call(ctx, "queue/older/"+id, "")
	if err == nil && json.Unmarshal(raw, &page) != nil {
		err = ErrRemote
	}
	return page, err
}

func (p *Client) Events(ctx context.Context, w io.Writer, once bool) error {
	if once {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}
	path := "queue/events"
	if p.released {
		path = "events"
	}
	res, err := p.request(ctx, path, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound && !p.released {
		p.released = true
		return p.Events(ctx, w, once)
	}
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		return ErrRemote
	}
	scan := bufio.NewScanner(res.Body)
	scan.Buffer(nil, replyLimit)
	for scan.Scan() {
		if len(scan.Bytes()) == 0 {
			continue
		}
		line, ok := bytes.CutPrefix(scan.Bytes(), []byte("data: "))
		if !ok || !json.Valid(line) || bytes.Contains(line, []byte(p.token)) {
			return ErrRemote
		}
		if _, err = fmt.Fprintln(w, string(line)); err != nil {
			return err
		}
		if once {
			return nil
		}
	}
	if errors.Is(scan.Err(), bufio.ErrTooLong) {
		return ErrOutdated
	}
	if !once && errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return ErrRemote
}

func Open(ctx context.Context, origin string) (*Client, string, error) {
	if _, err := console.Endpoint(origin); err != nil {
		return nil, "", err
	}
	p := Client{origin: origin, client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13},
			ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 30 * time.Second},
	}}

	raw, err := p.Call(ctx, "pair", "{}")
	var pair console.Pair
	if err != nil || json.Unmarshal(raw, &pair) != nil || len(pair.Code) != 10 || len(pair.Token) < 26 ||
		!SafeText(pair.Code+pair.Token) {
		p.client.CloseIdleConnections()
		return nil, "", ErrRemote
	}
	p.token = pair.Token
	return &p, pair.Code, nil
}

func (p *Client) Close() error {
	defer p.client.CloseIdleConnections()
	stop, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := p.Call(stop, "leave", "{}"); err != nil {
		return errors.New("logout not confirmed, use revoke on the daemon")
	}
	return nil
}

type HTTPError int

func (e HTTPError) Error() string { return fmt.Sprintf("daemon returned HTTP %d", int(e)) }

func (p *Client) Role(ctx context.Context) (string, error) {
	raw, err := p.Call(ctx, "session", "")
	if err != nil {
		return "", err
	}
	var status struct{ Role *string }
	if json.Unmarshal(raw, &status) != nil || status.Role == nil {
		return "", ErrRemote
	}
	switch *status.Role {
	case "", "reader", "operator", "admin":
		return *status.Role, nil
	default:
		return "", ErrRemote
	}
}

func SafeText(value string) bool {
	for _, c := range value {
		if c < 'A' || c > 'Z' {
			if c < '2' || c > '7' {
				return false
			}
		}
	}
	return true
}
