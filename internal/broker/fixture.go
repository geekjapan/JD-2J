package broker

import (
	"encoding/json"
	"io"
	"net"
	"strconv"
	"unicode/utf8"

	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

type fixtureRecording struct {
	Format  string          `json:"format"`
	Capture json.RawMessage `json:"capture"`
	SHA256  []string        `json:"sha256"`
}

func validFixture(body string) bool {
	return len(body) > 0 && len(body) <= 65536 && utf8.ValidString(body)
}

// RecordSynthetic consumes loopback response bodies. The caller provides the
// reviewed fixtures independently and retains responsibility for closing bodies.
func RecordSynthetic(origin string, samples []Sample, fixtures []string) ([]byte, error) {
	u, err := network.Parse(origin)
	if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() || len(samples) != len(fixtures) || len(samples) > 64 {
		return nil, api.Denied
	}
	copies := make([]Sample, len(samples))
	for i, s := range samples {
		res := s.Response
		if !validFixture(fixtures[i]) || s.Err != nil || res == nil || res.Body == nil || res.ContentLength != int64(len(fixtures[i])) ||
			res.StatusCode != 200 && res.StatusCode != 404 || !headers(res.Header, "Content-Length", "Date", "Content-Type") ||
			res.Header.Get("Content-Length") != "" && res.Header.Get("Content-Length") != strconv.Itoa(len(fixtures[i])) {
			return nil, api.Denied
		}
		r := *res
		r.Header = nil
		r.Body, r.ContentLength = nil, 0
		s.Response = &r
		copies[i] = s
	}
	encoded, err := Record(origin, copies)
	if err != nil {
		return nil, err
	}
	record, err := api.Decode[recording](encoded)
	if err != nil {
		return nil, err
	}
	hashes := make([]string, len(fixtures))
	for i, expected := range fixtures {
		res := samples[i].Response
		body, err := io.ReadAll(io.LimitReader(res.Body, int64(len(expected))+1))
		if err != nil || string(body) != expected {
			return nil, api.Denied
		}
		hashes[i] = api.Sum(body)
		record.Replay.Steps[i].HeaderBytes = headerBytes(res.Header)
	}
	encoded, err = json.Marshal(record)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fixtureRecording{"jd2j-fixtures/1", encoded, hashes})
}

// OpenSynthetic binds sanitized steps to the caller's exact ordered fixture bytes.
func OpenSynthetic(raw []byte, fixtures []string) (Replay, error) {
	doc, err := api.Decode[fixtureRecording](raw)
	if err != nil || doc.Format != "jd2j-fixtures/1" || len(doc.SHA256) != len(fixtures) {
		return Replay{}, api.Invalid
	}
	replay, err := OpenRecording(doc.Capture)
	if err != nil || len(replay.Steps) != len(fixtures) {
		return Replay{}, api.Invalid
	}
	for i, body := range fixtures {
		s := &replay.Steps[i]
		if !validFixture(body) || doc.SHA256[i] != api.Sum([]byte(body)) || s.Code != 200 && s.Code != 404 || s.Location != "" || s.SetCookie != "" {
			return Replay{}, api.Denied
		}
		s.Body = body
	}
	return replay, nil
}
