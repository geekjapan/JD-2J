package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/geekjapan/JD-2J/internal/consoleclient"
)

func remote(ctx context.Context, origin string, input io.Reader, w io.Writer) (result error) {
	p, code, err := consoleclient.Open(ctx, origin)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, p.Close()) }()
	if err = json.NewEncoder(w).Encode(map[string]string{"code": code}); err != nil {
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
		role, err := p.Role(pending)
		if err != nil {
			return err
		}
		if role != "" {
			if err = json.NewEncoder(w).Encode(map[string]string{"role": role}); err != nil {
				return err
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
		case "list", "next", "watch":
			if action == "list" {
				err = p.List(ctx, w)
			} else {
				err = p.Events(ctx, w, action == "next")
			}
			if errors.Is(err, consoleclient.ErrOutdated) {
				// Every other command still works on this connection.
				fmt.Fprintln(os.Stderr, "jd2j:", err)
				continue
			}
			if err != nil || action == "watch" {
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
		raw, err := p.Call(ctx, path, body)
		if err != nil {
			return err
		}
		if action == "plan" {
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["id"], &planID) != nil || len(planID) < 26 || !consoleclient.SafeText(planID) {
				return consoleclient.ErrRemote
			}
			delete(fields, "id")
			raw, err = json.Marshal(fields)
			if err != nil {
				return consoleclient.ErrRemote
			}
			raw = append(raw, '\n')
		}
		if _, err = w.Write(raw); err != nil {
			return err
		}
	}
}
