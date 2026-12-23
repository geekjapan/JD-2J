//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/internal/consoleclient"
	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/filename"
	"github.com/geekjapan/JD-2J/internal/network"
)

type preferences struct {
	Settings console.Settings
	Plugins  map[string]bool
	Crawlers map[string]string
	Sites    map[string]string
}

func (p preferences) options() []string {
	ids := []string{""}
	for id, enabled := range p.Plugins {
		if enabled {
			ids = append(ids, id)
		}
	}
	for id := range p.Crawlers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// The rows are one window of the queue, or one page of finished jobs when past is set. The counts cover every job.
type view struct {
	code, role, message string
	prefs               preferences
	jobs                []download.Job
	counts              download.Counts
	older               string
	past                bool
	plan                *console.PlanSummary
}

func (v view) title() string {
	if v.role == "" {
		return ""
	}
	ended := 0
	for _, j := range v.jobs {
		if j.Finished() {
			ended++
		}
	}
	c := v.counts
	text := fmt.Sprintf("未完了 %d 件", c.Active)
	if active := len(v.jobs) - ended; !v.past && active < c.Active {
		text += fmt.Sprintf("のうち %d 件", active)
	}
	text += fmt.Sprintf("　完了 %d", c.Complete)
	if c.Cancelled > 0 {
		text += fmt.Sprintf("・中止 %d", c.Cancelled)
	}
	text += " 件"
	if v.past {
		text += fmt.Sprintf("のうち以前の %d 件", ended)
	} else if ended < c.Complete+c.Cancelled {
		text += fmt.Sprintf("のうち新しい %d 件", ended)
	}
	return text
}

type command struct {
	id                                                                int
	job, plan, url, name, plugin, site, size, digest, parts, priority string
	notify, leaving                                                   bool
}

type controller struct {
	view
	client         *consoleclient.Client
	paired         time.Time
	revocationCode string
	latest         []download.Job // The last window, compared for notices even while a page is shown.
	outdated       bool
}

func (c *controller) leave() bool {
	what, message := "切断", "切断しました。転送はデーモンで続きます。"
	if c.code != "" {
		what, message = "申請の取消し", "接続の申請を取り消しました。"
	}
	c.view = view{message: message}
	ok := c.client == nil || c.client.Close() == nil
	if !ok {
		c.message = what + "を確認できません。デーモンで revoke " + c.revocationCode + " を実行してから再接続してください。"
	}
	c.client, c.revocationCode, c.latest, c.outdated = nil, "", nil, false
	return ok
}

func (c *controller) call(ctx context.Context, route string, input, output any) error {
	var body []byte
	if input != nil {
		var err error
		body, err = json.Marshal(input)
		if err != nil {
			return consoleclient.ErrRemote
		}
	}
	raw, err := c.client.Call(ctx, route, string(body))
	if err != nil {
		return err
	}
	if output != nil && json.Unmarshal(raw, output) != nil {
		return consoleclient.ErrRemote
	}
	return nil
}

func (c *controller) update(ctx context.Context, reload bool) error {
	role, err := c.client.Role(ctx)
	if err != nil {
		return err
	}
	if role == "" {
		if c.role != "" || time.Since(c.paired) > 2*time.Minute {
			return consoleclient.HTTPError(401)
		}
		return nil
	}
	if role != c.role || reload {
		var prefs preferences
		if err = c.call(ctx, "settings", nil, &prefs); err != nil {
			return err
		}
		if role != c.role {
			c.message = "接続しました。URL を入力して取得条件を確認してください。"
			if role == "reader" {
				c.message = "閲覧専用です。転送の操作にはデーモンで操作権限を付与してください。"
			}
			c.plan = nil
		}
		c.prefs = prefs
		c.role, c.code = role, ""
	}
	if c.plan != nil && time.Now().UnixMilli() >= c.plan.Expires {
		c.plan = nil
		c.message = "計画の期限が切れました。もう一度確認してください。"
	}
	window, err := c.client.Queue(ctx)
	outdated := errors.Is(err, consoleclient.ErrOutdated)
	if err != nil && !outdated {
		return err
	}
	jobs := window.Jobs
	if !displayable(jobs) {
		return consoleclient.ErrRemote
	}
	if !reload && c.prefs.Settings.Notify && c.plan == nil && c.latest != nil {
		previous := make(map[string]string, len(c.latest))
		for _, j := range c.latest {
			previous[j.ID] = j.State
		}
		for _, j := range jobs {
			if (j.State == "complete" || j.State == "failed") && previous[j.ID] != j.State {
				c.message = states[j.State] + "  " + j.Name
				break
			}
		}
	}
	// The job that makes the list too long has usually just finished. This matters more than its notice.
	if outdated && !c.outdated {
		c.message = "履歴が多く、古い版のデーモンでは一部しか表示できません。デーモンを更新してください。"
	}
	c.outdated = outdated
	c.latest, c.counts = jobs, window.Counts
	if !c.past {
		c.jobs, c.older = jobs, window.Older
	}
	return nil
}

func displayable(jobs []download.Job) bool {
	for _, j := range jobs {
		if !filename.Valid(j.Name) || j.ID == "" || states[j.State] == "" {
			return false
		}
	}
	return true
}

func (c *controller) act(ctx context.Context, a command) error {
	if a.id == connect {
		if a.leaving || c.client != nil {
			c.leave()
			return nil
		}
		p, code, err := consoleclient.Open(ctx, a.url)
		if err != nil {
			return err
		}
		c.client, c.paired, c.revocationCode = p, time.Now(), code
		c.view = view{code: code, message: "デーモンで上のコードを照合し、権限を付与してください。"}
		return nil
	}
	if c.client == nil {
		return nil
	}
	if a.id == older {
		page, err := c.client.Older(ctx, c.older)
		if err != nil {
			return err
		}
		if !displayable(page.Jobs) {
			return consoleclient.ErrRemote
		}
		c.jobs, c.older, c.past = page.Jobs, page.Older, true
		return nil
	}
	if a.id == refresh || a.id == newest || a.id == idle {
		c.past = c.past && a.id == idle
		c.outdated = c.outdated && a.id != refresh
		return c.update(ctx, a.id == refresh)
	}
	if c.role != "admin" && c.role != "operator" {
		return consoleclient.HTTPError(403)
	}
	switch a.id {
	case propose:
		if c.plan != nil || !slices.Contains(c.prefs.options(), a.plugin) {
			return consoleclient.HTTPError(409)
		}
		u, err := network.Parse(a.url)
		if err != nil {
			return consoleclient.HTTPError(400)
		}
		input := map[string]any{"url": a.url, "plugin": a.plugin, "site": a.site, "sha256": a.digest}
		if a.name != "" {
			input["name"] = a.name
		}
		if a.size != "" {
			size, err := strconv.ParseInt(a.size, 10, 64)
			if err != nil || size < 0 {
				return consoleclient.HTTPError(400)
			}
			input["size"] = size
		}
		var p console.PlanSummary
		if err = c.call(ctx, "plan", input, &p); err != nil {
			return err
		}
		_, installed := c.prefs.Crawlers[a.plugin]
		seq, seqErr := strconv.ParseUint(p.Sequence, 10, 64)
		spec := download.Spec{URL: a.url, Name: p.Name, SHA256: p.SHA256, Size: p.Size, Parts: p.Parts, Priority: p.Priority}
		if installed != (p.Sequence != "") || installed && (seqErr != nil || seq == 0 || p.Method != "GET" || p.Resume == nil || *p.Resume || p.Parts != 1) ||
			len(p.ID) < 26 || !consoleclient.SafeText(p.ID) || spec.Validate() != nil || p.Origin != network.Origin(u) ||
			p.Plugin != a.plugin || p.Site != a.site || p.Parts < 1 || p.Expires <= time.Now().UnixMilli() ||
			a.name != "" && p.Name != a.name || a.digest != "" && !strings.EqualFold(a.digest, p.SHA256) ||
			a.size != "" && (p.Size == nil || *p.Size != input["size"]) {
			return consoleclient.ErrRemote
		}
		c.plan = &p
		c.message = "取得先と保存条件を確認し、承認または見送りを選んでください。"
		return nil
	case confirm, discard:
		if c.plan == nil || c.plan.ID != a.plan {
			return consoleclient.HTTPError(409)
		}
		c.plan = nil
		approve := a.id == confirm
		if err := c.call(ctx, "confirm", map[string]any{"id": a.plan, "approve": approve}, nil); err != nil {
			return err
		}
		c.message = "計画を見送りました。"
		if approve {
			c.message = "キューに登録しました。"
		}
	case pause, resume, cancelJob:
		if a.job == "" {
			return consoleclient.HTTPError(400)
		}
		op := map[int]string{pause: "pause", resume: "resume", cancelJob: "cancel"}[a.id]
		if err := c.call(ctx, "control", map[string]string{"id": a.job, "action": op}, nil); err != nil {
			return err
		}
		c.message = "転送操作を受け付けました。"
	case save:
		if c.role != "admin" {
			return consoleclient.HTTPError(403)
		}
		if c.plan != nil {
			return consoleclient.HTTPError(409)
		}
		n, e1 := strconv.Atoi(a.parts)
		priority, e2 := strconv.Atoi(a.priority)
		if e1 != nil || e2 != nil || n < 1 || n > 16 || priority < -10 || priority > 10 {
			return consoleclient.HTTPError(400)
		}
		settings := console.Settings{Parts: n, Priority: priority, Notify: a.notify}
		if err := c.call(ctx, "settings", settings, nil); err != nil {
			return err
		}
		c.message = "設定を保存しました。"
	default:
		return consoleclient.HTTPError(400)
	}
	c.past = false
	return c.update(ctx, a.id == save)
}

func (c *controller) run(ctx context.Context, requests <-chan command, results chan<- view) {
	defer close(results)
	defer c.leave()
	for {
		select {
		case <-ctx.Done():
			return
		case a := <-requests:
			call, stop := context.WithTimeout(ctx, 8*time.Second)
			err := c.act(call, a)
			stop()
			if err != nil {
				switch {
				case errors.Is(err, consoleclient.HTTPError(400)):
					c.message = "入力を見直してください。URL、保存名、サイズ、SHA-256、設定の範囲を確認します。"
				case errors.Is(err, consoleclient.ErrCollision):
					c.message = "同じ保存名のファイルか転送があります。別の保存名を指定して、取得条件をもう一度確認してください。"
				case errors.Is(err, consoleclient.HTTPError(409)):
					c.message = "状態または保存名が競合しました。更新してやり直してください。"
				case errors.Is(err, consoleclient.HTTPError(403)) && a.id != idle:
					c.message = "操作が許可されていません。権限・配信元・期限を確認してください。"
				default:
					if c.leave() {
						c.message = "接続できません。デーモンと接続先を確認して再接続してください。"
					}
				}
			}
			select {
			case results <- c.view:
			case <-ctx.Done():
				return
			}
		}
	}
}

func summary(p *console.PlanSummary) string {
	if p == nil {
		return "取得先と保存条件がここに表示されます。"
	}
	source := p.Plugin
	if source == "" {
		source = "直接取得"
	}
	if p.Site != "" {
		source += " ／ " + p.Site
	}
	if p.Sequence != "" {
		source += "  配布 " + p.Sequence + "  GET・途中再開なし"
	}
	size, hash := "未指定", "未指定"
	if p.Size != nil {
		size = fmt.Sprintf("%d B", *p.Size)
	}
	if p.SHA256 != "" {
		hash = p.SHA256
	}
	return fmt.Sprintf("%s\n%s\n%s\n%s  •  %d 分割  •  優先度 %d  •  %s まで\nSHA-256  %s",
		p.Origin, p.Name, source, size, p.Parts, p.Priority, time.UnixMilli(p.Expires).Format("15:04:05"), hash)
}
