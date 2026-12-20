// Command desktop opens a standalone native window for the local JD-2J API.
package main

import (
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

func endpoint(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("expected http loopback address and port")
	}
	if (u.Host == "127.0.0.1" || u.Host == "[::1]") && raw == "http://"+u.Host+u.Path {
		return "http://" + u.Host + "/", nil
	}
	ip, port, err := net.SplitHostPort(u.Host)
	n, e := strconv.ParseUint(port, 10, 16)
	if err != nil || e != nil || n == 0 || ip != "127.0.0.1" && ip != "::1" || raw != "http://"+u.Host+u.Path || strconv.FormatUint(n, 10) != port {
		return "", fmt.Errorf("expected 127.0.0.1 or [::1] with a port")
	}
	return "http://" + u.Host + "/", nil
}

var initialWidth, initialHeight = 800, 560
var gpuPolicy = application.WebviewGpuPolicyOnDemand

func startPage(files http.Handler, connect bool, output io.Writer) (string, http.Handler) {
	if !connect {
		return "/", files
	}
	ready := sync.OnceFunc(func() { fmt.Fprintln(output, "connected") })
	return "/connect", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/connected" {
			ready()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path == "/connect" {
			r = r.Clone(r.Context())
			r.URL.Path = "/"
		}
		files.ServeHTTP(w, r)
	})
}

func main() {
	connect := len(os.Args) == 3 && os.Args[1] == "-connect"
	if !connect && len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: desktop [-connect] http://127.0.0.1:port")
		os.Exit(2)
	}
	location, err := endpoint(os.Args[len(os.Args)-1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	target, _ := url.Parse(location)
	if target.Port() == "80" {
		target.Host = target.Host[:len(target.Host)-3]
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintln(os.Stderr, "desktop listener unavailable")
		os.Exit(1)
	}
	origin := "http://" + listener.Addr().String()
	first, files := startPage(assets(), connect, os.Stdout)
	srv := &http.Server{Handler: window(origin, target, files), ReadTimeout: 10 * time.Second, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384, ErrorLog: log.New(io.Discard, "", 0)}
	defer srv.Close()
	go func() {
		if err := srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			fmt.Fprintln(os.Stderr, "desktop listener stopped")
			os.Exit(1)
		}
	}()
	app := application.New(application.Options{
		Name: "JD-2J", Logger: slog.New(slog.DiscardHandler),
		Mac: application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
	})
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "JD-2J · " + target.Host, URL: origin + first, Width: initialWidth, Height: initialHeight, MinWidth: 500, MinHeight: 460,
		Linux:                      application.LinuxWindow{WebviewGpuPolicy: gpuPolicy},
		DefaultContextMenuDisabled: true,
		Permissions: map[application.PermissionType]application.Permission{
			application.PermissionCamera:        application.PermissionDeny,
			application.PermissionMicrophone:    application.PermissionDeny,
			application.PermissionGeolocation:   application.PermissionDeny,
			application.PermissionClipboardRead: application.PermissionDeny,
			application.PermissionNotifications: application.PermissionDeny,
		},
	})
	if err := app.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "desktop unavailable")
		os.Exit(1)
	}
}
