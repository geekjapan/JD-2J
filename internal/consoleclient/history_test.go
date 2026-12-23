package consoleclient

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/geekjapan/JD-2J/internal/download"
)

// daemon answers with fixed bodies and records each requested path. A missing body is a 404.
func daemon(t *testing.T, replies map[string]string) (*Client, func() string) {
	t.Helper()
	var lock sync.Mutex
	var paths []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1/")
		lock.Lock()
		paths = append(paths, path)
		lock.Unlock()
		body, ok := replies[path]
		if !ok {
			w.WriteHeader(404)
			io.WriteString(w, `{"error":404}`)
			return
		}
		if strings.HasSuffix(path, "events") {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return &Client{client: s.Client(), origin: s.URL, token: "SECRET"}, func() string {
		lock.Lock()
		defer lock.Unlock()
		defer func() { paths = nil }()
		return strings.Join(paths, " ")
	}
}

func jobs(count int, active ...int) string {
	var list strings.Builder
	list.WriteByte('[')
	for i := range count {
		if i > 0 {
			list.WriteByte(',')
		}
		state := "complete"
		for _, n := range active {
			if n == i {
				state = "running"
			}
		}
		fmt.Fprintf(&list, `{"id":"J%d","name":"archive-%06d.part01.rar","state":"%s","priority":0,"parts":1,"total":5,"received":5,"sha256":"%064d","retries":0}`, i, i, state, 0)
	}
	return list.String() + "]\n"
}

func TestQueueFromBothDaemons(t *testing.T) {
	p, paths := daemon(t, map[string]string{"queue": `{"jobs":[{"id":"A","state":"paused"}],"counts":{"active":1,"complete":70},"older":"B"}`,
		"queue/older/B": `{"jobs":[{"id":"C","state":"complete"}],"older":""}`})
	q, err := p.Queue(t.Context())
	if err != nil || len(q.Jobs) != 1 || q.Counts.Complete != 70 || q.Older != "B" || paths() != "queue" {
		t.Fatal("window", q, err)
	}
	if page, err := p.Older(t.Context(), q.Older); err != nil || len(page.Jobs) != 1 || page.Older != "" {
		t.Fatal("older page", page, err)
	}
	if _, err := p.Older(t.Context(), "../jobs"); err == nil || paths() != "queue/older/B" {
		t.Fatal("requested a path from a daemon reply")
	}

	for _, test := range []struct {
		count int
		err   error
	}{{120, nil}, {45000, ErrOutdated}} {
		p, paths := daemon(t, map[string]string{"jobs": jobs(test.count, 0, 7, 119)})
		for range 2 {
			q, err := p.Queue(t.Context())
			last := test.count - 1
			if test.count == 120 {
				last = 118
			}
			if !errors.Is(err, test.err) || len(q.Jobs) != 3+download.FinishedRows || q.Jobs[2].ID != "J119" || q.Jobs[3].ID != fmt.Sprint("J", last) ||
				q.Jobs[52].ID != fmt.Sprint("J", last-49) || q.Counts != (download.Counts{Active: 3, Running: 3, Complete: test.count - 3}) || q.Older != "" {
				t.Fatal("released daemon", test.count, len(q.Jobs), q.Counts, err)
			}
		}
		if got := paths(); got != "queue jobs jobs" {
			t.Fatal("probed the same daemon again", got)
		}
	}
}

func TestListLimits(t *testing.T) {
	for name, test := range map[string]struct {
		body    string
		err     error
		written bool
	}{
		"empty": {"[]\n", nil, true}, "short": {jobs(3), nil, true}, "long": {jobs(45000), ErrOutdated, true},
		"object": {"{}\n", ErrRemote, false}, "cut": {strings.TrimSuffix(jobs(3), "]\n"), ErrRemote, false},
		"trailing": {"[]\n[]", ErrRemote, false}, "reflected": {`[{"id":"SECRET"}]`, ErrRemote, false},
		"huge job": {`[{"id":"` + strings.Repeat("A", jobLimit) + `"}]`, ErrRemote, false},
	} {
		p, _ := daemon(t, map[string]string{"jobs": test.body})
		var out strings.Builder
		if err := p.List(t.Context(), &out); !errors.Is(err, test.err) {
			t.Error(name, err)
		}
		if want := map[bool]string{true: test.body}[test.written]; out.String() != want {
			t.Error(name, "wrote", out.Len(), "of", len(want))
		}
	}
	p, _ := daemon(t, map[string]string{"jobs": jobs(45000), "queue": "{}"})
	if err := p.List(t.Context(), io.Discard); err != nil {
		t.Error("advised to update a current daemon", err)
	}
}

func TestEventsFromBothDaemons(t *testing.T) {
	for name, test := range map[string]struct {
		replies     map[string]string
		output, saw string
		err         error
	}{
		"current":  {map[string]string{"queue/events": "data: {\"new\":1}\n\n", "events": "data: {}\n\n"}, "{\"new\":1}\n", "queue/events", nil},
		"released": {map[string]string{"events": "data: {\"old\":1}\n\n"}, "{\"old\":1}\n", "queue/events events", nil},
		"outgrown": {map[string]string{"events": "data: \"" + strings.Repeat("A", replyLimit) + "\"\n\n"}, "", "queue/events events", ErrOutdated},
	} {
		p, paths := daemon(t, test.replies)
		var out strings.Builder
		if err := p.Events(t.Context(), &out, true); !errors.Is(err, test.err) || out.String() != test.output || paths() != test.saw {
			t.Error(name, err, out.Len())
		}
	}
}

// The native window tells an empty queue from one it has not read yet, to notice the first job that ends.
func TestQueueEmptyFromOldDaemon(t *testing.T) {
	p, _ := daemon(t, map[string]string{"jobs": "[]\n"})
	if q, err := p.Queue(t.Context()); err != nil || q.Jobs == nil || len(q.Jobs) != 0 {
		t.Fatal("empty queue", q, err)
	}
}
