package console

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/geekjapan/JD-2J/internal/download"
)

// Every release since the first has stored the same failure text. Old queues must classify without a migration.
func TestStoredFailureReasons(t *testing.T) {
	stored := map[string]string{
		"destination already exists": "collision", "content verification failed": "integrity",
		"HTTP 503": "unavailable", "HTTP 429": "unavailable", "transfer interrupted": "unavailable",
		"HTTP 404": "transfer", "HTTP 5030": "transfer", "HTTP 503 https://download.invalid/PRIVATE": "transfer",
		"unexpected response": "transfer", "source connection rejected": "transfer", "context deadline exceeded": "transfer", "written by a later release": "transfer",
	}
	for _, setup := range []string{"", "DROP TABLE withheld; PRAGMA user_version=2"} {
		dir := privateDir(t)
		db, err := download.Open(dir, download.Options{})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{}
		file, err := sql.Open("sqlite", filepath.Join(dir, ".jd2j", "queue.db"))
		if err != nil {
			t.Fatal(err)
		}
		// Windows keeps the journal of the open queue in use, so this connection has to truncate it as the queue does.
		file.SetMaxOpenConns(1)
		if _, err = file.Exec("PRAGMA journal_mode=TRUNCATE"); err != nil {
			t.Fatal(err)
		}
		for text, reason := range stored {
			job, err := db.Add(download.Spec{URL: "https://download.invalid/x", Name: "file-" + reason + "-" + text[len(text)-3:]})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = file.Exec("UPDATE jobs SET state='failed',failure=? WHERE id=?", text, job.ID); err != nil {
				t.Fatal(err)
			}
			want[job.ID] = reason
		}
		if _, err = file.Exec(setup); err != nil || file.Close() != nil || db.Close() != nil {
			t.Fatal("setup", err)
		}
		if db, err = download.Open(dir, download.Options{}); err != nil {
			t.Fatal(err)
		}
		s, err := New(db, local, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		token := pair(t, s, "operator").Token
		var jobs []download.Job
		if err = json.Unmarshal(call(t, s, token, "jobs", "", 200), &jobs); err != nil {
			t.Fatal(err)
		}
		// The windows read the bounded list, scripts the whole one. Both must give the same reasons.
		same := func(path string, jobs []download.Job, count int) {
			t.Helper()
			if len(jobs) != count {
				t.Fatalf("%s returned %d jobs, want %d", path, len(jobs), count)
			}
			for _, j := range jobs {
				if j.Failure != want[j.ID] {
					t.Errorf("%s: %s reported %q, want %q", path, j.Name, j.Failure, want[j.ID])
				}
			}
		}
		same("jobs", jobs, len(stored))
		var queue download.Queue
		if err = json.Unmarshal(call(t, s, token, "queue", "", 200), &queue); err != nil || queue.Counts.Failed != len(stored) {
			t.Fatal("unexpected queue", queue.Counts, err)
		}
		same("queue", queue.Jobs, len(stored))
		for i, j := range jobs {
			call(t, s, token, "control", `{"id":"`+j.ID+`","action":"`+[]string{"resume", "cancel"}[i%2]+`"}`, 200)
		}
		// A cancelled job keeps its reason on the pages of finished ones.
		if err = json.Unmarshal(call(t, s, token, "queue", "", 200), &queue); err != nil {
			t.Fatal(err)
		}
		newest := queue.Jobs[slices.IndexFunc(queue.Jobs, download.Job.Finished)]
		var page download.Page
		if err = json.Unmarshal(call(t, s, token, "queue/older/"+newest.ID, "", 200), &page); err != nil {
			t.Fatal(err)
		}
		same("queue/older", append(page.Jobs, newest), len(stored)/2)
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCollisionReason(t *testing.T) {
	s := testServer(t, local)
	token := pair(t, s, "operator").Token
	call(t, s, token, "jobs", sample, 201)
	stale := decision(preparePlan(t, s, token, sample), true)
	for _, attempt := range []struct{ path, body, reason string }{
		{"jobs", sample, "collision"}, {"confirm", stale, "collision"}, {"confirm", stale, ""},
	} {
		var got struct {
			Error  int
			Reason string
		}
		if err := json.Unmarshal(call(t, s, token, attempt.path, attempt.body, 409), &got); err != nil || got.Error != 409 || got.Reason != attempt.reason {
			t.Errorf("%s returned %+v, want reason %q", attempt.path, got, attempt.reason)
		}
	}
}
