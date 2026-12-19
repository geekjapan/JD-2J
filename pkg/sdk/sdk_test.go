package sdk_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
	"github.com/geekjapan/JD-2J/plugins/examples"
)

const origin = "https://files.example"

type fixture struct{}

func (fixture) NowMS() int64                       { return 1735689600000 }
func (fixture) Sleep(context.Context, int64) error { panic("unexpected sleep") }
func (fixture) Fetch(context.Context, api.Fetch) (api.Response, error) {
	panic("unexpected network access")
}

func grant(m api.Manifest) func() api.Grant {
	return func() api.Grant {
		return api.Grant{Pinned: m.Digest(), User: m.Permissions, System: m.Permissions, Limits: m.Limits}
	}
}

func TestSharedSDK(t *testing.T) {
	var plans []*api.Plan
	for _, p := range []api.Plugin{examples.Hoster{Origin: origin}, examples.Crawler{Origin: origin}} {
		m := p.Manifest()
		input := api.Request{API: api.Version, Method: m.Methods[0], URL: origin + "/item/alpha"}
		result, err := sdk.Execute(t.Context(), p, input, fixture{}, grant(m))
		if err != nil || result.Plan == nil || result.Plan.URL != origin+"/file/alpha" {
			t.Fatal(err)
		}
		if m.Kind == "crawler" && !reflect.DeepEqual(result.Links, []string{result.Plan.URL}) {
			t.Fatal("missing link")
		}
		plans = append(plans, result.Plan)
		input.Method = api.Authenticate
		if _, err = sdk.Execute(t.Context(), p, input, fixture{}, grant(m)); !errors.Is(err, api.Unsupported) {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(plans[0], plans[1]) {
		t.Fatal("different plans")
	}
}

type bad struct {
	examples.Hoster
	leak bool
}

func (p bad) Invoke(ctx context.Context, r api.Request, h api.Host) (api.Result, error) {
	if p.leak {
		return api.Result{API: api.Version, URL: "hidden"}, errors.New("credential=hidden")
	}
	_, err := h.Fetch(ctx, api.Fetch{URL: r.URL, Method: "GET"})
	return api.Result{API: api.Version, Status: "hidden"}, err
}

func TestDeniedResultsAreEmpty(t *testing.T) {
	for _, leak := range []bool{true, false} {
		p := bad{examples.Hoster{Origin: origin}, leak}
		r := api.Request{API: api.Version, Method: api.PrepareDownload, URL: origin + "/item/a"}
		out, err := sdk.Execute(t.Context(), p, r, fixture{}, grant(p.Manifest()))
		if err == nil || strings.Contains(err.Error(), "hidden") || !reflect.DeepEqual(out, api.Result{}) {
			t.Fatalf("unsafe error or returned data")
		}
	}
	if key, err := sdk.Begin(func(string) error { return errors.New("credential=hidden") }); err != api.Unavailable || key != "" {
		t.Fatal("ticket released without persistence")
	}
}
