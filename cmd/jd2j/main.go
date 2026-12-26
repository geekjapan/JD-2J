package main

import (
	"bufio"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path"
	"runtime"
	"time"

	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
)

const usage = `jd2j <command> [options] [argument]

  remote ORIGIN    pair with the daemon and read commands from stdin
  get URL      enqueue and transfer
  add URL      enqueue only
  run [ID]     download a job or a snapshot of all queued jobs
  run -watch   keep accepting new jobs until interrupted
  run -batch   drain one snapshot per "run" line on stdin, then report elapsed time
  list         list jobs without URLs
  status ID    read one job
  pause ID     request a pause
  resume ID    requeue a paused or failed job
  cancel ID    stop a job

Use -dir for an existing private download directory. For resume, run the
worker again with the same directory. Status is returned as JSON.`

func run(ctx context.Context, args []string, w io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(w, usage)
		return nil
	}
	action := args[0]
	if action == "remote" {
		if len(args) != 2 {
			return errors.New("expected daemon origin")
		}
		return remote(ctx, args[1], os.Stdin, w)
	}
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", ".", "private download directory")
	var spec download.Spec
	var watch, batch bool
	if action == "run" {
		flags.BoolVar(&watch, "watch", false, "watch for queued jobs until interrupted")
		flags.BoolVar(&batch, "batch", false, "run one queue snapshot per run line on stdin")
	}
	var opt download.Options
	var certificate string
	access := action == "get" || action == "run"
	var size int64
	if action == "get" || action == "add" {
		flags.StringVar(&spec.Name, "name", "", "output file name")
		flags.StringVar(&spec.SHA256, "sha256", "", "expected SHA-256, hex")
		flags.Int64Var(&size, "size", -1, "expected number of bytes")
		flags.IntVar(&spec.Priority, "priority", 0, "priority from -10 to 10")
		flags.IntVar(&spec.Parts, "parts", 1, "parallel ranges per job (1-16)")
	}
	if access {
		flags.IntVar(&opt.Jobs, "jobs", 2, "parallel jobs (1-32)")
		flags.IntVar(&opt.Connections, "connections", 4, "total simultaneous requests (1-32)")
		flags.IntVar(&opt.Retries, "retries", 2, "maximum retries per job")
		flags.Int64Var(&opt.BytesPerSecond, "rate", 0, "aggregate bytes/second, 0 means unlimited")
		flags.DurationVar(&opt.Timeout, "timeout", 24*time.Hour, "deadline per job")
		flags.StringVar(&opt.FixtureOrigin, "fixture-origin", "", "restrict to this literal loopback test origin")
		flags.StringVar(&certificate, "fixture-cert", "", "base64 DER certificate for an HTTPS loopback fixture only")
	}
	bad := errors.New("invalid command or options, use jd2j help")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		flags.SetOutput(w)
		flags.PrintDefaults()
		return nil
	} else if err != nil {
		return bad
	}
	if certificate != "" {
		origin, err := network.Parse(opt.FixtureOrigin)
		policy := network.Policy{FixtureOrigin: opt.FixtureOrigin}
		if err != nil || origin.Scheme != "https" || policy.Check(origin) != nil || len(certificate) > 16384 {
			return bad
		}
		der, err := base64.StdEncoding.Strict().DecodeString(certificate)
		if err != nil {
			return bad
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil || cert.VerifyHostname(origin.Hostname()) != nil {
			return bad
		}
		opt.FixtureRoots = x509.NewCertPool()
		opt.FixtureRoots.AddCert(cert)
	}
	switch action {
	case "get", "add":
		if flags.NArg() != 1 || size < -1 {
			return bad
		}
		spec.URL = flags.Arg(0)
		u, err := network.Parse(spec.URL)
		if err != nil {
			return err
		}
		if spec.Name == "" {
			spec.Name = path.Base(u.Path)
		}
		if size >= 0 {
			spec.Size = &size
		}
		if err = spec.Validate(); err != nil {
			return err
		}
	case "run":
		if flags.NArg() > 1 || (watch || batch) && flags.NArg() != 0 || watch && batch {
			return bad
		}
	case "list":
		if flags.NArg() != 0 {
			return bad
		}
	case "status", "pause", "resume", "cancel":
		if flags.NArg() != 1 || flags.Arg(0) == "" {
			return bad
		}
	default:
		return bad
	}
	db, err := download.Open(*dir, opt)
	if err != nil {
		return err
	}
	defer db.Close()
	emit := func(v any, err error) error {
		if err != nil {
			return err
		}
		return json.NewEncoder(w).Encode(v)
	}
	id := flags.Arg(0)
	switch action {
	case "get", "add":
		job, err := db.Add(spec)
		if errors.Is(err, download.ErrCollision) {
			job, err = retry(db, spec, *dir)
		}
		if err != nil {
			return err
		}
		if action == "add" {
			return emit(job, nil)
		}
		id = job.ID
	case "list":
		return emit(db.List())
	case "status":
		return emit(db.Get(id))
	case "pause", "cancel", "resume":
		return emit(db.Control(id, action))
	}
	ready := func() error { return emit(map[string]string{"state": "ready"}, nil) }
	if batch {
		return batches(ctx, db, os.Stdin, w, ready)
	}
	if watch {
		err = db.Watch(ctx, func(context.Context) error { return ready() }, nil)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
	err = db.Run(ctx, id)
	var output error
	if id == "" {
		output = emit(db.List())
	} else {
		output = emit(db.Get(id))
	}
	return errors.Join(err, output)
}

// Closing inherited stdin need not interrupt a blocking read. Only the scanner can outlive cancellation.
func readCommand(ctx context.Context, scanner *bufio.Scanner) (bool, error) {
	scanned := make(chan bool, 1)
	go func() { scanned <- scanner.Scan() }()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case ok := <-scanned:
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return ok, scanner.Err()
	}
}

func batches(ctx context.Context, db *download.Engine, r io.Reader, w io.Writer, ready func() error) error {
	if err := ready(); err != nil {
		return err
	}
	scanner := bufio.NewScanner(r)
	for {
		if ok, err := readCommand(ctx, scanner); !ok {
			return err
		}
		if scanner.Text() != "run" {
			return errors.New("expected run")
		}
		start := time.Now()
		if err := db.Run(ctx, ""); err != nil {
			return err
		}
		if err := json.NewEncoder(w).Encode(map[string]int64{"elapsed_ns": time.Since(start).Nanoseconds()}); err != nil {
			return err
		}
	}
}

// collision names what keeps the output name: a file in dir, or the unfinished job.
type collision struct {
	dir, name string
	job       download.Job
}

func (c collision) Error() string { return download.ErrCollision.Error() }
func (c collision) Unwrap() error { return download.ErrCollision }

// retry lets the same get or add run again after a failure. Any other request leaves the name with its holder.
func retry(db *download.Engine, spec download.Spec, dir string) (download.Job, error) {
	job, err := db.Retry(spec)
	if !errors.Is(err, download.ErrState) {
		return job, err
	}
	c := collision{dir: dir, name: spec.Name}
	if holder, err := db.Holder(spec.Name); err == nil {
		c.job = holder
	} else if !errors.Is(err, download.ErrState) {
		return download.Job{}, err
	}
	return download.Job{}, c
}

// The error names the cause. Add the next step where the user can fix it.
func explain(err error) string {
	var c collision
	if errors.As(err, &c) {
		if c.job.ID == "" {
			return fmt.Sprintf("%v. %s already exists in %s. Choose another -name. The existing file is unchanged.", err, c.name, c.dir)
		}
		return fmt.Sprintf(`%v. Job %s (%s) uses the name %s. Choose another -name, or cancel that job with: jd2j cancel -dir "%s" %s`,
			err, c.job.ID, c.job.State, c.name, c.dir, c.job.ID)
	}
	var refused *download.UnsafeDir
	if errors.As(err, &refused) {
		return err.Error() + ". " + explainDir(refused)
	}
	// A job reports its stored failure text, so compare the text as download.Reason does.
	if errors.Is(err, network.ErrDenied) || err.Error() == network.ErrDenied.Error() {
		return err.Error() + ". JD-2J connects only to public addresses. It refuses local, private and link-local addresses, also after a redirect."
	}
	switch download.Reason(err.Error()) {
	case "collision":
		return err.Error() + ". Choose another -name. The existing file or job is unchanged."
	case "integrity":
		return err.Error() + ". Check -size, -sha256 and the source. If they are right or were not given, the partial file in the download directory was changed during the transfer. If a failed job holds the name, cancel it before adding it again."
	case "unavailable":
		return err.Error() + ". The source did not answer properly and no retries remain. Resume the job and run it later."
	}
	return err.Error()
}

func explainDir(u *download.UnsafeDir) string {
	switch u.Problem {
	case "missing":
		return u.Path + " does not exist. Create it, then run the command again."
	case "file":
		return u.Path + " is not a directory. Give -dir a directory."
	case "link":
		return u.Path + " is a link, junction or other reparse point, such as a cloud file placeholder. Use an ordinary local directory."
	case "owner":
		return u.Path + " is owned by " + u.Who + ". Use a directory that you own."
	case "shared":
		if runtime.GOOS == "windows" {
			return u.Path + " can be changed by " + u.Who + ". Use a folder that only you, Administrators and SYSTEM can change, such as a new folder in your user profile."
		}
		return u.Path + " can be changed by " + u.Who + ". Remove their write access with chmod go-w, or use a new directory in your home directory."
	case "exposed":
		return u.Path + " can be accessed by " + u.Who + ". JD-2J keeps this data private to you. Restore its permissions, or use a new download directory."
	}
	return u.Path
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "jd2j:", explain(err))
		os.Exit(1)
	}
}
