package console

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/geekjapan/JD-2J/internal/download"
)

const digestText = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// store writes rows the way every release has written them, without the column a later one adds.
func store(t *testing.T, dir string, insert func(func(id, name, state string, created int))) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, ".jd2j", "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Windows keeps the journal of the open queue in use, so a second connection has to truncate it as the queue does.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA journal_mode=TRUNCATE"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	insert(func(id, name, state string, created int) {
		total, sha, failure := -1, "", ""
		switch state {
		case "complete", "publishing":
			total, sha = 5, digestText
		case "failed":
			failure = "HTTP 404"
		}
		if _, err := tx.Exec(`INSERT INTO jobs(id,name,url,expected,size,priority,parts,state,created,total,sha,failure)
 VALUES(?,?,'https://download.invalid/x?signed=PRIVATE','',NULL,0,1,?,?,?,?,?)`, id, name, state, created, total, sha, failure); err != nil {
			t.Fatal(err)
		}
	})
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func storedServer(t *testing.T, insert func(func(id, name, state string, created int))) (*Server, *httptest.Server) {
	t.Helper()
	dir := privateDir(t)
	db, err := download.Open(dir, download.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store(t, dir, insert)
	ts := httptest.NewUnstartedServer(nil)
	s, err := New(db, "http://"+ts.Listener.Addr().String(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler = s
	ts.Start()
	t.Cleanup(ts.Close)
	return s, ts
}

// Released windows and scripts parse these two replies. The bytes were recorded from 506d407.
func TestReleasedListUnchanged(t *testing.T) {
	s, ts := storedServer(t, func(row func(string, string, string, int)) {
		for i, state := range []string{"complete", "queued", "running", "pausing", "paused", "cancelling", "cancelled", "publishing", "failed", "complete"} {
			row(fmt.Sprintf("JOB%d", i), fmt.Sprintf("%d&.bin", i), state, 100-i)
		}
	})
	p := pair(t, s, "reader")
	one := func(i int, state, total, received, tail string) string {
		return fmt.Sprintf(`{"id":"JOB%d","name":"%d\u0026.bin","state":"%s","priority":0,"parts":1,"total":%s,"received":%s,%s"retries":0}`, i, i, state, total, received, tail)
	}
	sha := `"sha256":"` + digestText + `",`
	jobs := "[" + strings.Join([]string{
		one(9, "complete", "5", "5", sha), one(8, "failed", "-1", "0", `"error":"transfer",`), one(7, "publishing", "5", "0", sha),
		one(6, "cancelled", "-1", "0", ""), one(5, "cancelling", "-1", "0", ""), one(4, "paused", "-1", "0", ""), one(3, "pausing", "-1", "0", ""),
		one(2, "running", "-1", "0", ""), one(1, "queued", "-1", "0", ""), one(0, "complete", "5", "5", sha),
	}, ",") + "]"
	if got := string(call(t, s, p.Token, "jobs", "", 200)); got != jobs+"\n" {
		t.Fatal("list changed", got)
	}
	_, frame, closeStream := stream(t, ts, p.Token, "events")
	defer closeStream()
	want := `data: {"jobs":` + jobs + `,"origins":{"example-crawler":"https://files.example","example-hoster":"https://files.example"},` +
		`"plugins":{"example-crawler":false,"example-hoster":false},"settings":{"parts":1,"priority":0,"notify":true},"sites":{}}` + "\n"
	if got := frame(); got != want {
		t.Fatal("event changed", got)
	}
}

func TestQueueBounded(t *testing.T) {
	const ended = 40000
	s, ts := storedServer(t, func(row func(string, string, string, int)) {
		for i := range ended {
			row(fmt.Sprintf("OLD%05d", i), fmt.Sprintf("archive-%06d.part01.rar", i), "complete", i)
		}
		row("LIVE", "live.bin", "paused", 1)
	})
	p := pair(t, s, "reader")
	raw := call(t, s, p.Token, "queue", "", 200)
	var got struct {
		Jobs   []download.Job
		Counts map[string]int
		Older  string
	}
	if err := json.Unmarshal(raw, &got); err != nil || len(raw) > 64<<10 {
		t.Fatal("window grows with the history", len(raw), err)
	}
	if len(got.Jobs) != 51 || got.Jobs[0].ID != "LIVE" || got.Jobs[1].ID != "OLD39999" || got.Older != got.Jobs[50].ID ||
		got.Counts["active"] != 1 || got.Counts["complete"] != ended {
		t.Fatal("unexpected window", len(got.Jobs), got.Counts, got.Older)
	}
	var page download.Page
	if err := json.Unmarshal(call(t, s, p.Token, "queue/older/"+got.Older, "", 200), &page); err != nil ||
		len(page.Jobs) != 50 || page.Jobs[0].ID != "OLD39949" || page.Older != "OLD39900" {
		t.Fatal("unexpected older page", len(page.Jobs), page.Older, err)
	}
	for _, id := range []string{"LIVE", "MISSING", "", "OLD39949/x"} {
		call(t, s, p.Token, "queue/older/"+id, "", 404)
	}
	_, frame, closeStream := stream(t, ts, p.Token, "queue/events")
	defer closeStream()
	first := frame()
	var event struct {
		Jobs   []download.Job
		Counts map[string]int
		Older  string
		Sites  map[string]string
	}
	if err := json.Unmarshal([]byte(first[6:]), &event); err != nil || len(first) > 64<<10 {
		t.Fatal("event grows with the history", len(first), err)
	}
	if !reflect.DeepEqual(event.Jobs, got.Jobs) || !reflect.DeepEqual(event.Counts, got.Counts) || event.Older != got.Older || event.Sites == nil {
		t.Fatal("event differs from the window")
	}
}
