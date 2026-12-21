// Package consoleclient pairs with one daemon and keeps credentials out of display code.
package consoleclient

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

var ErrRemote = errors.New("daemon unavailable or invalid response")

type Client struct {
	client        *http.Client
	origin, token string
}

func (p *Client) request(ctx context.Context, path, body string) (*http.Response, error) {
	method := "GET"
	if body != "" {
		method = "POST"
	}
	r, err := http.NewRequestWithContext(ctx, method, p.origin+"/v1/"+path, strings.NewReader(body))
	if err != nil {
		return nil, ErrRemote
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
		return nil, ErrRemote
	}
	return res, nil
}

func (p *Client) Call(ctx context.Context, path, body string) ([]byte, error) {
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
		return nil, HTTPError(res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	if err != nil || len(data) > 8<<20 || !json.Valid(data) || p.token != "" && bytes.Contains(data, []byte(p.token)) {
		return nil, ErrRemote
	}
	return data, nil
}

func (p *Client) Events(ctx context.Context, w io.Writer, once bool) error {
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
		return ErrRemote
	}
	scan := bufio.NewScanner(res.Body)
	scan.Buffer(nil, 8<<20)
	for scan.Scan() {
		if len(scan.Bytes()) == 0 {
			continue
		}
		line, ok := bytes.CutPrefix(scan.Bytes(), []byte("data: "))
		if !ok || !json.Valid(line) || bytes.Contains(line, []byte(p.token)) {
			return ErrRemote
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
	return ErrRemote
}

func Open(ctx context.Context, origin string) (*Client, string, error) {
	if _, err := console.Endpoint(origin); err != nil {
		return nil, "", err
	}
	p := Client{origin: origin, client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13},
			ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: 30 * time.Second},
	}}

	raw, err := p.Call(ctx, "pair", "{}")
	var pair console.Pair
	if err != nil || json.Unmarshal(raw, &pair) != nil || len(pair.Code) != 10 || len(pair.Token) < 26 ||
		!SafeText(pair.Code+pair.Token) {
		p.client.CloseIdleConnections()
		return nil, "", ErrRemote
	}
	p.token = pair.Token
	return &p, pair.Code, nil
}

func (p *Client) Close() error {
	defer p.client.CloseIdleConnections()
	stop, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := p.Call(stop, "leave", "{}"); err != nil {
		return errors.New("logout not confirmed, use revoke on the daemon")
	}
	return nil
}

type HTTPError int

func (e HTTPError) Error() string { return fmt.Sprintf("daemon returned HTTP %d", int(e)) }

func (p *Client) Role(ctx context.Context) (string, error) {
	raw, err := p.Call(ctx, "session", "")
	if err != nil {
		return "", err
	}
	var status struct{ Role *string }
	if json.Unmarshal(raw, &status) != nil || status.Role == nil {
		return "", ErrRemote
	}
	switch *status.Role {
	case "", "reader", "operator", "admin":
		return *status.Role, nil
	default:
		return "", ErrRemote
	}
}

func SafeText(value string) bool {
	for _, c := range value {
		if c < 'A' || c > 'Z' {
			if c < '2' || c > '7' {
				return false
			}
		}
	}
	return true
}
