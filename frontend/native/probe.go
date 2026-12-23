//go:build cgo && interface_probe

package main

import (
	"encoding/json"
	"os"
	"slices"
)

// The probe edits the real widgets. Only the event loop can submit an action.
func newProbe() func(*screen) int {
	type instruction struct {
		Action, Job, Plugin, Site, URL, File, Size, Hash, Parts, Priority string
		Notify                                                            bool
	}
	in := make(chan instruction)
	go func() {
		defer close(in)
		decoder := json.NewDecoder(os.Stdin)
		var a instruction
		for decoder.Decode(&a) == nil {
			in <- a
			a = instruction{}
		}
	}()
	out := json.NewEncoder(os.Stdout)
	clicked := false
	answer := func(s *screen) {
		jobs := make([]map[string]any, len(s.jobs))
		for i, j := range s.jobs {
			jobs[i] = map[string]any{"state": j.State, "name": j.Name, "received": j.Received, "priority": j.Priority}
		}
		if out.Encode(map[string]any{
			"clicked": clicked, "code": s.code, "role": s.role, "heading": get(connection),
			"notice": get(notice), "review": get(review), "cleared": get(address) == "",
			"jobs": jobs, "title": get(queueTitle), "selected": get(selected), "scroll": scroll(0),
			"parts": get(parts), "priority": get(priority), "notify": selection(notify) == 1,
		}) != nil {
			os.Exit(1)
		}
		clicked = false
	}
	return func(s *screen) int {
		if clicked {
			answer(s)
			return 0
		}
		select {
		case a, ok := <-in:
			if !ok {
				return -1
			}
			if a.Action == "quit" {
				return press(-1)
			}
			if a.Action == "scroll" {
				scroll(1)
			}
			id := map[string]int{"connect": connect, "refresh": refresh, "propose": propose, "confirm": confirm,
				"discard": discard, "pause": pause, "resume": resume, "cancel": cancelJob, "save": save, "older": older, "newest": newest}[a.Action]
			switch id {
			case propose:
				set(address, a.URL)
				set(file, a.File)
				set(size, a.Size)
				set(hash, a.Hash)
				choose(source, slices.Index(s.plugins, a.Plugin))
				choose(site, slices.Index(s.sites, a.Site))
			case save:
				set(parts, a.Parts)
				set(priority, a.Priority)
				if a.Notify {
					choose(notify, 1)
				} else {
					choose(notify, 0)
				}
			}
			if a.Job != "" {
				choose(queue, -1)
				for i, j := range s.jobs {
					if j.Name == a.Job {
						choose(queue, i)
						break
					}
				}
				s.buttons()
			}
			if id != 0 && press(id) == id {
				clicked = true
				return id
			}
			answer(s)
		default:
		}
		return 0
	}
}
