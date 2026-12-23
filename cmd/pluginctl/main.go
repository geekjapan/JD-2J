// Command pluginctl inspects links and manages signed offline crawlers without a JVM.
package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/geekjapan/JD-2J/internal/broker"
	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
)

func run(ctx context.Context, args []string, in io.Reader, out io.Writer) (result error) {
	if len(args) == 0 {
		return api.Invalid
	}
	if args[0] == "inspect" {
		return inspectLink(ctx, args[1:], in, out)
	}
	flags := flag.NewFlagSet("pluginctl", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	dir := flags.String("dir", ".", "existing private queue directory")
	key := flags.String("key", "", "pinned Ed25519 public key in hexadecimal")
	registry := flags.String("registry", "", "HTTPS registry origin (default: signed bytes on stdin)")
	var policy update.Policy
	var trust update.ReleaseTrust
	flags.StringVar(&trust.SHA256, "sha256", "", "independently confirmed package SHA-256 (required for first install or key change)")
	previous := flags.String("previous-key", "", "pinned previous public key for one local key change")
	revision := flags.Int("revision", 0, "revision to reject on this device")
	flags.StringVar(&policy.Plugin, "id", "", "expected plugin ID")
	flags.StringVar(&policy.Runtime, "runtime", "", "dsl or wasm")
	flags.StringVar(&policy.Origin, "origin", "", "allowed link origin")
	flags.IntVar(&policy.Cohort, "cohort", 99, "installation rollout group from 0 to 99")
	if args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(out, "pluginctl inspect [-runtime dsl|wasm] [-live ORIGIN] < check.json")
		fmt.Fprintln(out, "pluginctl install [options] | pluginctl reject -revision N [options] | pluginctl crawl [options] URL | pluginctl stage [options] NEW_DIRECTORY | pluginctl verify -key HEX ARCHIVE | pluginctl verify-review -key HEX")
		flags.SetOutput(out)
		flags.PrintDefaults()
		return nil
	}
	if flags.Parse(args[1:]) != nil {
		return api.Invalid
	}
	public, err := hex.DecodeString(*key)
	if err != nil || len(public) != ed25519.PublicKeySize {
		return api.Invalid
	}
	if args[0] == "verify" {
		if flags.NArg() != 1 || flags.NFlag() != 1 {
			return api.Invalid
		}
		return update.VerifyArchive(public, flags.Arg(0))
	}
	if args[0] == "verify-review" {
		if flags.NArg() != 0 || flags.NFlag() != 1 {
			return api.Invalid
		}
		raw, err := update.Read(in)
		if err != nil || len(raw) <= ed25519.SignatureSize || !ed25519.Verify(public, append([]byte("JD-2J review v1\n"), raw[ed25519.SignatureSize:]...), raw[:ed25519.SignatureSize]) {
			return api.Denied
		}
		return nil
	}
	policy.Key = public
	if !policy.Valid() {
		return api.Invalid
	}
	if args[0] != "install" && (*previous != "" || trust.SHA256 != "") || args[0] != "reject" && *revision != 0 {
		return api.Invalid
	}
	var data []byte
	switch args[0] {
	case "install":
		if flags.NArg() != 0 {
			return api.Invalid
		}
		if *previous != "" {
			trust.PreviousKey, err = hex.DecodeString(*previous)
			if err != nil || len(trust.PreviousKey) != ed25519.PublicKeySize || trust.SHA256 == "" {
				return api.Invalid
			}
		}
		if *registry == "" {
			data, err = update.Read(in)
		} else {
			data, err = policy.Fetch(ctx, *registry)
		}
		if err != nil {
			return err
		}
	case "reject":
		if flags.NArg() != 0 || *registry != "" || *revision < 1 {
			return api.Invalid
		}
	case "crawl", "stage":
		if flags.NArg() != 1 || *registry != "" {
			return api.Invalid
		}
	default:
		return api.Invalid
	}
	db, err := download.Open(*dir, download.Options{})
	if err != nil {
		return err
	}
	defer func() {
		if db.Close() != nil {
			result = download.ErrDisk
		}
	}()
	if args[0] == "install" {
		return policy.Install(ctx, db, data, trust)
	}
	if args[0] == "reject" {
		return policy.RejectRevision(ctx, db, *revision)
	}
	if args[0] == "stage" {
		return policy.Stage(ctx, db, flags.Arg(0))
	}
	link, err := policy.Crawl(ctx, db, flags.Arg(0))
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode([]string{link})
}

func publicError(err error) error {
	if errors.Is(err, download.ErrDisk) {
		return api.Unavailable
	}
	if errors.Is(err, download.ErrState) {
		return api.Conflict
	}
	if errors.Is(err, download.ErrVersion) {
		return err
	}
	switch err {
	case broker.Mismatch("cookie"), broker.Mismatch("requests"):
		return err
	}
	return api.Public(err)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:], os.Stdin, os.Stdout)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, publicError(err))
		os.Exit(1)
	}
}
