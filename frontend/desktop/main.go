// Command desktop opens a standalone native window for the local JD-2J API.
package main

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"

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

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: desktop http://127.0.0.1:port")
		os.Exit(2)
	}
	location, err := endpoint(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	app := application.New(application.Options{
		Name: "JD-2J", Logger: slog.New(slog.DiscardHandler),
		Mac: application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
	})
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: "JD-2J", URL: location, Width: 1130, Height: 760, MinWidth: 500, MinHeight: 460,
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
