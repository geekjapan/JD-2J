// Command sign prints an ephemeral test key and one signed synthetic crawler as JSON.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"

	"github.com/geekjapan/JD-2J/internal/update"
	"github.com/geekjapan/JD-2J/tests/linkfixture"
)

func main() {
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	p := update.Policy{Plugin: "test-link", Runtime: "dsl", Key: public, Origin: "https://files.example"}
	data, err := linkfixture.Sign(p, key, 1, 1, 0, 3600)
	if err != nil {
		log.Fatal(err)
	}
	if err = json.NewEncoder(os.Stdout).Encode(map[string]any{"key": hex.EncodeToString(public), "signed": data}); err != nil {
		log.Fatal(err)
	}
}
