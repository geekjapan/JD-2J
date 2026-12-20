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

// Only pre-reviewed, synthetic URLs and bodies belong here. Bind the original
// request before sanitization, including its position among identical responses.
func fixtureDigest(index int, f Exchange) string {
	return api.Sum([]byte(strconv.Itoa(index) + "\x00" + f.URL + "\x00" + f.Body))
}

func validFixture(f Exchange) bool {
	return len(f.Body) > 0 && len(f.Body) <= 65536 && utf8.ValidString(f.Body) &&
		(f.Code == 200 || f.Code == 404) && f.Location == "" && f.SetCookie == "" && f.Cookie == "" && f.Failure == ""
}

// RecordSynthetic consumes loopback response bodies. The caller provides the
// reviewed URLs and responses independently and retains responsibility for closing bodies.
func RecordSynthetic(origin string, samples []Sample, fixtures []Exchange) ([]byte, error) {
	u, err := network.Parse(origin)
	if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() || len(samples) != len(fixtures) || len(samples) > 64 {
		return nil, api.Denied
	}
	copies := make([]Sample, len(samples))
	for i, s := range samples {
		res := s.Response
		if s.Request == nil || s.Request.URL == nil || s.Request.URL.String() != fixtures[i].URL ||
			res == nil || res.Request == nil || res.Request.URL == nil || res.Request.URL.String() != fixtures[i].URL ||
			res.Request.Method != s.Request.Method || !headers(res.Request.Header, "User-Agent", "Accept-Encoding") {
			return nil, api.Denied
		}
		if !validFixture(fixtures[i]) || s.Err != nil || res.Body == nil || res.ContentLength != int64(len(fixtures[i].Body)) ||
			res.StatusCode != fixtures[i].Code || !headers(res.Header, "Content-Length", "Date", "Content-Type") ||
			res.Header.Get("Content-Length") != "" && res.Header.Get("Content-Length") != strconv.Itoa(len(fixtures[i].Body)) {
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
		step := &record.Replay.Steps[i]
		expected.URL = step.URL
		step.HeaderBytes = headerBytes(res.Header)
		body, err := io.ReadAll(io.LimitReader(res.Body, int64(len(expected.Body))+1))
		step.Body = string(body)
		if err != nil || *step != expected {
			return nil, api.Denied
		}
		hashes[i] = fixtureDigest(i, fixtures[i])
		step.Body = ""
	}
	encoded, err = json.Marshal(record)
	if err != nil {
		return nil, err
	}
	return json.Marshal(fixtureRecording{"jd2j-fixtures/1", encoded, hashes})
}

// OpenSynthetic checks sanitized requests, response metadata and bodies against an independent sequence.
func OpenSynthetic(raw []byte, fixtures []Exchange) (Replay, error) {
	doc, err := api.Decode[fixtureRecording](raw)
	if err != nil || doc.Format != "jd2j-fixtures/1" || len(doc.SHA256) != len(fixtures) {
		return Replay{}, api.Invalid
	}
	replay, err := OpenRecording(doc.Capture)
	if err != nil || len(replay.Steps) != len(fixtures) {
		return Replay{}, api.Invalid
	}
	aliases := map[string]string{}
	var origin string
	for i, expected := range fixtures {
		u, err := network.Parse(expected.URL)
		if err != nil || u.Scheme != "https" || !net.ParseIP(u.Hostname()).IsLoopback() || i > 0 && network.Origin(u) != origin {
			return Replay{}, api.Denied
		}
		origin = network.Origin(u)
		expected.URL = replace(aliases, expected.URL, fixtureOrigin+"/item/")
		s := &replay.Steps[i]
		s.Body = expected.Body
		if !validFixture(expected) || *s != expected || doc.SHA256[i] != fixtureDigest(i, fixtures[i]) {
			return Replay{}, api.Denied
		}
	}
	return replay, nil
}
