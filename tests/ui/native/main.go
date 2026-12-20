//go:build interface_probe && cgo

// Native pairing prototype for the idle-window comparison. Never included in a distribution.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/console"
)

func change(client *http.Client, origin string, pair *console.Pair) error {
	path, want := "pair", http.StatusCreated
	if pair.Token != "" {
		path, want = "leave", http.StatusOK
	}
	r, err := http.NewRequest("POST", origin+"/v1/"+path, strings.NewReader("{}"))
	if err != nil {
		return err
	}
	r.Header.Set("Origin", origin)
	r.Header.Set("X-JD2J", "1")
	r.Header.Set("Content-Type", "application/json")
	if pair.Token != "" {
		r.Header.Set("Authorization", "Bearer "+pair.Token)
	}
	res, err := client.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 1025))
	if err != nil || len(data) > 1024 || res.StatusCode != want || res.Header.Get("Content-Type") != "application/json" {
		return errors.New("unexpected response")
	}
	if path == "leave" {
		*pair = console.Pair{}
	} else if json.Unmarshal(data, pair) != nil || !regexp.MustCompile(`^[A-Z2-7]{10}$`).MatchString(pair.Code) ||
		!regexp.MustCompile(`^[A-Z2-7]{26,128}$`).MatchString(pair.Token) {
		return errors.New("invalid challenge")
	}
	return nil
}

func init() { runtime.LockOSThread() }

func run() bool {
	smoke := len(os.Args) == 3 && os.Args[2] == "exercise"
	if len(os.Args) != 2 && !smoke {
		return false
	}
	origin := os.Args[1]
	u, err := console.Endpoint(origin)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		return false
	}
	client := &http.Client{Transport: &http.Transport{MaxResponseHeaderBytes: 8192}, Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	var pair console.Pair
	if !openWindow(origin) {
		return false
	}
	fmt.Println("ready")
	for {
		if !clicked(smoke) {
			return !smoke && (pair.Token == "" || change(client, origin, &pair) == nil)
		}
		leaving := pair.Token != ""
		if change(client, origin, &pair) != nil || leaving != (pair.Token == "") {
			return false
		}
		if pair.Code != "" {
			if !caption("grant " + pair.Code + " reader   ·   申請を取り消す") {
				return false
			}
		} else {
			if !caption("接続をリクエスト") {
				return false
			}
			if smoke {
				fmt.Println("paired-and-withdrawn")
				return true
			}
		}
	}
}

func main() {
	if !run() {
		os.Exit(1)
	}
}
