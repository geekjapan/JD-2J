package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/geekjapan/JD-2J/frontend/web"
	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/internal/network"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := console.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, web.Handler(), network.Policy{}); err != nil {
		fmt.Fprintln(os.Stderr, "daemon:", err)
		os.Exit(1)
	}
}
