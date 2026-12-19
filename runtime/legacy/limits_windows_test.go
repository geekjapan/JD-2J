//go:build legacy_probe && windows

package legacy

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestJobLimits(t *testing.T) {
	if os.Getenv("JD2J_TEST_JOB") == "child" {
		var goAhead [1]byte
		if _, err := os.Stdin.Read(goAhead[:]); err != nil || goAhead[0] != 1 {
			os.Exit(70)
		}
		addr, err := windows.VirtualAlloc(0, 768<<20, windows.MEM_RESERVE|windows.MEM_COMMIT, windows.PAGE_READWRITE)
		if err == nil || addr != 0 {
			os.Exit(71)
		}
		fmt.Println("reservation refused")
		deadline := time.Now().Add(12 * time.Second)
		for time.Now().Before(deadline) {
		}
		os.Exit(72)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestJobLimits$")
	cmd.Env = append(os.Environ(), "JD2J_TEST_JOB=child")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	closeJob, err := startJob(cmd, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer closeJob()
	if _, err := in.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	text := bufio.NewScanner(out)
	if !text.Scan() || text.Text() != "reservation refused" {
		t.Fatal("memory limit not observed")
	}
	if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() == 72 || ctx.Err() != nil {
		t.Fatal("CPU limit not observed", err)
	}
	t.Log("legacy-limits os=windows memory=job-denied cpu=job-stopped")
}
