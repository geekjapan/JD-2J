package download

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func ids(jobs []Job) []string {
	out := make([]string, len(jobs))
	for i, j := range jobs {
		out[i] = j.ID
	}
	return out
}

func store(t *testing.T, e *Engine, id, state string, created, finished any) {
	t.Helper()
	if _, err := e.db.Exec(`INSERT INTO jobs(id,name,url,expected,size,priority,parts,state,created,total,finished)
 VALUES(?,?,'https://download.invalid/x','',NULL,0,1,?,?,5,?)`, id, id+".bin", state, created, finished); err != nil {
		t.Fatal(err)
	}
}

// checkCounts compares the maintained counts with a full scan.
func checkCounts(t *testing.T, e *Engine) Counts {
	t.Helper()
	jobs, err := e.List()
	if err != nil {
		t.Fatal(err)
	}
	var want Counts
	for _, j := range jobs {
		switch {
		case j.State == "complete":
			want.Complete++
		case j.State == "cancelled":
			want.Cancelled++
		default:
			want.Active++
			if j.State == "running" {
				want.Running++
			}
			if j.State == "failed" {
				want.Failed++
			}
		}
	}
	q, err := e.Queue()
	if err != nil || q.Counts != want {
		t.Fatalf("counts %+v, want %+v: %v", q.Counts, want, err)
	}
	return want
}

func openFilled(t *testing.T) *Engine {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	e := openTest(t, private(t), srv, Options{})
	if _, err := e.db.Exec("PRAGMA synchronous=OFF"); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestHistoryPages(t *testing.T) {
	e := openFilled(t)
	// Ends are out of creation order, three share each instant, and the first forty predate the recorded time.
	for i := range 170 {
		var at any
		if i >= 40 {
			at = 1000 + (i*7%130)/3
		}
		store(t, e, fmt.Sprintf("END%03d", i), []string{"complete", "cancelled"}[i%2], 500-i, at)
	}
	store(t, e, "WAIT", "queued", 1, nil)
	q, err := e.Queue()
	if err != nil || len(q.Jobs) != 51 || q.Jobs[0].ID != "WAIT" {
		t.Fatal("window", len(q.Jobs), err)
	}
	checkCounts(t, e)
	seen, cursor := ids(q.Jobs[1:]), q.Older
	for i := 0; cursor != ""; i++ {
		// A job that ends while someone reads old pages must neither repeat nor hide a row.
		store(t, e, fmt.Sprintf("NEW%d", i), "complete", 5000+i, 5000+i)
		p, err := e.Older(cursor)
		if err != nil || len(p.Jobs) == 0 || len(p.Jobs) > FinishedRows {
			t.Fatal("page", len(p.Jobs), err)
		}
		seen, cursor = append(seen, ids(p.Jobs)...), p.Older
	}
	var want []string
	rows, err := e.db.Query("SELECT id FROM jobs WHERE id LIKE 'END%' ORDER BY COALESCE(finished,created) DESC,id DESC")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		want = append(want, id)
	}
	if len(want) != 170 || !slices.Equal(seen, want) {
		t.Fatal("pages lost, repeated or reordered jobs", len(seen))
	}
	for _, id := range []string{"WAIT", "MISSING", ""} {
		if _, err := e.Older(id); !errors.Is(err, ErrState) {
			t.Error("accepted cursor", id, err)
		}
	}
}

func TestWindowKeepsUrgentJobs(t *testing.T) {
	e := openFilled(t)
	for i := range ActiveRows + 20 {
		store(t, e, fmt.Sprintf("WAIT%03d", i), "queued", i, nil)
	}
	for i, state := range []string{"running", "failed", "paused"} {
		store(t, e, strings.ToUpper(state), state, 9000+i, nil)
	}
	q, err := e.Queue()
	if err != nil || len(q.Jobs) != ActiveRows || q.Counts.Active != ActiveRows+23 || q.Older != "" {
		t.Fatal("window", len(q.Jobs), q.Counts, err)
	}
	if got := ids(q.Jobs); got[0] != "WAIT000" || !slices.Equal(got[ActiveRows-3:], []string{"RUNNING", "FAILED", "PAUSED"}) {
		t.Fatal("urgent jobs left out or order changed", got[0], got[ActiveRows-4:])
	}
}

// An old job that ends now is the newest end. Every way to end a job counts once.
func TestHistoryFollowsRealJobs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveRange(w, r, payload, `"x"`) }))
	defer srv.Close()
	dir := private(t)
	e := openTest(t, dir, srv, Options{})
	first := add(t, e, Spec{URL: srv.URL, Name: "first"})
	second := add(t, e, Spec{URL: srv.URL, Name: "second", SHA256: hash(payload)})
	third := add(t, e, Spec{URL: srv.URL, Name: "third", SHA256: hash([]byte("other"))})
	if err := e.Run(t.Context(), second.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := e.Control(first.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Control(first.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	if err := e.Run(t.Context(), third.ID); !errors.Is(err, ErrIntegrity) {
		t.Fatal(err)
	}
	q, err := e.Queue()
	if err != nil || !slices.Equal(ids(q.Jobs), []string{third.ID, first.ID, second.ID}) {
		t.Fatal("order", ids(q.Jobs), err)
	}
	if c := checkCounts(t, e); c != (Counts{Active: 1, Failed: 1, Complete: 1, Cancelled: 1}) {
		t.Fatal("counts", c)
	}
}

func dropHistory(t *testing.T, e *Engine) {
	t.Helper()
	if _, err := e.db.Exec(`DROP TRIGGER job_added; DROP TRIGGER job_moved; DROP TRIGGER job_finished;
 DROP TABLE tally; DROP INDEX jobs_finished; ALTER TABLE jobs DROP COLUMN finished`); err != nil {
		t.Fatal(err)
	}
}

func TestReleasedQueueGainsHistory(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	dropHistory(t, e)
	for i, state := range []string{"complete", "queued", "cancelled", "failed", "complete"} {
		if _, err := e.db.Exec(`INSERT INTO jobs(id,name,url,expected,priority,parts,state,created) VALUES(?,?,'x','',0,1,?,?)`, fmt.Sprint("J", i), fmt.Sprint(i), state, i); err != nil {
			t.Fatal(err)
		}
	}
	before, err := e.List()
	if err != nil {
		t.Fatal(err)
	}
	// Several clients may open the same released queue at once. One of them prepares it.
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			other, err := Open(dir, Options{})
			if err != nil {
				t.Error(err)
				return
			}
			defer other.Close()
			q, err := other.Queue()
			if err != nil || !slices.Equal(ids(q.Jobs), []string{"J1", "J3", "J4", "J2", "J0"}) {
				t.Error("window", ids(q.Jobs), err)
			}
		})
	}
	group.Wait()
	after, err := e.List()
	if err != nil || !slices.Equal(before, after) {
		t.Fatal("jobs changed", err)
	}
	checkCounts(t, e)
	var version int
	if err := e.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 3 {
		t.Fatal("released clients refuse this version", version, err)
	}
}

// Reading must not scan the finished jobs. Only the recent and older pages touch them, through their index.
func TestHistoryPlans(t *testing.T) {
	e := openFilled(t)
	for name, q := range map[string]struct {
		query string
		args  []any
	}{
		"pending": {pendingQuery, []any{"", ""}}, "recover": {recoverQuery, nil}, "active": {activeQuery, []any{ActiveRows}},
		"recent": {recentQuery, []any{FinishedRows}}, "older": {olderQuery, []any{1, "x", FinishedRows}},
	} {
		rows, err := e.db.Query("EXPLAIN QUERY PLAN "+q.query, q.args...)
		if err != nil {
			t.Fatal(name, err)
		}
		var plan []string
		for rows.Next() {
			var a, b, c int
			var detail string
			if err := rows.Scan(&a, &b, &c, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		text := strings.Join(plan, "; ")
		for _, step := range plan {
			indexed := strings.Contains(step, "INDEX active_name") || strings.Contains(step, "INDEX jobs_finished") || strings.Contains(step, "sqlite_autoindex")
			if strings.HasPrefix(step, "SCAN jobs") && !indexed {
				t.Error(name, "scans every job:", text)
			}
		}
		if (name == "recent" || name == "older") && strings.Contains(text, "TEMP B-TREE") {
			t.Error(name, "sorts the whole history:", text)
		}
		if name == "older" && !strings.Contains(text, "SEARCH jobs USING INDEX jobs_finished (<expr><?)") {
			t.Error("older pages walk from the newest end:", text)
		}
		t.Log(name, text)
	}
}

func TestRestartRemovesOnlyFinishedStages(t *testing.T) {
	dir := private(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	e := openTest(t, dir, srv, Options{})
	for _, id := range []string{"complete", "cancelled", "cancelling", "paused", "failed", "publishing"} {
		store(t, e, id, id, 1, nil)
	}
	stages := func(id string) []string {
		return []string{filepath.Join(dir, stageName(id)), filepath.Join(dir, stageName(id)+".verified")}
	}
	kept := []string{"paused", "failed", "publishing", "unknown"}
	for _, id := range append([]string{"complete", "cancelled", "cancelling"}, kept...) {
		for _, path := range stages(id) {
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	stop := errors.New("stop")
	if err := e.Watch(t.Context(), func(context.Context) error { return stop }, nil); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	for _, id := range []string{"complete", "cancelled", "cancelling"} {
		for _, path := range stages(id) {
			absent(t, path)
		}
	}
	for _, id := range kept {
		for _, path := range stages(id) {
			if _, err := os.Lstat(path); err != nil {
				t.Error("removed a file still in use", path)
			}
		}
	}
	state(t, e, "cancelling", "cancelled")
	checkCounts(t, e)
}
