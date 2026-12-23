//go:build interface_probe

// This separate test package adds a local fixture and a DOM driver to the real console.
package driver

import (
	"bytes"

	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"

	"github.com/geekjapan/JD-2J/frontend/web"
)

//go:embed probe.js
var probe []byte

func Assets(origin, digest, mode string) http.Handler {
	config, _ := json.Marshal(map[string]string{"origin": origin, "digest": digest, "mode": mode})
	assets := web.Handler()
	event := regexp.MustCompile(`^/probe/([a-z-]+|failed-released-[0-9]{3}|pair-[A-Z2-7]{10}|size-[0-9]{2,5}-[0-9]{2,5})$`)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			response := httptest.NewRecorder()
			assets.ServeHTTP(response, r)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(bytes.Replace(response.Body.Bytes(), []byte("</head>"), []byte(`<script src="/probe.js" defer></script></head>`), 1))
		case "/probe.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			fmt.Fprintf(w, "const config=%s;\n%s", config, probe)
		default:
			if event.MatchString(r.URL.Path) {
				fmt.Fprintln(os.Stdout, strings.TrimPrefix(r.URL.Path, "/probe/"))
				w.WriteHeader(204)
			} else {
				assets.ServeHTTP(w, r)
			}
		}
	})
}
