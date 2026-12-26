//go:build cgo

// JD-2J native window. The UI thread owns the widgets, the controller owns the connection.
package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/internal/download"
)

const (
	label = iota
	heading
	button
	entry
	secret
	memo
	choice
	list
)
const (
	idle = iota
	connect
	refresh
	propose
	confirm
	discard
	pause
	resume
	cancelJob
	save
	connection
	source
	site
	address
	file
	size
	hash
	review
	queue
	queueTitle
	parts
	priority
	notify
	notice
	selected
	older
	newest
	firstLabel
)

func layout() {
	labelID := firstLabel
	title := func(kind int, s string, x, y, w int) { create(labelID, kind, s, x, y, w, 28); labelID++ }
	title(heading, "JD-2J", 24, 16, 90)
	create(connection, label, "接続先", 124, 16, 634, 28)
	create(connect, button, "接続", 764, 12, 152, 36)

	title(heading, "新しいダウンロード", 24, 66, 420)
	// Windows names a control after the label created just before it, so each label precedes its control.
	title(label, "取得方法", 24, 101, 246)
	create(source, choice, "取得方法", 24, 130, 248, 36)
	title(label, "サイト設定", 282, 101, 158)
	create(site, choice, "サイト設定", 282, 130, 162, 36)
	title(label, "URL", 24, 176, 72)
	create(address, secret, "取得先 URL（非表示）", 104, 172, 340, 36)
	title(label, "保存名", 24, 218, 72)
	create(file, entry, "省略時は自動", 104, 214, 340, 36)
	rename(file, "保存名")
	title(label, "サイズ", 24, 260, 72)
	create(size, entry, "例 1048576", 104, 256, 182, 36)
	rename(size, "サイズ（バイト）")
	title(label, "バイト（任意）", 296, 260, 148)
	title(label, "SHA-256", 24, 302, 78)
	create(hash, entry, "64 桁（任意）", 104, 298, 340, 36)
	rename(hash, "SHA-256")
	create(propose, button, "取得条件を確認", 24, 344, 420, 36)
	create(review, memo, "取得先と保存条件", 24, 389, 420, 128)
	create(discard, button, "見送る", 24, 528, 148, 38)
	create(confirm, button, "承認して保存", 184, 528, 260, 38)

	title(heading, "転送キュー", 476, 66, 140)
	create(older, button, "以前", 624, 62, 92, 36)
	create(newest, button, "最新", 724, 62, 92, 36)
	create(refresh, button, "更新", 824, 62, 92, 36)
	create(queueTitle, label, "件数", 476, 102, 440, 24)
	create(queue, list, "転送キュー", 476, 130, 440, 170)
	create(selected, label, "選択中のジョブ", 476, 308, 440, 28)
	create(pause, button, "一時停止", 476, 345, 140, 36)
	create(resume, button, "再開", 626, 345, 140, 36)
	create(cancelJob, button, "中止", 776, 345, 140, 36)
	title(heading, "既定の設定", 476, 402, 426)
	title(label, "分割数  1–16", 476, 436, 130)
	create(parts, entry, "分割数", 476, 468, 130, 36)
	title(label, "優先度  −10–10", 618, 436, 144)
	create(priority, entry, "優先度", 618, 468, 144, 36)
	title(label, "通知", 776, 436, 140)
	create(notify, choice, "通知", 776, 468, 140, 36)
	fill(notify, []string{"オフ", "オン"}, 0)
	create(save, button, "設定を保存", 476, 528, 440, 38)
	create(notice, label, "操作案内", 24, 586, 892, 32)
}

type screen struct {
	view
	origin         string
	plugins, sites []string
	row            int
	busy           bool
}

func at(names []string, i int) string {
	if i >= 0 && i < len(names) {
		return names[i]
	}
	return ""
}

func (s *screen) job() download.Job {
	i := selection(queue)
	if i >= 0 && i < len(s.jobs) {
		return s.jobs[i]
	}
	return download.Job{}
}

var states = map[string]string{"queued": "待機", "running": "転送中", "paused": "一時停止", "pausing": "停止中",
	"cancelling": "中止中", "cancelled": "中止済み", "failed": "失敗", "publishing": "保存中", "complete": "完了"}

func rowText(j download.Job) string {
	progress := fmt.Sprintf("%d B", j.Received)
	if j.Total > 0 {
		progress = fmt.Sprintf("%.1f%%", 100*float64(j.Received)/float64(j.Total))
	}
	return fmt.Sprintf("%s　%s　%s", states[j.State], progress, j.Name)
}

// One line of the selected job. A daemon of another version may send a reason this window does not know.
func failureText(j download.Job) string {
	switch j.Failure {
	case "collision":
		return "保存名が重複。中止し、別の名前で登録し直してください。"
	case "integrity":
		return "ハッシュ等不一致か受信分の変更。中止し、確認して再登録を。"
	case "unavailable":
		return fmt.Sprintf("配信元エラー、再試行 %d 回で打切り。後で再開してください。", j.Retries)
	}
	return "転送失敗。配信元・空き容量・ハッシュを確認してください。"
}

func (s *screen) buttons() {
	writer := !s.busy && (s.role == "admin" || s.role == "operator")
	admin := !s.busy && s.role == "admin" && s.plan == nil
	enable(connect, !s.busy)
	enable(refresh, !s.busy && s.role != "")
	enable(older, !s.busy && s.older != "")
	enable(newest, !s.busy && s.past)
	for _, id := range []int{address, file, size, hash, source, site, propose} {
		enable(id, writer && s.plan == nil)
	}
	for _, id := range []int{parts, priority, notify, save} {
		enable(id, admin)
	}
	enable(confirm, writer && s.plan != nil)
	enable(discard, writer && s.plan != nil)
	j := s.job()
	enable(pause, writer && (j.State == "queued" || j.State == "running"))
	enable(resume, writer && (j.State == "paused" || j.State == "failed" && j.Failure != "expired"))
	enable(cancelJob, writer && j.ID != "" && j.State != "complete" && j.State != "cancelled" && j.State != "publishing" && j.State != "cancelling")
	info := "操作する転送を選択してください。"
	if j.ID != "" {
		info = fmt.Sprintf("%s  /  %d B  /  優先度 %d", j.Name, j.Received, j.Priority)
	}
	if j.Failure == "expired" {
		info = "期限切れ。中止して取得条件をもう一度確認してください。"
	} else if j.State == "failed" {
		info = failureText(j)
	}
	set(selected, info)
	s.row = selection(queue)
}

func (s *screen) apply(v view, op int) {
	if v.role != s.role || v.code != s.code || op == connect || op == refresh || op == save || s.plugins == nil {
		role := map[string]string{"": "未接続", "admin": "管理者", "reader": "閲覧のみ", "operator": "操作可"}[v.role]
		caption := "接続"
		if v.code != "" {
			role = "接続コード  " + v.code
			caption = "申請を取り消す"
		} else if v.role != "" {
			caption = "切断"
		}
		set(connection, s.origin+"　｜　"+role)
		set(connect, caption)
		plugin := at(s.plugins, selection(source))
		account := at(s.sites, selection(site))
		s.plugins = v.prefs.options()
		s.sites = []string{""}
		for name := range v.prefs.Sites {
			s.sites = append(s.sites, name)
		}
		sort.Strings(s.sites)
		fill(source, append([]string{"直接取得"}, s.plugins[1:]...), max(0, slices.Index(s.plugins, plugin)))
		fill(site, append([]string{"なし"}, s.sites[1:]...), max(0, slices.Index(s.sites, account)))
		opts := v.prefs.Settings
		set(parts, strconv.Itoa(opts.Parts))
		set(priority, strconv.Itoa(opts.Priority))
		if opts.Notify {
			choose(notify, 1)
		} else {
			choose(notify, 0)
		}
		if v.role == "" {
			for _, id := range []int{parts, priority, address, file, size, hash} {
				set(id, "")
			}
		}
	}
	if op == propose {
		set(address, "")
	}
	if op == confirm && v.plan == nil {
		for _, id := range []int{file, size, hash} {
			set(id, "")
		}
	}
	if s.plan != v.plan || op == connect || op == idle && v.role == "" {
		text := summary(v.plan)
		if runtime.GOOS == "windows" {
			text = strings.ReplaceAll(text, "\n", "\r\n")
		}
		set(review, text)
	}
	if s.jobs != nil && slices.EqualFunc(v.jobs, s.jobs, func(a, b download.Job) bool { return a.ID == b.ID }) {
		for i, j := range v.jobs {
			if j != s.jobs[i] {
				updateRow(i, rowText(j))
			}
		}
	} else {
		current := s.job().ID
		labels := make([]string, len(v.jobs))
		index := -1
		for i, j := range v.jobs {
			labels[i] = rowText(j)
			if j.ID == current {
				index = i
			}
		}
		fill(queue, labels, index)
	}
	s.view = v
	set(queueTitle, s.title())
	set(notice, s.message)
	s.buttons()
}

func (s *screen) capture(id int) command {
	a := command{id: id}
	switch id {
	case connect:
		a.url = s.origin
		a.leaving = s.code != "" || s.role != ""
	case propose:
		a.url = strings.TrimSpace(get(address))
		a.name = get(file)
		a.size = strings.TrimSpace(get(size))
		a.digest = strings.TrimSpace(get(hash))
		a.plugin = at(s.plugins, selection(source))
		a.site = at(s.sites, selection(site))
	case save:
		a.parts = get(parts)
		a.priority = get(priority)
		a.notify = selection(notify) == 1
	case pause, resume, cancelJob:
		a.job = s.job().ID
	case confirm, discard:
		if s.plan != nil {
			a.plan = s.plan.ID
		}
	}
	return a
}

func init() { runtime.LockOSThread() }

func local(origin string) bool {
	u, err := console.Endpoint(origin)
	return err == nil && u.Scheme == "http" && u.Hostname() == "127.0.0.1"
}

func run(origin string) bool {
	if !openWindow() {
		return false
	}
	layout()
	s := screen{origin: origin}
	s.apply(view{message: "「接続」を選び、デーモンの端末で接続を承認してください。"}, connect)
	if !present() {
		return false
	}
	fmt.Println("ready")
	ctx, stop := context.WithCancel(context.Background())
	requests := make(chan command, 1)
	results := make(chan view)
	go new(controller).run(ctx, requests, results)
	defer func() {
		stop()
		for range results {
		}
	}()
	probe := newProbe()
	next := time.Now()
	var sent []int
	for {
		action := poll()
		if action < 0 {
			return true
		}
		a := s.capture(action)
		select {
		case v := <-results:
			op := sent[0]
			sent = sent[1:]
			if op != idle {
				s.busy = false
			}
			s.apply(v, op)
			next = time.Now().Add(time.Second)
			if s.code != "" {
				next = time.Now().Add(300 * time.Millisecond)
			}
		default:
		}
		if s.row != selection(queue) {
			s.buttons()
		}
		if action == 0 && len(sent) == 0 {
			action = probe(&s)
			a = s.capture(action)
		}
		if action < 0 {
			return true
		}
		if !s.busy && (action > 0 || len(sent) == 0 && (s.role != "" || s.code != "") && time.Now().After(next)) {
			requests <- a
			sent = append(sent, action)
			if action != idle {
				s.busy = true
				s.buttons()
			}
		}
		wait(16)
	}
}

func main() {
	if len(os.Args) != 2 || !local(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "usage: native http://127.0.0.1:PORT")
		os.Exit(2)
	}
	if !run(os.Args[1]) {
		fmt.Fprintln(os.Stderr, "native: could not open the application window")
		os.Exit(1)
	}
}
