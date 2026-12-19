//go:build legacy_probe

package legacy

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/pkg/protocol"
)

func javaFixture(t *testing.T) (string, string) {
	t.Helper()
	classes := t.TempDir()
	c := exec.CommandContext(t.Context(), "javac", "-proc:none", "-encoding", "UTF-8", "-Xlint:all", "-Werror", "-d", classes, "../../bridge/jdownloader/Wire.java", "../../tests/legacy/Probe.java")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v %s", err, out)
	}
	java, err := exec.LookPath("java")
	if err != nil {
		t.Fatal(err)
	}
	return java, classes
}

func probeCommand(t *testing.T, java, classes, port string) *exec.Cmd {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command(java, "-Xms8m", "-Xmx48m", "-XX:+UseSerialGC", "-XX:ActiveProcessorCount=1", "-Duser.home="+dir, "-Djava.io.tmpdir="+dir, "-cp", classes, "Probe", port)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMP=" + dir, "TEMP=" + dir, "USERPROFILE=" + dir}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return cmd
}

func TestJavaBoundary(t *testing.T) {
	java, classes := javaFixture(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	launches := 0
	s := Supervisor{idle: 5 * time.Second, launch: func(context.Context) (*process, error) {
		launches++
		return start(probeCommand(t, java, classes, port))
	}}
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	call := func(who, name string, want error) string {
		t.Helper()
		req := api.Request{API: api.Version, Method: api.FetchMetadata, URL: "https://test.invalid/" + name}
		r, err := s.call(ctx, scope{who, "pinned"}, req)
		if err != want {
			t.Fatalf("%s got %v want %v", name, err, want)
		}
		return r.Status
	}
	if launches != 0 {
		t.Fatal("eager launch")
	}
	one := call("alice", "ready", nil)
	if one == "" || one != call("alice", "ready", nil) || launches != 1 {
		t.Fatal("worker reuse")
	}
	network := call("alice", "loopback", nil)
	if network != "reachable" && network != "blocked" {
		t.Fatal("missing network observation")
	}
	if _, err := os.Stat(filepath.Join(s.worker.cmd.Dir, "probe")); err != nil {
		t.Fatal(err)
	}
	if one == call("bob", "ready", nil) || launches != 2 {
		t.Fatal("session shared")
	}
	child := call("bob", "child", nil)
	call("bob", "crash", api.Unavailable)
	if s.worker != nil {
		t.Fatal("crashed worker retained")
	}
	if err := exec.CommandContext(ctx, java, "-cp", classes, "Probe", "reaped", child).Run(); err != nil {
		t.Fatal("orphan", err)
	}
	call("bob", "ready", nil)
	call("bob", "unknown", api.Unsupported)
	call("bob", "error", api.Unavailable)
	call("bob", "ready", nil)
	timeout, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	_, err = s.call(timeout, scope{"bob", "pinned"}, api.Request{API: api.Version, Method: api.FetchMetadata, URL: "https://test.invalid/hang"})
	stop()
	if err != api.Limit || s.worker != nil {
		t.Fatal("timeout did not stop worker", err)
	}
	s.idle = 100 * time.Millisecond
	call("bob", "ready", nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.mu.Lock()
		done := s.worker == nil
		s.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("idle worker survived")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	call("bob", "ready", api.Denied)
	t.Logf("legacy-probe os=%s dedicated=true ipc=true loopback=%s child=reaped crash=closed timeout=closed idle=closed live_loader=denied", runtime.GOOS, network)
}

func TestWireRejection(t *testing.T) {
	java, classes := javaFixture(t)
	for _, kind := range []string{"tamper", "replay", "wrong-key", "oversize"} {
		t.Run(kind, func(t *testing.T) {
			proc, err := start(probeCommand(t, java, classes, "0"))
			if err != nil {
				t.Fatal(err)
			}
			s := Supervisor{worker: proc}
			defer s.Close()
			if _, err := proc.input.Write(proc.key[:]); err != nil {
				t.Fatal(err)
			}
			payload, _ := json.Marshal(api.Request{API: api.Version, Method: api.FetchMetadata, URL: "https://test.invalid/ready"})
			var frame bytes.Buffer
			sender := proc.key
			if kind == "wrong-key" {
				sender[0] ^= 1
			}
			if err := send(&frame, sender[:], protocol.Frame{Version: 1, RequestID: "r1", Kind: "request", JSON: payload}); err != nil {
				t.Fatal(err)
			}
			data := frame.Bytes()
			switch kind {
			case "replay":
				if _, err := proc.input.Write(data); err != nil {
					t.Fatal(err)
				}
				if _, err := receive(proc.output, proc.key[:], "r1"); err != nil {
					t.Fatal(err)
				}
			case "oversize":
				data = []byte{0, 1, 0, 1}
			case "tamper":
				data[21] ^= 1
			}
			if _, err := proc.input.Write(data); err != nil {
				t.Fatal(err)
			}
			if err := proc.input.Close(); err != nil {
				t.Fatal(err)
			}
			if n, err := proc.output.Read(make([]byte, 1)); err == nil || n > 0 {
				t.Fatal("response to invalid traffic")
			}
		})
	}
}
