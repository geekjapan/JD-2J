package broker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

const (
	fixtureOrigin = "https://recording.invalid"
	fixtureEpoch  = 946684800000
)

// Sample belongs to the caller. The recorder never reads bodies or serializes raw requests.
type Sample struct {
	Request  *http.Request
	Response *http.Response
	Err      error
	WaitMS   int64
}

type recording struct {
	Format string `json:"format"`
	Replay Replay `json:"replay"`
}

func headerBytes(header http.Header) int {
	n := 0
	for key, values := range header {
		for _, value := range values {
			n += len(key) + len(value) + 4
		}
	}
	return n
}

func (s Exchange) header() http.Header {
	h := make(http.Header)
	if s.SetCookie != "" {
		h.Set("Set-Cookie", s.SetCookie)
	}
	if s.Location != "" {
		h.Set("Location", s.Location)
	}
	return h
}

func (r Replay) valid() bool {
	if r.Clock <= 0 || r.Clock > 1<<62 || len(r.Steps) > 64 {
		return false
	}
	for _, s := range r.Steps {
		if len(s.Body) > 65536 || s.Body != "" && s.Failure != "" || s.WaitMS < 0 || s.WaitMS > 60000 || s.HeaderBytes < 0 || s.HeaderBytes > 5*(8192+20) {
			return false
		}
		switch s.Failure {
		case "":
			if s.Code < 100 || s.Code > 599 {
				return false
			}
		case "timeout", "connection":
			if s.Code != 0 || s.HeaderBytes != 0 || s.Location != "" || s.SetCookie != "" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func replace(table map[string]string, key, prefix string) string {
	if _, ok := table[key]; !ok {
		table[key] = prefix + strconv.Itoa(len(table)+1)
	}
	return table[key]
}

func headers(h http.Header, allowed ...string) bool {
	for k, values := range h {
		ok := false
		for _, key := range allowed {
			if k == key {
				ok = true
			}
		}
		if !ok || len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 8192 {
			return false
		}
	}
	return true
}

func captureRequest(req *http.Request, origin string) bool {
	return req != nil && req.Context().Err() == nil && req.URL != nil && req.URL.Opaque == "" &&
		network.Origin(req.URL) == origin && req.Method == http.MethodGet && (req.Body == nil || req.Body == http.NoBody) &&
		req.ContentLength == 0 && len(req.Trailer) == 0 && len(req.TransferEncoding) == 0 &&
		(req.Host == "" || req.Host == req.URL.Host) && headers(req.Header, "Cookie", "User-Agent", "Accept-Encoding")
}

// Record accepts a single HTTPS origin explicitly approved by the operator.
// Only the returned bytes can be persisted. Values are replaced before encoding.
func Record(approvedOrigin string, samples []Sample) ([]byte, error) {
	u, err := network.Parse(approvedOrigin)
	if err != nil || u.Scheme != "https" || network.Origin(u) != approvedOrigin || len(samples) == 0 || len(samples) > 64 {
		return nil, api.Denied
	}
	script := Replay{Clock: fixtureEpoch}
	paths, cookies := map[string]string{}, map[string]string{}
	address := func(raw string) string {
		v, err := network.Parse(raw)
		if err != nil || network.Origin(v) != approvedOrigin {
			return ""
		}
		return replace(paths, v.String(), fixtureOrigin+"/item/")
	}
	var session string
	for i, sample := range samples {
		req, res := sample.Request, sample.Response
		if !captureRequest(req, approvedOrigin) {
			return nil, api.Denied
		}
		step := Exchange{URL: address(req.URL.String()), WaitMS: sample.WaitMS}
		if step.URL == "" {
			return nil, api.Denied
		}
		if raw := req.Header.Get("Cookie"); raw != "" {
			if raw != session {
				return nil, api.Denied
			}
			step.Cookie = cookies[raw]
		}
		if sample.Err != nil {
			if res != nil {
				return nil, api.Invalid
			}
			var timeout net.Error
			var op *net.OpError
			switch {
			case errors.Is(sample.Err, context.Canceled), errors.Is(sample.Err, network.ErrDenied):
				return nil, api.Denied
			case errors.Is(sample.Err, context.DeadlineExceeded) || errors.As(sample.Err, &timeout) && timeout.Timeout():
				step.Failure = "timeout"
			case errors.Is(sample.Err, network.ErrUnavailable), errors.Is(sample.Err, io.EOF),
				errors.Is(sample.Err, io.ErrUnexpectedEOF), errors.As(sample.Err, &op):
				step.Failure = "connection"
			default:
				return nil, api.Unsupported
			}
		} else {
			if res == nil || !headers(res.Header, "Set-Cookie", "Location", "Content-Length", "Date", "Retry-After") ||
				res.Body != nil && res.Body != http.NoBody || res.ContentLength > 0 || len(res.Trailer) != 0 || len(res.TransferEncoding) != 0 ||
				res.Header.Get("Content-Length") != "" && res.Header.Get("Content-Length") != "0" {
				return nil, api.Denied
			}
			step.Code = res.StatusCode
			step.HeaderBytes = headerBytes(res.Header)
			if raw := res.Header.Get("Retry-After"); raw != "" {
				secs, err := strconv.Atoi(raw)
				if err != nil || secs < 0 || secs > 60 || strconv.Itoa(secs) != raw || step.Code != 429 || i+1 == len(samples) || samples[i+1].WaitMS < int64(secs)*1000 {
					return nil, api.Unsupported
				}
			}
			if raw := res.Header.Get("Location"); raw != "" {
				target, err := req.URL.Parse(raw)
				if err != nil {
					return nil, api.Denied
				}
				step.Location = address(target.String())
				if step.Location == "" {
					return nil, api.Denied
				}
			}
			if raw := res.Header.Get("Set-Cookie"); raw != "" {
				c, err := http.ParseSetCookie(raw)
				if err != nil || c.Valid() != nil || c.Path != "/" || c.Domain != "" || c.MaxAge != 0 || c.RawExpires != "" || len(c.Unparsed) != 0 || c.Quoted || c.Partitioned {
					return nil, api.Unsupported
				}
				if session != "" && !strings.HasPrefix(session, c.Name+"=") {
					return nil, api.Unsupported
				}
				session = c.Name + "=" + c.Value
				step.SetCookie = replace(cookies, session, "sid=c") + "; Path=/"
			}
		}
		if step.HeaderBytes < headerBytes(step.header()) {
			return nil, api.Unsupported
		}
		script.Steps = append(script.Steps, step)
	}
	if !script.valid() {
		return nil, api.Invalid
	}
	return json.Marshal(recording{"jd2j-replay/1", script})
}

// OpenRecording only accepts the canonical output vocabulary. No source host, token or path survives.
func OpenRecording(data []byte) (Replay, error) {
	doc, err := api.Decode[recording](data)
	if err != nil || doc.Format != "jd2j-replay/1" || doc.Replay.Clock != fixtureEpoch || len(doc.Replay.Steps) == 0 || !doc.Replay.valid() {
		return Replay{}, api.Invalid
	}
	paths, cookies := map[string]string{}, map[string]string{}
	var session string
	for _, step := range doc.Replay.Steps {
		if step.Body != "" || step.HeaderBytes < headerBytes(step.header()) ||
			step.URL != replace(paths, step.URL, fixtureOrigin+"/item/") ||
			step.Location != "" && step.Location != replace(paths, step.Location, fixtureOrigin+"/item/") ||
			step.Cookie != "" && step.Cookie != session {
			return Replay{}, api.Denied
		}
		if step.SetCookie != "" {
			session = replace(cookies, step.SetCookie, "sid=c")
			if step.SetCookie != session+"; Path=/" {
				return Replay{}, api.Denied
			}
		}
	}
	return doc.Replay, nil
}
