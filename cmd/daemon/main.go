package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"

	"github.com/geekjapan/JD-2J/frontend/web"
	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/internal/network"
)

func main() {
	// Transfers keep a few megabytes of blocks and make little garbage, so an earlier collection saves memory cheaply.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := console.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, web.Handler(), network.Policy{}); err != nil {
		fmt.Fprintln(os.Stderr, "daemon:", err)
		os.Exit(1)
	}
}
