package console

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/geekjapan/JD-2J/internal/download"
	schema "github.com/santhosh-tekuri/jsonschema/v6"
	"go.yaml.in/yaml/v3"
)

func TestOpenAPI(t *testing.T) {
	raw, err := os.ReadFile("../../api/openapi/console.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err := yaml.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if data["openapi"] != "3.1.1" {
		t.Fatal("OpenAPI version")
	}
	buf, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := schema.UnmarshalJSON(bytes.NewReader(buf))
	if err != nil {
		t.Fatal(err)
	}
	c := schema.NewCompiler()
	const base = "https://console.invalid/spec"
	if err = c.AddResource(base, doc); err != nil {
		t.Fatal(err)
	}
	validate := func(ref any, b []byte) {
		t.Helper()
		compiled, err := c.Compile(base + ref.(map[string]any)["$ref"].(string))
		if err != nil {
			t.Fatal(err)
		}
		obj, err := schema.UnmarshalJSON(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		if err = compiled.Validate(obj); err != nil {
			t.Fatal("contract violation", ref)
		}
	}
	at := func(node any, path ...string) any {
		for _, part := range path {
			node = node.(map[string]any)[part]
		}
		return node
	}
	ts := httptest.NewUnstartedServer(nil)
	s := testServer(t, "http://"+ts.Listener.Addr().String())
	ts.Config.Handler = s
	ts.Start()
	defer ts.Close()
	token := ""
	test := func(path, role, body string, status int) []byte {
		t.Helper()
		method := "get"
		if body != "" {
			method = "post"
		}
		op := at(data, "paths", "/v1/"+path, method)
		if at(op, "x-minimum-role") != role {
			t.Fatal("unexpected minimum role", path)
		}
		if method == "post" {
			if len(at(op, "parameters").([]any)) != 2 || at(op, "requestBody", "required") != true {
				t.Fatal("missing header or body constraints", path)
			}
			validate(at(op, "requestBody", "content", "application/json", "schema"), []byte(body))
		}
		if strings.HasSuffix(path, "events") {
			_, frame, closeStream := stream(t, ts, token, path)
			defer closeStream()
			payload := []byte(strings.TrimPrefix(frame(), "data: "))
			validate(at(op, "responses", "200", "content", "text/event-stream", "x-data-schema"), payload)
			return nil
		}
		raw := call(t, s, token, path, body, status)
		validate(at(op, "responses", strconv.Itoa(status), "content", "application/json", "schema"), raw)
		return raw
	}
	var p Pair
	if err = json.Unmarshal(test("pair", "public", "{}", 201), &p); err != nil {
		t.Fatal("challenge")
	}
	token = p.Token
	test("session", "pending", "", 200)
	if !s.Command("grant " + p.Code + " admin") {
		t.Fatal("grant")
	}
	test("settings", "reader", "", 200)
	test("settings", "admin", `{"parts":2,"priority":0,"notify":true}`, 200)
	test("plugins", "admin", `{"id":"example-crawler","enabled":true}`, 200)
	test("preview", "operator", `{"id":"example-crawler"}`, 200)
	test("plugins", "admin", `{"id":"example-hoster","enabled":true,"origin":"https://files.example"}`, 200)
	test("sites", "admin", `{"name":"library","plugin":"example-hoster"}`, 200)
	test("settings", "reader", "", 200)
	test("accounts", "admin", `{"name":"qa","role":"reader"}`, 200)
	test("admin", "admin", "", 200)
	var job struct{ ID string }
	if err = json.Unmarshal(test("jobs", "operator", sample, 201), &job); err != nil {
		t.Fatal(err)
	}
	validate(at(data, "components", "responses", "Rejected", "content", "application/json", "schema"), call(t, s, token, "jobs", sample, 409))
	for _, failure := range []string{"expired", "destination already exists", "content verification failed", "HTTP 503", "HTTP 404"} {
		body, _ := json.Marshal(safe(download.Job{ID: job.ID, Name: "a.bin", State: "failed", Parts: 1, Total: -1, Failure: failure}))
		validate(map[string]any{"$ref": "#/components/schemas/Job"}, body)
	}
	for _, approve := range []bool{false, true} {
		var plan proposal
		if err := json.Unmarshal(test("plan", "operator", `{"url":"https://download.invalid/private"}`, 200), &plan); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"id": plan.ID, "approve": approve})
		status := 200
		if approve {
			status = 201
		}
		test("confirm", "operator", string(body), status)
	}
	test("control", "operator", `{"id":"`+job.ID+`","action":"pause"}`, 200)
	test("jobs", "reader", "", 200)
	test("events", "reader", "", 200)
	test("queue", "reader", "", 200)
	test("queue/events", "reader", "", 200)
	test("control", "operator", `{"id":"`+job.ID+`","action":"cancel"}`, 200)
	test("queue", "reader", "", 200)
	validate(at(data, "paths", "/v1/queue/older/{id}", "get", "responses", "200", "content", "application/json", "schema"),
		call(t, s, token, "queue/older/"+job.ID, "", 200))
	test("leave", "pending", "{}", 200)
	for name, methods := range data["paths"].(map[string]any) {
		for method := range methods.(map[string]any) {
			if name == "/v1/pair" {
				continue
			}
			body := ""
			if method == "post" {
				body = "{}"
			}
			path := strings.TrimPrefix(name, "/v1/")
			reply := call(t, s, token, path, body, http.StatusUnauthorized)
			validate(at(data, "components", "responses", "Rejected", "content", "application/json", "schema"), reply)
		}
	}
}
