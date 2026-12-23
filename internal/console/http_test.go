package console

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

const local = "http://127.0.0.1:9080"
const sample = `{"url":"https://download.invalid/test?signed=PRIVATE","name":"a.bin"}`

func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func testServer(t *testing.T, origin string) *Server {
	t.Helper()
	return boundServer(t, origin, "")
}

func boundServer(t *testing.T, origin, fixture string) *Server {
	var s *Server
	db, err := download.Open(privateDir(t), download.Options{FixtureOrigin: fixture, Authority: func(principal string, x download.Intent, current download.Lookup) (api.Grant, error) {
		return s.authorize(principal, x, current)
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s, err = New(db, origin, fixture, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func request(origin, token, path, body string) *http.Request {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r := httptest.NewRequest(method, "/v1/"+path, strings.NewReader(body))
	r.Host = strings.TrimPrefix(origin, "http://")
	r.Header.Set("Origin", origin)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if method == "POST" {
		r.Header.Set("X-JD2J", "1")
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

func check(t *testing.T, s *Server, r *http.Request, status int) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != status || !json.Valid(w.Body.Bytes()) || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "same-origin" || w.Header().Get("Access-Control-Allow-Origin") != "" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("%s %s: status %d, expected %d and protected JSON", r.Method, r.URL.Path, w.Code, status)
	}
	if bytes.Contains(w.Body.Bytes(), []byte("PRIVATE")) || r.URL.Path != "/v1/pair" && bytes.Contains(w.Body.Bytes(), []byte("token")) {
		t.Fatal("private field in response")
	}
	return w.Body.Bytes()
}

func call(t *testing.T, s *Server, token, path, body string, status int) []byte {
	t.Helper()
	return check(t, s, request(s.origin, token, path, body), status)
}

func pair(t *testing.T, s *Server, actor string) Pair {
	t.Helper()
	var p Pair
	if json.Unmarshal(call(t, s, "", "pair", "{}", 201), &p) != nil || len(p.Code) != 10 || len(p.Token) < 26 {
		t.Fatal("invalid challenge")
	}
	if actor != "" && !s.Command("grant "+p.Code+" "+actor) {
		t.Fatal("grant")
	}
	return p
}

func TestOriginAndForgery(t *testing.T) {
	for _, origin := range []string{"http://127.0.0.1", "http://[::1]:456", "https://192.0.2.20", "https://[2001:db8::2]:7000"} {
		if _, err := Endpoint(origin); err != nil {
			t.Error(origin)
		}
	}
	for _, origin := range []string{"http://localhost:2", "http://127.0.0.1:0", "http://10.0.0.1:8", "http://0.0.0.0:21", "https://[::]:9", "https://[::ffff:127.0.0.1]:9", "https://[fe80::1%25en0]:9", local + "/", local + "?token=a", "http://a@127.0.0.1", "http://127.0.0.1:80", "file://127.0.0.1"} {
		if _, err := Endpoint(origin); err == nil {
			t.Error(origin)
		}
	}
	s := testServer(t, local)
	for _, path := range []string{"jobs", "control", "settings", "accounts", "sites", "plugins", "preview", "leave"} {
		call(t, s, "", path, sample, 401)
	}
	for _, path := range []string{"jobs", "events", "queue", "queue/events", "queue/older/X", "admin", "session", "settings"} {
		call(t, s, "", path, "", 401)
	}
	p := pair(t, s, "")
	call(t, s, p.Token, "jobs", sample, 403)
	call(t, s, p.Token, "events", "", 401)
	call(t, s, p.Token, "queue/events", "", 401)
	call(t, s, p.Token, "queue", "", 403)
	call(t, s, p.Token, "queue/older/X", "", 403)
	if s.Command("grant "+p.Code+" unknown") || !s.Command("grant "+p.Code+" admin") || s.Command("grant "+p.Code+" reader") {
		t.Fatal("expected a single local grant")
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Host = "download.invalid" },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Add("Origin", local) },
		func(r *http.Request) { r.Header.Set("Origin", "null") },
		func(r *http.Request) { r.Header.Set("Origin", "https://other.invalid") },
		func(r *http.Request) { r.Header.Add("X-Forwarded-Host", r.Host) },
		func(r *http.Request) { r.Header.Set("Forwarded", "for=127.0.0.1") },
		func(r *http.Request) { r.Header.Del("X-JD2J") },
		func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		func(r *http.Request) { r.Header.Add("Content-Type", "application/json") },
		func(r *http.Request) { r.Header.Set("Cookie", "name=PRIVATE") },
		func(r *http.Request) { r.RequestURI += "?token=PRIVATE" },
		func(r *http.Request) { r.Method = "OPTIONS" },
	} {
		r := request(local, p.Token, "jobs", sample)
		mutate(r)
		check(t, s, r, 403)
	}
	r := request(local, p.Token, "jobs", sample)
	r.Header.Add("Authorization", "Bearer PRIVATE")
	check(t, s, r, 401)
	for _, body := range []string{`null`, `{}{}`, `{"name":"a.bin","url":"https://x.invalid","url":"https://y.invalid"}`, `{"URL":"https://x.invalid","name":"a.bin"}`, `{"url":"https://x.invalid","name":"a.bin","size":null}`, `{"url":"https://x.invalid","name":"a.bin","parts":0}`, `{"url":"https://x.invalid","name":"..\u002fa"}`, `{"url":"https://x.invalid","name":"\udead.bin"}`, `{"url":"https://x.invalid","name":"a.bin","headers":{}}`, string([]byte{0xff}), sample + "false"} {
		call(t, s, p.Token, "jobs", body, 400)
	}
	call(t, s, p.Token, "jobs", strings.Repeat(" ", 16385), 413)
	call(t, s, p.Token, "jobs", strings.Replace(sample, "download.invalid", "127.0.0.1", 1), 403)
	if strings.TrimSpace(string(call(t, s, p.Token, "jobs", "", 200))) != "[]" {
		t.Fatal("denied request changed the queue")
	}
}

func TestAccessAndPreferences(t *testing.T) {
	s := testServer(t, local)
	admin := pair(t, s, "admin")
	view := pair(t, s, "reader")
	op := pair(t, s, "operator")
	for _, p := range []Pair{view, op} {
		call(t, s, p.Token, "admin", "", 403)
		for _, path := range []string{"settings", "accounts", "sites", "plugins"} {
			call(t, s, p.Token, path, "{}", 403)
		}
	}
	call(t, s, view.Token, "jobs", sample, 403)
	call(t, s, view.Token, "control", "{}", 403)
	call(t, s, view.Token, "preview", "{}", 403)
	call(t, s, admin.Token, "settings", `{"parts":-1,"priority":10,"notify":false}`, 400)
	settings := `{"parts":3,"priority":5,"notify":true}`
	call(t, s, admin.Token, "settings", settings, 200)
	var j download.Job
	if json.Unmarshal(call(t, s, op.Token, "jobs", sample, 201), &j) != nil || j.ID == "" || j.State != "queued" || j.Priority != 5 || j.Parts != 3 {
		t.Fatal("job did not inherit settings")
	}
	call(t, s, op.Token, "jobs", sample, 409)
	for _, action := range []string{"pause", "resume", "cancel"} {
		call(t, s, op.Token, "control", `{"id":"`+j.ID+`","action":"`+action+`"}`, 200)
	}
	call(t, s, op.Token, "control", `{"id":"`+j.ID+`","action":"resume"}`, 409)
	call(t, s, view.Token, "jobs", "", 200)
	for _, id := range []string{"example-crawler", "example-hoster"} {
		body := `{"id":"` + id + `"}`
		call(t, s, op.Token, "preview", body, 403)
		call(t, s, admin.Token, "plugins", `{"id":"`+id+`","enabled":true}`, 200)
		if !bytes.Contains(call(t, s, op.Token, "preview", body, 200), []byte("example.bin")) {
			t.Fatal("plugin")
		}
	}
	for _, body := range []string{`{"name":"console","role":"operator"}`, `{"name":"operator","role":"reader"}`, `{"name":"test","role":"admin"}`, `{"name":"!","role":"reader"}`} {
		call(t, s, admin.Token, "accounts", body, 400)
	}
	call(t, s, admin.Token, "accounts", `{"name":"team","role":"operator"}`, 200)
	member := pair(t, s, "team")
	call(t, s, member.Token, "jobs", "", 200)
	call(t, s, admin.Token, "accounts", `{"name":"team","role":"reader"}`, 200)
	call(t, s, member.Token, "session", "", 401)
	member = pair(t, s, "team")
	call(t, s, member.Token, "jobs", sample, 403)
	next, err := New(s.db, local, "", nil)
	if err != nil || next.Settings.Parts != 3 || next.Accounts["team"].Role != "reader" || !next.Plugins["example-hoster"] {
		t.Fatal("did not restore settings")
	}
	call(t, next, admin.Token, "session", "", 401)
	call(t, s, admin.Token, "accounts", `{"name":"team","role":"remove"}`, 200)
	call(t, s, member.Token, "jobs", "", 401)
	call(t, s, admin.Token, "leave", "{}", 200)
	if event := s.log[len(s.log)-1]; event.Actor != "admin" || event.Action != "leave" || event.Status != 200 {
		t.Fatal("unrecorded logout")
	}
	call(t, s, admin.Token, "admin", "", 401)
	if err := s.db.SaveConsoleSettings([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	if _, err := New(s.db, local, "", nil); err == nil {
		t.Fatal("accepted corrupt configuration")
	}
}

func TestSessionAndRequestLimits(t *testing.T) {
	s := testServer(t, local)
	p := pair(t, s, "reader")
	key := sha256.Sum256([]byte(p.Token))
	a := s.sessions[key]
	a.expires = time.Now()
	s.sessions[key] = a
	if s.Command("grant " + p.Code + " admin") {
		t.Fatal("revived expired session")
	}
	call(t, s, p.Token, "session", "", 401)
	admin := pair(t, s, "admin")
	caller := pair(t, s, "operator")
	for range 16 {
		pair(t, s, "")
	}
	call(t, s, "", "pair", "{}", 429)
	s.guest = rateWindow{time.Now(), 120}
	call(t, s, "", "jobs", "", 429)
	call(t, s, caller.Token, "jobs", sample, 201)
	call(t, s, admin.Token, "admin", "", 200)
	key = sha256.Sum256([]byte(caller.Token))
	a = s.sessions[key]
	a.rate = rateWindow{time.Now(), 30}
	s.sessions[key] = a
	call(t, s, caller.Token, "jobs", "", 429)
	call(t, s, admin.Token, "leave", "{}", 200)
	for range 110 {
		s.Command("grant PRIVATE admin")
	}
	if len(s.log) != 100 || s.log[0].Action != "rejected" {
		t.Fatal("unbounded or unsafe audit")
	}
}

func stream(t *testing.T, ts *httptest.Server, token, path string) (*bufio.Reader, func() string, func()) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), "GET", ts.URL+"/v1/"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+token)
	client := ts.Client()
	client.Timeout = 45 * time.Second
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	if res.Header.Get("Content-Type") != "text/event-stream" {
		res.Body.Close()
		t.Fatal("events unavailable")
	}
	scan := bufio.NewReader(res.Body)
	frame := func() string {
		line, err := scan.ReadString('\n')
		blank, sep := scan.ReadString('\n')
		if err != nil || sep != nil || blank != "\n" || !strings.HasPrefix(line, "data: ") || !json.Valid([]byte(line[6:])) || strings.Contains(line, "PRIVATE") || strings.Contains(line, token) {
			t.Fatal("invalid event")
		}
		return line
	}
	return scan, frame, func() { res.Body.Close() }
}

func TestInitialEventFailure(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	s := testServer(t, "http://"+ts.Listener.Addr().String())
	ts.Config.Handler = s
	ts.Start()
	defer ts.Close()
	p := pair(t, s, "admin")
	scan, frame, closeStream := stream(t, ts, p.Token, "events")
	defer closeStream()
	frame()
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := scan.ReadByte(); err != io.EOF {
		t.Fatal("broken stream must end without a second response")
	}
	call(t, s, p.Token, "events", "", 503)
}

func TestEventStreamAndRevocation(t *testing.T) {
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var a, b int
		if _, err := fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &a, &b); err != nil || b-a+1 != 1<<20 || a != 0 && a != 1<<20 {
			w.WriteHeader(400)
			return
		}
		if a != 0 {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/2097152", a, b))
		w.Header().Set("ETag", `"progress"`)
		w.WriteHeader(206)
		w.Write(make([]byte, 1<<20))
	}))
	defer fixture.Close()
	defer release()
	ts := httptest.NewUnstartedServer(nil)
	s := boundServer(t, "http://"+ts.Listener.Addr().String(), fixture.URL)
	ts.Config.Handler = s
	ts.Start()
	defer ts.Close()
	p := pair(t, s, "admin")
	scan, frame, closeStream := stream(t, ts, p.Token, "events")
	defer closeStream()
	if !strings.Contains(frame(), `"jobs":[]`) {
		t.Fatal("missing first snapshot")
	}
	start := time.Now()
	var added download.Job
	if err := json.Unmarshal(call(t, s, p.Token, "jobs", strings.Replace(sample, "https://download.invalid", fixture.URL, 1), 201), &added); err != nil {
		t.Fatal("job reply")
	}
	if !strings.Contains(frame(), "a.bin") {
		t.Fatal("missing update")
	}
	t.Log("snapshot latency (us)", time.Since(start).Microseconds())
	done := make(chan error, 1)
	start = time.Now()
	go func() { done <- s.db.Run(t.Context(), added.ID) }()
	for {
		line := frame()
		var data struct{ Jobs []download.Job }
		if json.Unmarshal([]byte(line[6:]), &data) != nil || len(data.Jobs) != 1 || data.Jobs[0].ID != added.ID {
			t.Fatal("progress for wrong job")
		}
		job := data.Jobs[0]
		if job.Received == 0 {
			continue
		}
		if job.State != "running" || job.Received != 1<<20 || job.Total != 2<<20 {
			t.Fatal("missing progress")
		}
		t.Log("progress latency (us)", time.Since(start).Microseconds())
		break
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for {
		var data struct{ Jobs []download.Job }
		if json.Unmarshal([]byte(frame()[6:]), &data) != nil || len(data.Jobs) != 1 || data.Jobs[0].ID != added.ID {
			t.Fatal("completion for wrong job")
		}
		job := data.Jobs[0]
		if job.Total != 2<<20 || job.Received < 1<<20 {
			t.Fatal("progress lost")
		}
		if job.State == "complete" && job.Received == job.Total {
			break
		}
		if job.State != "running" && job.State != "publishing" {
			t.Fatal("unexpected state", job.State)
		}
	}
	if !s.Command("revoke " + p.Code) {
		t.Fatal("revoke")
	}
	if _, err := scan.ReadByte(); err != io.EOF {
		t.Fatal("session still streaming")
	}
}

func TestPluginGrantRecheck(t *testing.T) {
	var count atomic.Int32
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.URL.Path != "/file/alpha" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Error("unauthorized transfer")
		}
		io.WriteString(w, "ok")
	}))
	defer fixture.Close()
	s := boundServer(t, local, fixture.URL)
	admin, op, reader := pair(t, s, "admin"), pair(t, s, "operator"), pair(t, s, "reader")
	payload := `{"url":"` + fixture.URL + `/item/alpha","name":"alias.bin","plugin":"example-hoster","site":"library"}`
	enable := `{"id":"example-hoster","enabled":true,"origin":"` + fixture.URL + `"}`
	reg := `{"name":"library","plugin":"example-hoster"}`
	call(t, s, op.Token, "jobs", payload, 403)
	call(t, s, admin.Token, "plugins", strings.Replace(enable, fixture.URL, "http://127.0.0.1:1", 1), 400)
	call(t, s, admin.Token, "plugins", enable, 200)
	call(t, s, op.Token, "jobs", payload, 403)
	call(t, s, admin.Token, "sites", reg, 200)
	call(t, s, admin.Token, "sites", reg, 409)
	for _, bad := range []string{"-1", "0", "17"} {
		call(t, s, op.Token, "jobs", strings.Replace(payload, "{", `{"parts":`+bad+",", 1), 400)
	}
	call(t, s, op.Token, "jobs", strings.Replace(payload, "{", `{"parts":2,`, 1), 403)
	call(t, s, admin.Token, "plugins", strings.Replace(enable, fixture.URL, sampleOrigin, 1), 409)
	call(t, s, op.Token, "jobs", strings.Replace(payload, "/item/", "/unmatched/", 1), 403)
	call(t, s, op.Token, "jobs", strings.Replace(payload, "example-hoster", "unknown", 1), 403)
	if list, _ := s.db.List(); len(list) != 0 {
		t.Fatal("refused plugin fell back to HTTP")
	}
	if bytes.Contains(call(t, s, reader.Token, "settings", "", 200), []byte("library")) {
		t.Fatal("reader saw account references")
	}
	ref := s.Sites["library"].Ref
	if bytes.Contains(call(t, s, op.Token, "settings", "", 200), []byte(ref)) {
		t.Fatal("exposed internal reference")
	}
	var j download.Job
	if json.Unmarshal(call(t, s, op.Token, "jobs", payload, 201), &j) != nil {
		t.Fatal("enqueue")
	}
	call(t, s, admin.Token, "sites", `{"name":"library","plugin":"remove"}`, 200)
	call(t, s, admin.Token, "sites", reg, 200)
	if s.Sites["library"].Ref == ref {
		t.Fatal("reused site reference")
	}
	_ = s.db.Run(t.Context(), j.ID)
	if job, err := s.db.Get(j.ID); err != nil || job.State != "failed" || count.Load() != 0 {
		t.Fatal("reused removed account")
	}
	member := `{"name":"clerk","role":"operator"}`
	call(t, s, admin.Token, "accounts", member, 200)
	old := pair(t, s, "clerk")
	first := s.Accounts["clerk"].ID
	if bytes.Contains(call(t, s, admin.Token, "admin", "", 200), []byte(first)) {
		t.Fatal("exposed subject")
	}
	registered := strings.Replace(payload, "alias.bin", "first.bin", 1)
	if json.Unmarshal(call(t, s, old.Token, "jobs", registered, 201), &j) != nil {
		t.Fatal("account enqueue")
	}
	call(t, s, admin.Token, "accounts", `{"name":"clerk","role":"remove"}`, 200)
	call(t, s, admin.Token, "accounts", member, 200)
	call(t, s, old.Token, "jobs", "", 401)
	_ = s.db.Run(t.Context(), j.ID)
	if job, err := s.db.Get(j.ID); err != nil || job.State != "failed" || count.Load() != 0 || s.Accounts["clerk"].ID == first {
		t.Fatal("new operator inherited previous authorization")
	}
	call(t, s, admin.Token, "plugins", `{"id":"example-crawler","enabled":true,"origin":"`+fixture.URL+`"}`, 200)
	request := `{"url":"` + fixture.URL + `/item/alpha","name":"crawler.bin","plugin":"example-crawler"}`
	if json.Unmarshal(call(t, s, op.Token, "jobs", request, 201), &j) != nil {
		t.Fatal("enqueue")
	}
	if err := s.db.Run(t.Context(), j.ID); err != nil || count.Load() != 1 {
		t.Fatal("crawler plan transfer")
	}
	if json.Unmarshal(call(t, s, op.Token, "jobs", strings.Replace(request, "crawler.bin", "another.bin", 1), 201), &j) != nil {
		t.Fatal("enqueue")
	}
	call(t, s, admin.Token, "plugins", `{"id":"example-crawler","enabled":false}`, 200)
	_ = s.db.Run(t.Context(), j.ID)
	if job, err := s.db.Get(j.ID); err != nil || job.State != "failed" || count.Load() != 1 {
		t.Fatal("sent after disable")
	}
}
