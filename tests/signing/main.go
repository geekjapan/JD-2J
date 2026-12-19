//go:build signing_fixture

// Test-only, ephemeral signing process. No private material enters a file or child console.
package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
)

func main() {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		os.Exit(1)
	}
	fmt.Printf("%x\n", pub)
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(nil, 2<<20)
	for scanner.Scan() {
		b, err := base64.StdEncoding.DecodeString(scanner.Text())
		if err != nil {
			os.Exit(1)
		}
		fmt.Println(base64.StdEncoding.EncodeToString(ed25519.Sign(key, b)))
	}
	if scanner.Err() != nil {
		os.Exit(1)
	}
}
