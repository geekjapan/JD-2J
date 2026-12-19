//go:build legacy_lab && (darwin || linux)

package legacy

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

// Offline enables the pinned lab adapter only in a development build from a trusted checkout.
func Offline(repo, cache string) *Supervisor {
	return &Supervisor{idle: 5 * time.Second, launch: func(ctx context.Context) (*process, error) {
		name := "jd2j-legacy-" + strings.ToLower(rand.Text())
		resolve := exec.CommandContext(ctx, "python3", "-I", filepath.Join(repo, "tools", "legacy", "sandbox.py"), cache, name)
		data, err := resolve.Output()
		var args []string
		if err != nil || json.Unmarshal(data, &args) != nil || len(args) < 4 || args[0] != "--host" || !strings.HasPrefix(args[1], "unix:///") || args[2] != "create" {
			return nil, api.Denied
		}
		host := args[1]
		// Let create finish independently of request cancellation so the new ID can be reaped.
		setup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		created, err := exec.CommandContext(setup, "docker", args...).Output()
		id := strings.TrimSpace(string(created))
		if err != nil || !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(id) {
			return nil, api.Unavailable
		}
		remove := func() error {
			limit, done := context.WithTimeout(context.Background(), 15*time.Second)
			defer done()
			// --rm also removes containers that exit before the supervisor asks them to stop.
			exec.CommandContext(limit, "docker", "--host", host, "rm", "--force", id).Run()
			for limit.Err() == nil {
				remaining, err := exec.CommandContext(limit, "docker", "--host", host, "ps", "-aq", "--no-trunc", "--filter", "id="+id).Output()
				if err != nil {
					return api.Unavailable
				}
				if len(remaining) == 0 {
					return nil
				}
				time.Sleep(30 * time.Millisecond)
			}
			return api.Unavailable
		}
		if ctx.Err() != nil {
			return nil, errors.Join(api.Public(ctx.Err()), remove())
		}
		life, stop := context.WithTimeout(context.Background(), 135*time.Second)
		p, err := start(exec.CommandContext(life, "docker", "--host", host, "start", "-ai", id))
		if err != nil {
			stop()
			return nil, errors.Join(err, remove())
		}
		// The daemon owns the process tree. Remove the container before closing the local attachment.
		p.kill = func() error {
			defer stop()
			return remove()
		}
		return p, nil
	}}
}
