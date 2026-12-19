package legacy

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"sync"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/sdk"
)

type process struct {
	cmd      *exec.Cmd
	input    io.WriteCloser
	output   io.ReadCloser
	key      [32]byte
	sequence uint64
	done     chan struct{}
	kill     func() error
}

func start(cmd *exec.Cmd) (*process, error) {
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, api.Unavailable
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, api.Unavailable
	}
	kill, err := startGroup(cmd)
	if err != nil {
		input.Close()
		output.Close()
		return nil, api.Denied
	}
	p := &process{cmd: cmd, input: input, output: output, kill: kill}
	rand.Read(p.key[:])
	return p, nil
}

func (p *process) call(r api.Request) (api.Result, error) {
	if p.sequence == 0 {
		if n, err := p.input.Write(p.key[:]); err != nil || n != len(p.key) {
			return api.Result{}, api.Unavailable
		}
	}
	p.sequence++
	return exchange(p.input, p.output, p.key[:], "r"+strconv.FormatUint(p.sequence, 10), r)
}

type scope struct{ principal, digest string }

// Supervisor serializes requests. Only the offline lab build can install a Java launcher.
type Supervisor struct {
	mu     sync.Mutex
	launch func(context.Context) (*process, error)
	idle   time.Duration
	worker *process
	scope  scope
	timer  *time.Timer
	closed bool
	failed bool
}

func (s *Supervisor) stop() error {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	p := s.worker
	if p == nil {
		return nil
	}
	s.worker = nil
	err := p.kill()
	if err != nil {
		p.cmd.Process.Kill()
	}
	p.input.Close()
	p.output.Close()
	p.cmd.Wait()
	if p.done != nil {
		<-p.done
	}
	clear(p.key[:])
	s.scope = scope{}
	if err != nil {
		s.closed = true
		s.failed = true
		return api.Unavailable
	}
	return nil
}

func (s *Supervisor) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.failed {
		return api.Unavailable
	}
	return s.stop()
}

func (s *Supervisor) call(ctx context.Context, binding scope, r api.Request) (api.Result, error) {
	var empty api.Result
	if !s.mu.TryLock() {
		return empty, api.Unavailable
	}
	defer s.mu.Unlock()
	if s.closed || s.launch == nil || s.idle <= 0 {
		return empty, api.Denied
	}
	if ctx.Err() != nil {
		return empty, api.Public(ctx.Err())
	}
	if s.worker != nil && s.scope != binding {
		if err := s.stop(); err != nil {
			return empty, err
		}
	}
	if s.worker == nil {
		worker, err := s.launch(ctx)
		if err != nil {
			if errors.Is(err, errCleanup) {
				s.closed, s.failed = true, true
				return empty, api.Unavailable
			}
			return empty, api.Public(err)
		}
		s.worker = worker
		s.scope = binding
		if ctx.Err() != nil {
			if s.stop() != nil {
				return empty, api.Unavailable
			}
			return empty, api.Public(ctx.Err())
		}
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	p := s.worker
	var result api.Result
	var err error
	done := make(chan struct{})
	p.done = done
	go func() {
		result, err = p.call(r)
		close(done)
	}()
	select {
	case <-ctx.Done():
		stopped := s.stop()
		if stopped != nil {
			return empty, stopped
		}
		return empty, api.Public(ctx.Err())
	case <-done:
	}
	if err != nil || ctx.Err() != nil {
		if s.stop() != nil {
			return empty, api.Unavailable
		}
		if ctx.Err() != nil {
			return empty, api.Public(ctx.Err())
		}
		return empty, api.Public(err)
	}
	var timer *time.Timer
	timer = time.AfterFunc(s.idle, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.timer == timer {
			s.stop()
		}
	})
	s.timer = timer
	return result, nil
}

type adapter struct {
	supervisor *Supervisor
	binding    scope
	manifest   api.Manifest
}

func (a adapter) Manifest() api.Manifest { return a.manifest }

func (a adapter) Invoke(ctx context.Context, r api.Request, _ api.Host) (api.Result, error) {
	result, err := a.supervisor.call(ctx, a.binding, r)
	if err != nil {
		return api.Result{}, err
	}
	return observation(r.Method, result)
}

func (s *Supervisor) Execute(ctx context.Context, principal string, m api.Manifest, r api.Request, host api.Host, grant func() api.Grant) (api.Result, error) {
	if !api.Identifier(principal) || m.Runtime != "legacy" || r.AccountRef != "" || r.OperationID != "" {
		return api.Result{}, api.Denied
	}
	if !allowedCase(r) {
		return api.Result{}, api.Unsupported
	}
	a := adapter{s, scope{principal, m.Digest()}, m}
	return sdk.Execute(ctx, a, r, host, grant)
}
