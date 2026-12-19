package broker

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/network"
	"github.com/geekjapan/JD-2J/internal/observation"
	"github.com/geekjapan/JD-2J/internal/quota"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/plugins/examples"
)

const sampleOrigin = "https://source.example"
const marker = "redacted-sample-value"

func captures(t *testing.T) []Sample {
	t.Helper()
	request := func(path string, session bool) *http.Request {
		r, err := http.NewRequest(http.MethodGet, sampleOrigin+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if session {
			r.Header.Set("Cookie", "private="+marker)
		}
		return r
	}
	redirect := &http.Response{StatusCode: 302, Header: http.Header{}}
	next := "/step?signature=" + marker
	redirect.Header.Set("Location", next)
	redirect.Header.Set("Set-Cookie", "private="+marker+"; Secure; HttpOnly; Path=/")
	return []Sample{
		{Request: request("/"+marker, false), Response: redirect},
		{Request: request(next, true), Response: &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": []string{"3"}}}},
		{Request: request(next, true), WaitMS: 3000, Err: context.DeadlineExceeded},
		{Request: request(next, true), Err: network.ErrUnavailable},
		{Request: request(next, true), Response: &http.Response{StatusCode: 200}},
	}
}

type sequence struct{}

func (sequence) Manifest() api.Manifest {
	m := examples.Crawler{Origin: fixtureOrigin}.Manifest()
	m.Limits.Requests = 5
	m.Permissions.Features = []string{"http", "links", "session", "sleep"}
	return m
}
func (sequence) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	var empty api.Result
	if h.NowMS() != fixtureEpoch {
		return empty, api.Invalid
	}
	f := api.Fetch{Method: "GET", URL: r.URL, Follow: true, Session: true}
	res, err := h.Fetch(ctx, f)
	if err != nil || res.Status != 429 {
		return empty, api.Invalid
	}
	for _, delay := range []int64{0, 1000, 0, 2000} {
		if err := h.Sleep(ctx, delay); err != nil {
			return empty, err
		}
	}
	if h.NowMS() != fixtureEpoch+3000 {
		return empty, api.Invalid
	}
	f.URL = fixtureOrigin + "/item/2"
	for _, want := range []error{api.Unavailable, api.Unavailable, nil} {
		res, err = h.Fetch(ctx, f)
		if err != want {
			return empty, api.Invalid
		}
	}
	if res.Status != 200 {
		return empty, api.Invalid
	}
	return api.Result{API: api.Version, Links: []string{f.URL}}, nil
}

func TestSanitizedRecording(t *testing.T) {
	samples := captures(t)
	data, err := Record(sampleOrigin, samples)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{sampleOrigin, marker, "private", "signature", "step?"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("unsanitized output")
		}
	}
	path := filepath.Join(t.TempDir(), "recording.json")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	script, err := OpenRecording(saved)
	if err != nil || len(script.Steps) != 5 || script.Steps[2].Failure != "timeout" || script.Steps[3].Failure != "connection" || script.Steps[0].Location != script.Steps[1].URL || script.Steps[1].Cookie != "sid=c1" {
		t.Fatal(err)
	}
	r := api.Request{API: api.Version, Method: api.CrawlLinks, URL: script.Steps[0].URL}
	var first Observation
	start := time.Now()
	for i := range 10 {
		reencoded, err := Record(sampleOrigin, samples)
		if err != nil || !bytes.Equal(saved, reencoded) {
			t.Fatal("unstable encoding", err)
		}
		actual, err := Inspect(t.Context(), sequence{}, r, observation.Input{}, script)
		if err != nil || !actual.Cookie || len(actual.Requests) != 5 || len(actual.Result.Links) != 1 {
			t.Fatal(err)
		}
		if i == 0 {
			first = actual
		} else if !reflect.DeepEqual(actual, first) {
			t.Fatal("unstable replay")
		}
	}
	t.Log("record-replay runs=10 matches=10 events=5 virtual_wait_ms=3000 leaks=0")
	if time.Since(start) > 3*time.Second {
		t.Fatal("wall clock wait")
	}
	script.Steps[2].WaitMS = 100
	if _, err := Inspect(t.Context(), sequence{}, r, observation.Input{}, script); err != Mismatch("requests") {
		t.Fatal("ignored wait", err)
	}
	for _, change := range []string{fixtureOrigin + "/item/1", "sid=c1", "connection", "jd2j-replay/1"} {
		if _, err := OpenRecording(bytes.Replace(saved, []byte(change), []byte(marker), 1)); err == nil {
			t.Fatal("tampered record accepted")
		}
	}
}

func TestRefuseUnsafeCapture(t *testing.T) {
	if data, err := Record("", captures(t)); err == nil || data != nil {
		t.Fatal("approval missing")
	}
	for _, mutate := range []func([]Sample){
		func(s []Sample) { s[0].Request.Header.Add("Authorization", marker) },
		func(s []Sample) { s[0].Request.Method = "POST" },
		func(s []Sample) { s[0].Request.URL.Host = "another.invalid" },
		func(s []Sample) { s[0].Request.URL.Opaque = "//source.example/other" },
		func(s []Sample) { s[0].Response.Header.Set("Location", "https://unapproved.invalid/") },
		func(s []Sample) { s[0].Response.Header.Set("Set-Cookie", "private="+marker+"; Max-Age=12; Path=/") },
		func(s []Sample) { s[0].Response.Header.Add("Set-Cookie", "other="+marker) },
		func(s []Sample) { s[0].Response.ContentLength = 5 },
		func(s []Sample) { s[1].Request.Header.Set("Cookie", "other="+marker) },
		func(s []Sample) { s[2].Err = context.Canceled },
		func(s []Sample) { s[2].WaitMS = 2999 },
		func(s []Sample) { s[1].Response.Header.Set("Retry-After", marker) },
		func(s []Sample) { s[4].Response.Header = http.Header{"X-Unreviewed": []string{marker}} },
	} {
		raw := captures(t)
		mutate(raw)
		data, err := Record(sampleOrigin, raw)
		if err == nil || data != nil || bytes.Contains([]byte(err.Error()), []byte(marker)) {
			t.Fatal("unsafe recording")
		}
	}
}

type shortSequence struct{ sequence }

func (shortSequence) Manifest() api.Manifest {
	m := sequence{}.Manifest()
	m.Limits.Millis = 2500
	return m
}

func TestReplayBudget(t *testing.T) {
	data, err := Record(sampleOrigin, captures(t))
	if err != nil {
		t.Fatal(err)
	}
	script, err := OpenRecording(data)
	if err != nil {
		t.Fatal(err)
	}
	r := api.Request{API: api.Version, Method: api.CrawlLinks, URL: script.Steps[0].URL}
	if _, err := Inspect(t.Context(), shortSequence{}, r, observation.Input{}, script); err != api.Limit {
		t.Fatal("split virtual delay exceeded budget", err)
	}
	p := &playback{deadline: time.Now().Add(time.Second)}
	p.guard.Lock()
	defer p.guard.Unlock()
	if _, err := p.Fetch(t.Context(), api.Fetch{}); err != api.Unavailable {
		t.Fatal("concurrent request accepted")
	}
}

type childDeadline struct {
	sequence
	delays []int64
}

func (p childDeadline) Invoke(ctx context.Context, _ api.Request, h api.Host) (api.Result, error) {
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	for _, ms := range p.delays {
		if err := h.Sleep(short, ms); err != nil {
			return api.Result{}, err
		}
	}
	return api.Result{}, api.Invalid
}

func TestCallerBudget(t *testing.T) {
	r := api.Request{API: api.Version, Method: api.CrawlLinks, URL: fixtureOrigin + "/item/1"}
	script := Replay{Clock: fixtureEpoch, Steps: []Exchange{{URL: r.URL, WaitMS: 3000, Code: 200}}}
	for _, delays := range [][]int64{{3000}, {70, 70}} {
		p := childDeadline{delays: delays}
		if _, err := Execute(t.Context(), p, r, grant(p.Manifest())); err != api.Limit {
			t.Fatal("live sleep outlived its caller", err)
		}
		if _, err := Inspect(t.Context(), p, r, observation.Input{}, script); err != api.Limit {
			t.Fatal("virtual sleep outlived its caller", err)
		}
	}
	h := &playback{deadline: time.Now().Add(time.Minute), script: script}
	first, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := h.Sleep(first, 700); err != nil {
		t.Fatal(err)
	}
	second, stop := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer stop()
	if err := h.Sleep(second, 950); err != nil {
		t.Fatal("new caller was debited prior delay", err)
	}
	if _, err := h.Fetch(first, api.Fetch{}); err != api.Limit {
		t.Fatal("intervening wait ignored", err)
	}
	d, _ := second.Deadline()
	equivalent, stopEquivalent := context.WithDeadline(t.Context(), d.UTC())
	defer stopEquivalent()
	if err := h.Sleep(equivalent, 800); err != api.Limit || h.NowMS() != fixtureEpoch+1650 {
		t.Fatal("split deadline or clock", err)
	}
	if err := h.Sleep(second, 0); err != api.Limit {
		t.Fatal("expired caller accepted", err)
	}
}

type retryAfterExpiry struct{ examples.Crawler }

func (p retryAfterExpiry) Manifest() api.Manifest {
	m := p.Crawler.Manifest()
	m.Permissions.Features = []string{"http", "links", "sleep"}
	m.Limits.Requests = 1
	return m
}

func (p retryAfterExpiry) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	short, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	if err := h.Sleep(short, 10); err != nil {
		return api.Result{}, err
	}
	if err := h.Sleep(ctx, 170); err != nil {
		return api.Result{}, err
	}
	f := api.Fetch{URL: r.URL, Method: "GET"}
	if _, err := h.Fetch(short, f); err != api.Limit {
		return api.Result{}, api.Invalid
	}
	res, err := h.Fetch(ctx, f)
	if err != nil || res.Status != 200 {
		return api.Result{}, api.Invalid
	}
	return api.Result{API: api.Version, Links: []string{r.URL}}, nil
}

func TestExpiredRetryBudget(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer server.Close()
	p := retryAfterExpiry{examples.Crawler{Origin: server.URL}}
	m := p.Manifest()
	g := grant(m)
	r := api.Request{API: api.Version, Method: api.CrawlLinks, URL: server.URL + "/item/a"}
	h, c := newHost(m, g)
	defer c.CloseIdleConnections()
	h.transport = server.Client().Transport
	live, err := sdk.Execute(t.Context(), p, r, h, g)
	if err != nil || len(live.Links) != 1 {
		t.Fatal("live parent retry", err)
	}
	script := Replay{Clock: fixtureEpoch, Steps: []Exchange{{URL: r.URL, WaitMS: 180, Code: 200}}}
	run, err := Inspect(t.Context(), p, r, observation.Input{}, script)
	if err != nil || len(run.Requests) != 1 || !reflect.DeepEqual(run.Result, live) {
		t.Fatal("virtual parent retry", err)
	}
}

func TestExpiredCaller(t *testing.T) {
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	samples := captures(t)
	samples[2].Request = samples[2].Request.WithContext(ctx)
	if raw, err := Record(sampleOrigin, samples); raw != nil || err != api.Denied {
		t.Fatal("caller deadline recorded as transport timeout", err)
	}
}

func TestTransportTimeout(t *testing.T) {
	testFault(t, "timeout", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
}

func TestTransportDisconnect(t *testing.T) {
	testFault(t, "connection", func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	})
}

func testFault(t *testing.T, want string, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := server.Client()
	if want == "timeout" {
		client.Transport.(*http.Transport).ResponseHeaderTimeout = 60 * time.Millisecond
	} else {
		client.Transport.(*http.Transport).ResponseHeaderTimeout = 5 * time.Second
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/item/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, cause := client.Transport.RoundTrip(req)
	if cause == nil || res != nil || req.Context().Err() != nil {
		t.Fatal("expected transport failure")
	}
	data, err := Record(server.URL, []Sample{{Request: req, Err: cause}})
	if err != nil {
		t.Fatal(err)
	}
	script, err := OpenRecording(data)
	if err != nil || script.Steps[0].Failure != want {
		t.Fatal(err)
	}
	m := sequence{}.Manifest()
	live, c := newHost(m, func() api.Grant { return api.Grant{} })
	defer c.CloseIdleConnections()
	live.transport = client.Transport
	if _, err := live.get(t.Context(), req.URL, api.Fetch{}); err != api.Unavailable {
		t.Fatal("live", err)
	}
	p := &playback{host: live, script: script}
	live.transport = p
	target, _ := network.Parse(script.Steps[0].URL)
	if _, err := live.get(t.Context(), target, api.Fetch{}); err != api.Unavailable || len(p.events) != 1 {
		t.Fatal("replay", err)
	}
}

func TestCaptureHTTP(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "key="+marker+"; Path=/; Secure")
		w.Header().Set("Location", "/end?token="+marker)
		w.WriteHeader(302)
	}))
	defer server.Close()
	client := server.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/start?token="+marker, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := Record(server.URL, []Sample{{Request: req, Response: res}})
	if err != nil || bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte(server.URL)) {
		t.Fatal("local capture", err)
	}
	record, err := OpenRecording(data)
	if err != nil || record.Steps[0].Code != 302 || record.Steps[0].SetCookie == "" || record.Steps[0].Location != fixtureOrigin+"/item/2" {
		t.Fatal("capture shape", err)
	}
	n := headerBytes(res.Header)
	if n <= headerBytes(record.Steps[0].header()) || record.Steps[0].HeaderBytes != n {
		t.Fatal("expected sanitized headers to be shorter")
	}
	for _, budget := range []int{n - 1, n} {
		h, c := newHost(sequence{}.Manifest(), func() api.Grant { return api.Grant{} })
		defer c.CloseIdleConnections()
		h.memory = quota.New(budget)
		h.transport = client.Transport
		_, liveErr := h.get(t.Context(), req.URL, api.Fetch{})
		left := h.memory.Left()
		h.memory = quota.New(budget)
		h.transport = &playback{host: h, script: record}
		u, _ := network.Parse(record.Steps[0].URL)
		_, replayErr := h.get(t.Context(), u, api.Fetch{})
		if liveErr != replayErr || (budget < n) != (replayErr == api.Limit) || left != h.memory.Left() {
			t.Fatal("header accounting mismatch", budget, liveErr, replayErr)
		}
	}
}

func FuzzRecording(f *testing.F) {
	req, _ := http.NewRequest(http.MethodGet, sampleOrigin+"/start?signed="+marker, nil)
	raw, err := Record(sampleOrigin, []Sample{{Request: req, Response: &http.Response{StatusCode: 200}}})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(raw)
	f.Add(bytes.Replace(raw, []byte(fixtureOrigin), []byte(sampleOrigin), 1))
	f.Add([]byte("{}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		script, err := OpenRecording(data)
		if err != nil {
			if !reflect.DeepEqual(script, Replay{}) || (err != api.Invalid && err != api.Denied) {
				t.Fatal("failure contains data")
			}
			return
		}
		if len(script.Steps) == 0 || len(script.Steps) > 64 || bytes.Contains(data, []byte(marker)) || bytes.Contains(data, []byte(sampleOrigin)) {
			t.Fatal("unsafe script")
		}
		for _, step := range script.Steps {
			if !strings.HasPrefix(step.URL, fixtureOrigin+"/item/") {
				t.Fatal("unapproved host")
			}
		}
	})
}
