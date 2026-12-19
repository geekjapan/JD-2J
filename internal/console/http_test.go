package console

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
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
	db, err := download.Open(privateDir(t), download.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s, err := New(db, origin, "", nil)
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
	for _, path := range []string{"jobs", "control", "settings", "accounts", "plugins", "preview", "leave"} {
		call(t, s, "", path, sample, 401)
	}
	for _, path := range []string{"jobs", "events", "admin", "session", "settings"} {
		call(t, s, "", path, "", 401)
	}
	p := pair(t, s, "")
	call(t, s, p.Token, "jobs", sample, 403)
	call(t, s, p.Token, "events", "", 401)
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
		for _, path := range []string{"settings", "accounts", "plugins"} {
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
	for _, body := range []string{`{"name":"operator","role":"reader"}`, `{"name":"test","role":"admin"}`, `{"name":"!","role":"reader"}`} {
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
	if err != nil || next.Settings.Parts != 3 || next.Accounts["team"] != "reader" || !next.Plugins["example-hoster"] {
		t.Fatal("did not restore settings")
	}
	call(t, next, admin.Token, "session", "", 401)
	call(t, s, admin.Token, "accounts", `{"name":"team","role":"remove"}`, 200)
	call(t, s, member.Token, "jobs", "", 401)
	call(t, s, admin.Token, "leave", "{}", 200)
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
	for range 32 {
		pair(t, s, "")
	}
	call(t, s, "", "pair", "{}", 429)
	s.window, s.count = time.Now(), 120
	call(t, s, "", "jobs", "", 429)
	for range 110 {
		s.Command("grant PRIVATE admin")
	}
	if len(s.log) != 100 || s.log[0].Action != "rejected" {
		t.Fatal("unbounded or unsafe audit")
	}
}

func TestEventStreamAndRevocation(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	s := testServer(t, "http://"+ts.Listener.Addr().String())
	ts.Config.Handler = s
	ts.Start()
	defer ts.Close()
	p := pair(t, s, "admin")
	r, err := http.NewRequestWithContext(t.Context(), "GET", ts.URL+"/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+p.Token)
	client := ts.Client()
	client.Timeout = 8 * time.Second
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal("events unavailable")
	}
	scan := bufio.NewReader(res.Body)
	frame := func() string {
		line, err := scan.ReadString('\n')
		blank, sep := scan.ReadString('\n')
		if err != nil || sep != nil || blank != "\n" || !strings.HasPrefix(line, "data: ") || !json.Valid([]byte(line[6:])) || strings.Contains(line, "PRIVATE") || strings.Contains(line, p.Token) {
			t.Fatal("invalid event")
		}
		return line
	}
	if !strings.Contains(frame(), `"jobs":[]`) {
		t.Fatal("missing first snapshot")
	}
	start := time.Now()
	call(t, s, p.Token, "jobs", sample, 201)
	if !strings.Contains(frame(), "a.bin") {
		t.Fatal("missing update")
	}
	t.Log("snapshot latency (us)", time.Since(start).Microseconds())
	if !s.Command("revoke " + p.Code) {
		t.Fatal("revoke")
	}
	if _, err = scan.ReadByte(); err != io.EOF {
		t.Fatal("session still streaming")
	}
}
