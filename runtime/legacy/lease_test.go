package legacy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/plugins/examples"
)

func TestUnconfirmedStart(t *testing.T) {
	const name = "jd2j-legacy-test"
	id := strings.Repeat("a", 64)
	for _, phase := range []string{"lost-reply", "cancel-remove-error", "attach-lookup-error", "unexpected-id"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			exists := true
			creates, removes, lookups := 0, 0, 0
			run := func(_ context.Context, args ...string) ([]byte, error) {
				switch args[0] {
				case "create":
					creates++
					if phase == "lost-reply" {
						return nil, context.DeadlineExceeded
					}
					if phase == "cancel-remove-error" {
						cancel()
					}
					return []byte(id), nil
				case "ps":
					lookups++
					if strings.Join(args[1:], " ") != "-aq --no-trunc --filter name=^/"+name+"$ --filter label=org.jd2j.session="+name {
						t.Fatal("unscoped lookup")
					}
					if phase == "attach-lookup-error" {
						return nil, api.Unavailable
					}
					if phase == "unexpected-id" {
						return []byte(strings.Repeat("b", 64)), nil
					}
					if exists {
						return []byte(id), nil
					}
					return nil, nil
				case "rm":
					removes++
					if args[2] != id {
						t.Fatal("wrong container")
					}
					if phase == "cancel-remove-error" {
						return nil, api.Unavailable
					}
					exists = false
					return nil, nil
				default:
					t.Fatal("unknown command")
				}
				return nil, nil
			}
			s := Supervisor{idle: time.Second, launch: func(ctx context.Context) (*process, error) {
				return launchContainer(ctx, name, []string{"create"}, run, func(string) (*process, error) { return nil, api.Unavailable })
			}}
			if _, err := s.call(ctx, scope{}, api.Request{}); err != api.Unavailable {
				t.Fatal(err)
			}
			if _, err := s.call(t.Context(), scope{}, api.Request{}); err != api.Denied {
				t.Fatal(err)
			}
			if !errors.Is(s.Close(), api.Unavailable) || creates != 1 || lookups < 1 {
				t.Fatal("cleanup uncertainty not retained")
			}
			if phase == "lost-reply" && (exists || lookups != 2 || removes != 1) {
				t.Fatal("lost container")
			}
			if (phase == "unexpected-id" || phase == "attach-lookup-error") && removes != 0 {
				t.Fatal("unverified removal")
			}
		})
	}
}

type offlineHost struct{}

func (offlineHost) NowMS() int64                       { return 946684800000 }
func (offlineHost) Sleep(context.Context, int64) error { return api.Denied }
func (offlineHost) Fetch(context.Context, api.Fetch) (api.Response, error) {
	return api.Response{}, api.Denied
}

func TestReadOnly(t *testing.T) {
	const origin = "https://legacy.invalid"
	m := examples.Hoster{Origin: origin}.Manifest()
	m.Runtime = "legacy"
	m.Pattern = ".*"
	m.Methods = []api.Method{api.FetchMetadata}
	g := api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	s := Supervisor{launch: func(context.Context) (*process, error) { panic("unexpected launch") }, idle: time.Second}
	for _, url := range []string{origin + "/metadata?hidden", origin + "/redirect", origin + "/other"} {
		req := api.Request{API: api.Version, URL: url, Method: api.FetchMetadata}
		if g.Request(m, req) != nil {
			t.Fatal("invalid test premise")
		}
		_, err := s.Execute(t.Context(), "alice", m, req, offlineHost{}, func() api.Grant { return g })
		if err != api.Unsupported {
			t.Fatal(err)
		}
	}
	now := time.Now()
	plan := api.DirectPlan(origin+"/item/a", "sample.bin", now.UnixMilli())
	if err := g.Plan(m, *plan, now); err != nil {
		t.Fatal(err)
	}
	if out, err := observation(api.FetchMetadata, api.Result{API: api.Version, Status: "ok", Plan: plan}); err != api.Denied || out.Plan != nil {
		t.Fatal("transfer returned")
	}
}
