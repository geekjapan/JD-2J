//go:build interface_probe

package main

import (
	"net/http"
	"os"

	"github.com/geekjapan/JD-2J/tests/ui/driver"
	"github.com/wailsapp/wails/v3/pkg/application"
)

func init() {
	if os.Getenv("JD2J_TEST_MODE") == "wide" {
		initialWidth, initialHeight = 1130, 760
		gpuPolicy = application.WebviewGpuPolicyAlways
	}
}

func assets() http.Handler {
	mode := os.Getenv("JD2J_TEST_MODE")
	files := driver.Assets(os.Getenv("JD2J_TEST_ORIGIN"), os.Getenv("JD2J_TEST_DIGEST"), mode)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		files.ServeHTTP(w, r)
		if mode == "desktop" && r.URL.Path == "/probe/close" {
			windows := application.Get().Window.GetAll()
			if len(windows) == 1 {
				go windows[0].Close()
			}
		}
	})
}
