//go:build interface_probe

package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"

	"github.com/geekjapan/JD-2J/internal/console"
	"github.com/geekjapan/JD-2J/internal/download"
	"github.com/geekjapan/JD-2J/internal/network"
	"github.com/geekjapan/JD-2J/internal/update"
	api "github.com/geekjapan/JD-2J/pkg/pluginapi"
	"github.com/geekjapan/JD-2J/tests/linkfixture"
	"github.com/geekjapan/JD-2J/tests/ui/driver"
)

func main() {
	if len(os.Args) != 5 || !regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]{1,5}$`).MatchString(os.Args[2]) {
		os.Exit(2)
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx := context.Background()
	upstream, err := url.Parse(os.Args[2])
	if err != nil {
		return err
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.Transport = &http.Transport{}
	server := httptest.NewTLSServer(proxy)
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	policy := network.Policy{FixtureOrigin: server.URL, FixtureRoots: roots}

	if os.Args[4] == "tracking" {
		fmt.Println(server.URL)
		args := []string{"-dir", os.Args[1]}
		for _, runtime := range []string{"dsl", "wasm"} {
			args = append(args, "-crawler", fmt.Sprintf("fixture-mapper.%s,%s,%s", runtime, server.URL, os.Args[3]))
		}
		return console.Run(ctx, args, os.Stdin, os.Stdout, nil, policy)
	}

	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	p := update.Policy{Plugin: "test-link", Runtime: "dsl", Key: public, Origin: server.URL}
	data, err := linkfixture.Sign(p, key, 1, 1, 0, 300)
	if err != nil {
		return err
	}
	db, err := download.Open(os.Args[1], download.Options{RequireFresh: true})
	if err != nil {
		return err
	}
	if err = errors.Join(p.Install(ctx, db, data, update.ReleaseTrust{SHA256: api.Sum(data)}), db.Close()); err != nil {
		return err
	}
	fmt.Println(server.URL)
	handler := driver.Assets(server.URL, os.Args[3], os.Args[4])
	args := []string{"-dir", os.Args[1], "-crawler", fmt.Sprintf("%s,%s,%x", p.Slot(), p.Origin, p.Key)}
	return console.Run(ctx, args, os.Stdin, os.Stdout, handler, policy)
}
