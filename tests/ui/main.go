//go:build interface_probe

// This separate test binary adds a local fixture and a DOM driver to the real console.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"

	"github.com/geekjapan/JD-2J/frontend/web"
	"github.com/geekjapan/JD-2J/internal/console"
)

//go:embed probe.js
var probe []byte

func main() {
	if len(os.Args) != 5 || !regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]{1,5}$`).MatchString(os.Args[2]) {
		os.Exit(2)
	}
	config, _ := json.Marshal(map[string]string{"origin": os.Args[2], "digest": os.Args[3], "mode": os.Args[4]})
	assets := web.Handler()
	event := regexp.MustCompile(`^/probe/([a-z-]+|pair-[A-Z2-7]{10})$`)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	if err := console.Run(context.Background(), []string{"-dir", os.Args[1]}, os.Stdin, os.Stdout, handler, os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
