package broker

import (
	"bytes"
	"context"
	"encoding/json"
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
	var fixtures []Exchange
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
		fixtures = append(fixtures, Exchange{URL: ts.URL + "/" + strconv.Itoa(i) + "?secret=" + marker, Code: []int{200, 404}[i], Body: bodies[i], HeaderBytes: headerBytes(resp.Header)})
	}
	if raw, err := Record(ts.URL, samples); err == nil || raw != nil {
		t.Fatal("raw body permitted")
	}
	raw, err := RecordSynthetic(ts.URL, samples, fixtures)
	if err != nil || bytes.Contains(raw, []byte(marker)) || bytes.Contains(raw, []byte("unavailable")) || bytes.Contains(raw, []byte("合成")) {
		t.Fatal("synthetic capture", err)
	}
	if _, err := OpenRecording(raw); err == nil {
		t.Fatal("downgrade accepted")
	}
	other := fixtures[1]
	other.Body = marker
	for _, bad := range [][]Exchange{nil, fixtures[1:], {fixtures[1], fixtures[0]}, {fixtures[0], other}} {
		if _, err := OpenSynthetic(raw, bad); err == nil {
			t.Fatal("different body permitted")
		}
	}
	script, err := OpenSynthetic(raw, fixtures)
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
		resp := &http.Response{Request: req, StatusCode: 200, Body: io.NopCloser(strings.NewReader(x.body)), ContentLength: int64(x.size)}
		if raw, err := RecordSynthetic(x.origin, []Sample{{Request: req, Response: resp}}, []Exchange{{URL: x.origin + "/test", Code: 200, Body: x.want}}); raw != nil || err == nil {
			t.Fatal("accepted unsafe fixture")
		}
	}
}

func TestSyntheticSequence(t *testing.T) {
	const origin = "https://127.0.0.1"
	var samples []Sample
	var expected []Exchange
	for i, status := range []int{200, 404, 200} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/"+strconv.Itoa(i/2), nil)
		res := &http.Response{Request: req, StatusCode: status, Body: io.NopCloser(strings.NewReader("same")), ContentLength: 4}
		samples = append(samples, Sample{Request: req, Response: res})
		expected = append(expected, Exchange{URL: origin + "/" + strconv.Itoa(i/2), Code: status, Body: "same"})
	}
	raw, err := RecordSynthetic(origin, samples, expected)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSynthetic(raw, expected); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func([]Exchange){
		func(s []Exchange) { s[0].Code = 404 },
		func(s []Exchange) { s[0], s[1] = s[1], s[0] },
		func(s []Exchange) { s[2].URL = s[0].URL },
		func(s []Exchange) { s[0].WaitMS = 1 },
		func(s []Exchange) { s[1].HeaderBytes = 1 },
	} {
		doc, err := api.Decode[fixtureRecording](raw)
		if err != nil {
			t.Fatal(err)
		}
		rec, err := api.Decode[recording](doc.Capture)
		if err != nil {
			t.Fatal(err)
		}
		edit(rec.Replay.Steps)
		doc.Capture, err = json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := OpenRecording(doc.Capture); err != nil {
			t.Fatal("expected valid vocabulary", err)
		}
		changed, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := OpenSynthetic(changed, expected); err != api.Denied {
			t.Fatal("accepted changed sequence", err)
		}
	}
}

func TestSyntheticLiveOrder(t *testing.T) {
	const origin = "https://127.0.0.1"
	expected := []Exchange{{URL: origin + "/one", Code: 200, Body: "same"}, {URL: origin + "/two", Code: 200, Body: "same"}}
	for _, paths := range [][]string{{"/two", "/one"}, {"/one", "/three"}, {"/one", "/two"}} {
		var samples []Sample
		for _, path := range paths {
			req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+path, nil)
			res := &http.Response{Request: req, StatusCode: 200, Body: io.NopCloser(strings.NewReader("same")), ContentLength: 4}
			samples = append(samples, Sample{Request: req, Response: res})
		}
		raw, err := RecordSynthetic(origin, samples, expected)
		if paths[0] != "/one" || paths[1] != "/two" {
			if err != api.Denied {
				t.Fatal("unexpected live request", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if _, err = OpenSynthetic(raw, expected); err != nil {
			t.Fatal(err)
		}
		wrong := expected[1]
		wrong.URL = origin + "/extra"
		for _, sequence := range [][]Exchange{{expected[1], expected[0]}, {expected[0], wrong}} {
			if _, err := OpenSynthetic(raw, sequence); err != api.Denied {
				t.Fatal("unexpected replay identity", err)
			}
		}
	}
}

func TestSyntheticProvenance(t *testing.T) {
	const origin = "https://127.0.0.1"
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/one", nil)
	wrong, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/two", nil)
	fixture := Exchange{URL: origin + "/one", Code: 200, Body: "same"}
	host, body, trailer, chunked, cookie := req.Clone(t.Context()), req.Clone(t.Context()), req.Clone(t.Context()), req.Clone(t.Context()), req.Clone(t.Context())
	host.Host = "elsewhere.invalid"
	body.Body = io.NopCloser(strings.NewReader(marker))
	trailer.Trailer = http.Header{"Authorization": {marker}}
	chunked.TransferEncoding = []string{"chunked"}
	cookie.Header.Set("Cookie", marker)
	for _, attached := range []*http.Request{nil, wrong, host, body, trailer, chunked, cookie} {
		res := &http.Response{Request: attached, StatusCode: 200, ContentLength: 4, Body: io.NopCloser(strings.NewReader("same"))}
		if _, err := RecordSynthetic(origin, []Sample{{Request: req, Response: res}}, []Exchange{fixture}); err != api.Denied {
			t.Fatal("detached response", err)
		}
	}
	for _, dest := range []string{"http://127.0.0.1/two", "https://127.0.0.1:8000/two", "https://external.invalid/two"} {
		second := fixture
		second.URL = dest
		steps := []Exchange{{URL: fixtureOrigin + "/item/1", Code: 200}, {URL: fixtureOrigin + "/item/2", Code: 200}}
		capture, err := json.Marshal(recording{"jd2j-replay/1", Replay{Clock: fixtureEpoch, Steps: steps}})
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(fixtureRecording{"jd2j-fixtures/1", capture, []string{fixtureDigest(0, fixture), fixtureDigest(1, second)}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := OpenSynthetic(encoded, []Exchange{fixture, second}); err != api.Denied {
			t.Fatal("invalid replay origin", err)
		}
	}
}
