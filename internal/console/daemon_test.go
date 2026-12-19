package console

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/geekjapan/JD-2J/frontend/web"
)

func TestListenerPolicy(t *testing.T) {
	for _, args := range [][]string{{"-listen", "192.0.2.1:8443"}, {"-listen", "0.0.0.0:1234"}, {"-tls-cert", "absent"}, {"-tls-key", "absent"}, {"-tls-key", "missing", "-tls-cert", "missing"}} {
		if err := Run(t.Context(), args, strings.NewReader("stop\n"), io.Discard, nil, ""); err != errConfig {
			t.Fatal("unexpected listener policy", err)
		}
	}
}

func TestSecureDaemon(t *testing.T) {
	dir := privateDir(t)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, kind string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	args := []string{"-dir", dir, "-tls-cert", write("server.crt", "CERTIFICATE", cert), "-tls-key", write("server.key", "PRIVATE KEY", raw)}
	input, commands := io.Pipe()
	output, console := io.Pipe()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	defer commands.Close()
	defer output.Close()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, args, input, console, web.Handler(), "")
		console.Close()
		input.Close()
	}()
	reader := bufio.NewReader(output)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "https://127.0.0.1:") {
		t.Fatal("TLS daemon not ready")
	}
	location := strings.TrimSpace(line)
	roots := x509.NewCertPool()
	leaf, err := x509.ParseCertificate(cert)
	if err != nil {
		t.Fatal(err)
	}
	roots.AddCert(leaf)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
	defer client.CloseIdleConnections()
	for _, path := range []string{"/", "/app.js", "/style.css", "/v1/jobs"} {
		res, err := client.Get(location + path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		want := 200
		if path == "/v1/jobs" {
			want = 401
		}
		if err != nil || len(body) == 0 || res.StatusCode != want || res.TLS == nil || res.TLS.Version != tls.VersionTLS13 {
			t.Fatal("unexpected response", path)
		}
	}
	old := &tls.Config{RootCAs: roots, MaxVersion: tls.VersionTLS12}
	if conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", strings.TrimPrefix(location, "https://"), old); err == nil {
		conn.Close()
		t.Fatal("TLS downgrade")
	}
	if _, err := io.WriteString(commands, "stop\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
