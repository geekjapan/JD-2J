package web

import (
	"embed"
	"net/http"
)

//go:embed index.html app.js style.css
var files embed.FS

func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch path {
		case "/":
			path = "/index.html"
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
		case "/app.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "/style.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		default:
			http.NotFound(w, r)
			return
		}
		body, err := files.ReadFile(path[1:])
		if err != nil {
			w.WriteHeader(500)
			return
		}
		_, _ = w.Write(body)
	})
}
