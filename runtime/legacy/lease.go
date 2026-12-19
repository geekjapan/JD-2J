package legacy

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

var errCleanup = errors.New("unconfirmed worker cleanup")
var containerID = regexp.MustCompile("^[a-f0-9]{64}$")

type dockerCommand func(context.Context, ...string) ([]byte, error)

// Look up only this launch, including when the daemon never returned a container ID.
func cleanup(run dockerCommand, name, expected string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	list := func() (string, error) {
		b, err := run(ctx, "ps", "-aq", "--no-trunc", "--filter", "name=^/"+name+"$", "--filter", "label=org.jd2j.session="+name)
		return strings.TrimSpace(string(b)), err
	}
	id, err := list()
	if err != nil {
		return errCleanup
	}
	if id == "" {
		return nil
	}
	if !containerID.MatchString(id) || expected != "" && id != expected {
		return errCleanup
	}
	_, removeErr := run(ctx, "rm", "--force", id)
	for ctx.Err() == nil {
		remaining, err := list()
		if err != nil {
			return errCleanup
		}
		if remaining == "" {
			return nil
		}
		if remaining != id || removeErr != nil {
			return errCleanup
		}
		time.Sleep(30 * time.Millisecond)
	}
	return errCleanup
}

func launchContainer(ctx context.Context, name string, args []string, run dockerCommand, attach func(string) (*process, error)) (*process, error) {
	if ctx.Err() != nil {
		return nil, api.Public(ctx.Err())
	}
	setup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	data, err := run(setup, args...)
	id := strings.TrimSpace(string(data))
	if err != nil || !containerID.MatchString(id) {
		// A late create cannot be ruled out on a missing reply. Retire the supervisor even after a clean lookup.
		return nil, errors.Join(errCleanup, cleanup(run, name, ""))
	}
	if ctx.Err() != nil {
		return nil, errors.Join(api.Public(ctx.Err()), cleanup(run, name, id))
	}
	p, err := attach(id)
	if err != nil {
		return nil, errors.Join(err, cleanup(run, name, id))
	}
	stop := p.kill
	p.kill = func() error { return errors.Join(cleanup(run, name, id), stop()) }
	return p, nil
}
