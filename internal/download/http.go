package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/geekjapan/JD-2J/internal/filename"
	"github.com/geekjapan/JD-2J/internal/network"
)

type Spec struct {
	URL      string `json:"url"`
	Name     string `json:"name"`
	SHA256   string `json:"sha256,omitempty"`
	Size     *int64 `json:"size,omitempty"`
	Priority int    `json:"priority,omitempty"`
	Parts    int    `json:"parts,omitempty"`
}

func (s Spec) Validate() error {
	if _, err := network.Parse(s.URL); err != nil {
		return err
	}
	if !filename.Valid(s.Name) {
		return ErrName
	}
	if s.Size != nil && *s.Size < 0 || s.Parts < 0 || s.Parts > 16 || s.Priority < -10 || s.Priority > 10 {
		return ErrState
	}
	if s.SHA256 != "" {
		if sum, e := hex.DecodeString(s.SHA256); e != nil || len(sum) != 32 {
			return ErrIntegrity
		}
	}
	return nil
}

type retryable struct {
	reason error
	wait   time.Duration
}

func (e *retryable) Error() string { return e.reason.Error() }
func (e *retryable) Unwrap() error { return e.reason }

func retryAfter(h string) time.Duration {
	if secs, err := strconv.ParseInt(h, 10, 32); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	if date, err := http.ParseTime(h); err == nil {
		return max(0, time.Until(date))
	}
	return 0
}
func retryStatus(code int) bool { return code == 429 || code >= 500 && code < 600 }
func strong(tag string) bool {
	if len(tag) < 2 || len(tag) > 1024 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for _, b := range []byte(tag[1 : len(tag)-1]) {
		if b < 0x21 || b == 0x22 || b == 0x7f {
			return false
		}
	}
	return true
}

func fingerprint(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

type representation struct {
	ETag, Source string
	Total        int64
}

func (r representation) matches(resp *http.Response) bool {
	return strong(r.ETag) && resp.Header.Get("ETag") == r.ETag && len(resp.Header.Values("ETag")) == 1 && fingerprint(resp.Request.URL.String()) == r.Source
}

func request(ctx context.Context, client *http.Client, raw string, start, end int64, tag string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, network.ErrDenied
	}
	req.Header.Set("Accept-Encoding", "identity")
	if end > start {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end-1))
		if tag != "" {
			req.Header.Set("If-Range", tag)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, network.ErrDenied) {
			return nil, network.ErrDenied
		}
		var netErr net.Error
		var op *net.OpError
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, network.ErrUnavailable) ||
			errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
			errors.As(err, &netErr) && netErr.Timeout() || errors.As(err, &op) && (op.Op == "read" || op.Op == "write" || op.Op == "dial") {
			return nil, &retryable{ErrTransfer, 0}
		}
		// An untrusted certificate or a reply that is not HTTP. Waiting does not repair it.
		return nil, ErrConnect
	}
	if retryStatus(resp.StatusCode) {
		resp.Body.Close()
		return nil, &retryable{fmt.Errorf("HTTP %d", resp.StatusCode), retryAfter(resp.Header.Get("Retry-After"))}
	}
	if enc := resp.Header.Get("Content-Encoding"); (enc != "" && !strings.EqualFold(enc, "identity")) || len(resp.Header.Values("Content-Encoding")) > 1 {
		resp.Body.Close()
		return nil, ErrProtocol
	}
	return resp, nil
}

func validateRange(r *http.Response, rep representation, start, end int64) error {
	if r.StatusCode == 200 || r.StatusCode == 416 {
		return ErrChanged
	}
	if r.StatusCode != 206 {
		return ErrProtocol
	}
	if !rep.matches(r) {
		return ErrChanged
	}
	if start < 0 || start >= end || end > rep.Total || len(r.Header.Values("Content-Range")) != 1 ||
		r.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", start, end-1, rep.Total) ||
		(r.ContentLength >= 0 && r.ContentLength != end-start) {
		return ErrProtocol
	}
	return nil
}
