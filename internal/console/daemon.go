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
	"sync/atomic"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func Run(ctx context.Context, args []string, input io.Reader, out io.Writer, assets http.Handler, test network.Policy) (result error) {
	fixture := test.FixtureOrigin
	flags := flag.NewFlagSet("daemon", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", ".", "private download directory")
	addr := flags.String("listen", "127.0.0.1:0", "literal IP and port")
	cert := flags.String("tls-cert", "", "TLS certificate file")
	key := flags.String("tls-key", "", "TLS private key file")
	options := download.Options{Retries: 2, FixtureRoots: test.FixtureRoots}
	flags.Func("fixture-origin", "restrict a local test daemon to one http://127.0.0.1:port origin", func(raw string) error {
		u, err := Endpoint(raw)
		if fixture != "" || err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" {
			return errConfig
		}
		fixture = raw
		options.RequireFresh = true
		return nil
	})
	crawlers := make(map[string]update.Policy)
	flags.Func("crawler", "enable an installed ID.RUNTIME,HTTPS_ORIGIN,PUBLIC_KEY_HEX (repeatable)", func(raw string) error {
		return pinCrawler(crawlers, raw)
	})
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
	if fixture != "" && (secure || *addr != "127.0.0.1:0") {
		return errConfig
	}
	options.FixtureOrigin = fixture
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
	options.Authority = func(principal string, x download.Intent, current download.Lookup) (api.Grant, error) {
		return handler.authorize(principal, x, current)
	}
	db, err := download.Open(*dir, options)
	if errors.Is(err, download.ErrVersion) {
		return err
	}
	if err != nil {
		return errors.New("cannot open private queue")
	}
	defer func() {
		if db.Close() != nil {
			result = errors.Join(result, download.ErrDisk)
		}
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := &http.Server{
		MaxHeaderBytes: 16384, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, ErrorLog: log.New(io.Discard, "", 0),
	}
	served := make(chan error, 1)
	var diskFailure atomic.Bool
	start := func(worker context.Context) error {
		var err error
		handler, err = New(db, origin, fixture, assets)
		if err != nil {
			return err
		}
		if err = handler.configureCrawlers(crawlers); err != nil {
			return err
		}
		handler.stopping = worker.Done()
		handler.onDiskFailure = func() {
			diskFailure.Store(true)
			cancel()
		}
		server.BaseContext = func(net.Listener) context.Context { return worker }
		server.Handler = handler
		if _, err := fmt.Fprintln(out, origin); err != nil {
			return errors.New("cannot announce listener")
		}
		go func() {
			served <- server.Serve(listener)
			cancel()
		}()
		go func() {
			scanner := bufio.NewScanner(input)
			for scanner.Scan() && worker.Err() == nil {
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
		return nil
	}
	var shutdownErr error
	stop := func() {
		cancel()
		// Active handlers retain their I/O deadlines. Wait for their DB writes before unlocking.
		if err := server.Shutdown(context.Background()); err != nil {
			shutdownErr = errors.New("listener shutdown failed")
		}
		if !errors.Is(<-served, http.ErrServerClosed) {
			shutdownErr = errors.New("listener stopped")
		}
	}
	err = db.Watch(ctx, start, stop)
	if diskFailure.Load() {
		return errors.Join(download.ErrDisk, shutdownErr)
	}
	if errors.Is(err, download.ErrDisk) {
		return errors.Join(err, shutdownErr)
	}
	if shutdownErr != nil {
		return shutdownErr
	}
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
