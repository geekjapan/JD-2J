//go:build legacy_lab && (darwin || linux)

package legacy

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os/exec"
	"path/filepath"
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
		run := func(ctx context.Context, cmd ...string) ([]byte, error) {
			return exec.CommandContext(ctx, "docker", append([]string{"--host", host}, cmd...)...).Output()
		}
		return launchContainer(ctx, name, args[2:], run, func(id string) (*process, error) {
			life, stop := context.WithTimeout(context.Background(), 135*time.Second)
			p, err := start(exec.CommandContext(life, "docker", "--host", host, "start", "-ai", id))
			if err != nil {
				stop()
				return nil, err
			}
			// The daemon owns the process tree. Only close the local attachment after container cleanup.
			p.kill = func() error { stop(); return nil }
			return p, nil
		})
	}}
}
