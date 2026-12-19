package console

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func Run(ctx context.Context, args []string, input io.Reader, out io.Writer, assets http.Handler, fixture string) error {
	flags := flag.NewFlagSet("daemon", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", ".", "private download directory")
	addr := flags.String("listen", "127.0.0.1:0", "literal IP and port")
	cert := flags.String("tls-cert", "", "TLS certificate file")
	key := flags.String("tls-key", "", "TLS private key file")
	options := download.Options{FixtureOrigin: fixture, Retries: 2}
	flags.IntVar(&options.Jobs, "jobs", 2, "parallel jobs")
	flags.IntVar(&options.Connections, "connections", 4, "total simultaneous requests")
	flags.Int64Var(&options.BytesPerSecond, "rate", 0, "aggregate bytes/second")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		flags.SetOutput(out)
		flags.PrintDefaults()
		fmt.Fprintln(out, "stdin: grant CODE admin|operator|reader|ACCOUNT, revoke CODE, stop")
		return nil
	} else if err != nil || flags.NArg() != 0 || (*cert == "") != (*key == "") {
		return errConfig
	}
	secure := *key != ""
	if _, err := Origin(*addr, secure); err != nil {
		return errConfig
	}
	var pair tls.Certificate
	if secure {
		var err error
		if pair, err = tls.LoadX509KeyPair(*cert, *key); err != nil {
			return errConfig
		}
	}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return errors.New("listener unavailable")
	}
	defer listener.Close()
	origin, err := Origin(listener.Addr().String(), secure)
	if err != nil {
		return err
	}
	if secure {
		listener = tls.NewListener(listener, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}})
	}
	var handler *Server
	options.Authority = func(principal, id string) (api.Grant, bool) { return handler.grant(principal, id) }
	db, err := download.Open(*dir, options)
	if err != nil {
		return errors.New("cannot open private queue")
	}
	defer db.Close()
	handler, err = New(db, origin, fixture, assets)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	worker := make(chan error, 1)
	ready := make(chan struct{})
	go func() { worker <- db.Watch(ctx, func() error { close(ready); return nil }) }()
	select {
	case <-worker:
		return errors.New("worker unavailable")
	case <-ready:
	}
	server := &http.Server{
		Handler: handler, BaseContext: func(net.Listener) context.Context { return ctx },
		MaxHeaderBytes: 16384, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0),
	}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	if _, err := fmt.Fprintln(out, origin); err != nil {
		cancel()
	}
	go func() {
		scanner := bufio.NewScanner(input)
		for scanner.Scan() && ctx.Err() == nil {
			if scanner.Text() == "stop" {
				cancel()
				return
			}
			if handler.Command(scanner.Text()) {
				fmt.Fprintln(out, "ok")
			} else {
				fmt.Fprintln(out, "refused")
			}
		}
	}()
	var exit error
	select {
	case <-ctx.Done():
	case <-served:
		exit = errors.New("listener stopped")
	case err := <-worker:
		if !errors.Is(err, context.Canceled) {
			exit = errors.New("worker stopped")
		}
		worker = nil
	}
	cancel()
	timeout, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if err := server.Shutdown(timeout); err != nil {
		server.Close()
		exit = errors.New("shutdown timed out")
	}
	if worker != nil {
		if err := <-worker; err != nil && !errors.Is(err, context.Canceled) {
			exit = errors.New("queue shutdown failed")
		}
	}
	return exit
}
