package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/console"
)

var errRemote = errors.New("daemon unavailable or invalid response")

type peer struct {
	client        *http.Client
	origin, token string
}

func (p *peer) request(ctx context.Context, path, body string) (*http.Response, error) {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r, err := http.NewRequestWithContext(ctx, method, p.origin+"/v1/"+path, strings.NewReader(body))
	if err != nil {
		return nil, errRemote
	}
	r.Header.Set("Origin", p.origin)
	if p.token != "" {
		r.Header.Set("Authorization", "Bearer "+p.token)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-JD2J", "1")
	}
	res, err := p.client.Do(r)
	if err != nil {
		return nil, errRemote
	}
	return res, nil
}

func (p *peer) call(ctx context.Context, path, body string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	res, err := p.request(ctx, path, body)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if path == "leave" && res.StatusCode == http.StatusUnauthorized {
		return nil, nil
	}
	if res.StatusCode/100 != 2 {
		return nil, fmt.Errorf("daemon returned HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	if err != nil || len(data) > 8<<20 || !json.Valid(data) || p.token != "" && bytes.Contains(data, []byte(p.token)) {
		return nil, errRemote
	}
	return data, nil
}

func (p *peer) events(ctx context.Context, w io.Writer, once bool) error {
	if once {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
	}
	res, err := p.request(ctx, "events", "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		return errRemote
	}
	scan := bufio.NewScanner(res.Body)
	scan.Buffer(nil, 8<<20)
	for scan.Scan() {
		if len(scan.Bytes()) == 0 {
			continue
		}
		line, ok := bytes.CutPrefix(scan.Bytes(), []byte("data: "))
		if !ok || !json.Valid(line) || bytes.Contains(line, []byte(p.token)) {
			return errRemote
		}
		if _, err = fmt.Fprintln(w, string(line)); err != nil {
			return err
		}
		if once {
			return nil
		}
	}
	if !once && errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return errRemote
}

func remote(ctx context.Context, origin string, input io.Reader, w io.Writer) (result error) {
	if _, err := console.Endpoint(origin); err != nil {
		return err
	}
	p := peer{origin: origin, client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13},
			ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 30 * time.Second},
	}}
	defer p.client.CloseIdleConnections()
	raw, err := p.call(ctx, "pair", "{}")
	var pair console.Pair
	if err != nil || json.Unmarshal(raw, &pair) != nil || len(pair.Code) != 10 || len(pair.Token) < 26 ||
		!safeText(pair.Code+pair.Token) {
		return errRemote
	}
	p.token = pair.Token
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := p.call(stop, "leave", "{}"); err != nil {
			result = errors.Join(result, errors.New("logout not confirmed, use revoke on the daemon"))
		}
	}()
	if err = json.NewEncoder(w).Encode(map[string]string{"code": pair.Code}); err != nil {
		return err
	}
	pending, end := context.WithTimeout(ctx, 2*time.Minute)
	defer end()
	wait := time.NewTicker(400 * time.Millisecond)
	defer wait.Stop()
	for {
		select {
		case <-pending.Done():
			return pending.Err()
		case <-wait.C:
		}
		raw, err = p.call(pending, "session", "")
		var status struct{ Role string }
		if err != nil || json.Unmarshal(raw, &status) != nil {
			return errRemote
		}
		if status.Role != "" {
			switch status.Role {
			case "reader", "operator", "admin":
				if err = json.NewEncoder(w).Encode(map[string]string{"role": status.Role}); err != nil {
					return err
				}
			default:
				return errRemote
			}
			break
		}
	}
	end()
	wait.Stop()
	scan := bufio.NewScanner(input)
	var planID string
	for {
		if ok, err := readCommand(ctx, scan); !ok {
			return err
		}
		action, arg, _ := strings.Cut(strings.TrimSpace(scan.Text()), " ")
		var path, body string
		switch action {
		case "quit":
			return nil
		case "list":
			path = "jobs"
		case "next", "watch":
			if err = p.events(ctx, w, action == "next"); err != nil || action == "watch" {
				return err
			}
			continue
		case "pause", "resume", "cancel", "preview":
			path = "control"
			data := map[string]string{"id": arg}
			if action == "preview" {
				path = "preview"
			} else {
				data["action"] = action
			}
			b, _ := json.Marshal(data)
			body = string(b)
		case "plan":
			if arg == "" {
				return errors.New("expected JSON object")
			}
			path, body = "plan", arg
		case "confirm", "discard":
			if planID == "" || arg != "" {
				return errors.New("expected a pending plan and no arguments")
			}
			data, _ := json.Marshal(map[string]any{"id": planID, "approve": action == "confirm"})
			path, body, planID = "confirm", string(data), ""
		case "add", "plugin", "account", "site", "settings":
			path = map[string]string{"add": "jobs", "plugin": "plugins", "account": "accounts", "site": "sites", "settings": "settings"}[action]
			body = arg
			if action != "settings" && body == "" {
				return errors.New("expected JSON object")
			}
		case "admin":
			path = "admin"
		default:
			return errors.New("expected list, next, watch, plan, confirm, discard, add, pause, resume, cancel, settings, account, site, plugin, preview, admin or quit")
		}
		raw, err = p.call(ctx, path, body)
		if err != nil {
			return err
		}
		if action == "plan" {
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["id"], &planID) != nil || len(planID) < 26 || !safeText(planID) {
				return errRemote
			}
			delete(fields, "id")
			raw, err = json.Marshal(fields)
			if err != nil {
				return errRemote
			}
			raw = append(raw, '\n')
		}
		if _, err = w.Write(raw); err != nil {
			return err
		}
	}
}

func safeText(value string) bool {
	for _, c := range value {
		if c < 'A' || c > 'Z' {
			if c < '2' || c > '7' {
				return false
			}
		}
	}
	return true
}
