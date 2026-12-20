// Package observation holds explicit, per-call state for offline compatibility tests.
package observation

import (
	"context"
	"unicode/utf8"

	"github.com/geekjapan/JD-2J/internal/filename"
	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
)

type Input struct {
	Text    map[string]string `json:"text"`
	Numbers map[string]int64  `json:"numbers"`
	Name    *string           `json:"name"`
	Size    *int64            `json:"size"`
	Follow  bool              `json:"follow"`
}

type Scalar struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type Report struct {
	Scalar    *Scalar    `json:"scalar,omitempty"`
	Result    api.Result `json:"result"`
	Candidate string     `json:"candidate,omitempty"`
	Follow    bool       `json:"follow"`
	Exclusive bool       `json:"exclusive"`
	Available bool       `json:"available"`
}

type State struct {
	Input    Input
	Report   Report
	Response api.Response
}
type key struct{}

func Get(ctx context.Context) *State {
	s, _ := ctx.Value(key{}).(*State)
	return s
}

func Run(ctx context.Context, p api.Plugin, r api.Request, h api.Host, current func() api.Grant, in Input) (Report, error) {
	var empty Report
	if p == nil || r.AccountRef != "" || r.OperationID != "" {
		return empty, api.Denied
	}
	if len(in.Text)+len(in.Numbers) > 64 {
		return empty, api.Limit
	}
	for k, v := range in.Text {
		if len(k) > 128 || len(v) > 8192 || !utf8.ValidString(v) {
			return empty, api.Invalid
		}
	}
	for k := range in.Numbers {
		if len(k) > 128 {
			return empty, api.Invalid
		}
	}
	if in.Name != nil && !filename.Valid(*in.Name) || in.Size != nil && *in.Size < 0 {
		return empty, api.Invalid
	}
	s := &State{Input: in, Report: Report{Follow: in.Follow}}
	result, err := sdk.Execute(context.WithValue(ctx, key{}, s), p, r, h, current)
	if err != nil {
		return empty, err
	}
	if result.Plan != nil {
		return empty, api.Denied
	}
	s.Report.Result = result
	return s.Report, nil
}

func (s *State) Start(r api.Request) api.Result {
	out := api.Result{API: api.Version, Status: "ok"}
	if r.Method == api.FetchMetadata || r.Method == api.NormalizeURL {
		out.URL = r.URL
	}
	if r.Method == api.FetchMetadata {
		out.Metadata = &api.Metadata{}
		if s.Input.Name != nil {
			out.Metadata.Name = *s.Input.Name
		}
		if s.Input.Size != nil {
			v := *s.Input.Size
			out.Metadata.Size = &v
		}
	}
	return out
}

func (s *State) Visit(ctx context.Context, h api.Host, raw string) error {
	if s.Response.Status != 0 {
		return api.Unsupported
	}
	v, err := h.Fetch(ctx, api.Fetch{Method: "GET", URL: raw, Session: true, Follow: s.Report.Follow})
	if err != nil {
		return err
	}
	if v.Status < 100 || v.Status > 599 {
		return api.Invalid
	}
	v.Body = nil
	s.Response = v
	return nil
}

func (s *State) Candidate(url string) error {
	u, err := network.Parse(url)
	if s.Report.Candidate != "" || err != nil || u.Scheme != "https" {
		return api.Invalid
	}
	s.Report.Candidate = url
	return nil
}
