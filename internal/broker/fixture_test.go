package broker

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/geekjapan/JD-2J/internal/network"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func TestSyntheticBodies(t *testing.T) {
	bodies := []string{"<title>合成 A</title>", "<p>unavailable</p>"}
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Path[1:])
		if n == 1 {
			w.WriteHeader(404)
		}
		io.WriteString(w, bodies[n])
	}))
	defer ts.Close()
	var samples []Sample
	for i := range bodies {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/"+strconv.Itoa(i)+"?secret="+marker, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		samples = append(samples, Sample{Request: req, Response: resp})
	}
	if raw, err := Record(ts.URL, samples); err == nil || raw != nil {
		t.Fatal("raw body permitted")
	}
	raw, err := RecordSynthetic(ts.URL, samples, bodies)
	if err != nil || bytes.Contains(raw, []byte(marker)) || bytes.Contains(raw, []byte("unavailable")) || bytes.Contains(raw, []byte("合成")) {
		t.Fatal("synthetic capture", err)
	}
	if _, err := OpenRecording(raw); err == nil {
		t.Fatal("downgrade accepted")
	}
	for _, bad := range [][]string{nil, bodies[1:], {bodies[1], bodies[0]}, {bodies[0], marker}} {
		if _, err := OpenSynthetic(raw, bad); err == nil {
			t.Fatal("different body permitted")
		}
	}
	script, err := OpenSynthetic(raw, bodies)
	if err != nil {
		t.Fatal(err)
	}
	h, c := newHost(sequence{}.Manifest(), func() api.Grant { return api.Grant{} })
	defer c.CloseIdleConnections()
	player := &playback{host: h, script: script}
	h.transport = player
	for i, body := range bodies {
		step := script.Steps[i]
		if step.HeaderBytes != headerBytes(samples[i].Response.Header) {
			t.Fatal("header budget changed")
		}
		u, _ := network.Parse(step.URL)
		got, err := h.get(t.Context(), u, api.Fetch{})
		if err != nil || string(got.Body) != body || got.Status != samples[i].Response.StatusCode {
			t.Fatal("replay", i, err)
		}
		if i == 0 {
			if _, err := h.get(t.Context(), u, api.Fetch{}); err != api.Denied || player.mismatch != "requests" {
				t.Fatal("order")
			}
		}
	}
	if _, err := h.get(t.Context(), samples[0].Request.URL, api.Fetch{}); err != api.Denied {
		t.Fatal("extra request")
	}
}

func TestSyntheticRejection(t *testing.T) {
	const local = "https://127.0.0.1"
	for _, x := range []struct {
		origin, body, want string
		size               int
		header             string
	}{
		{local, marker, "x", 1, ""}, {local, marker, marker, len(marker), "Authorization"},
		{sampleOrigin, marker, marker, len(marker), ""}, {local, "", "", 0, ""},
		{local, marker, marker, len(marker) + 1, ""}, {local, "a", strings.Repeat("a", 65537), 65537, ""},
	} {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, x.origin+"/test", nil)
		if x.header != "" {
			req.Header.Set(x.header, marker)
		}
		resp := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(x.body)), ContentLength: int64(x.size)}
		if raw, err := RecordSynthetic(x.origin, []Sample{{Request: req, Response: resp}}, []string{x.want}); raw != nil || err == nil {
			t.Fatal("accepted unsafe fixture")
		}
	}
}
