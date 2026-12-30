// Command sign writes update.json for a release. The private key comes from SIGNING_KEY.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "newkey" { // for the tests: private key, then public key
		p, k, _ := ed25519.GenerateKey(rand.Reader)
		fmt.Println(base64.StdEncoding.EncodeToString(k.Seed()), base64.StdEncoding.EncodeToString(p))
		return
	}
	if len(os.Args) != 4 {
		fail("use: sign VERSION EXE update.json")
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(os.Getenv("SIGNING_KEY")))
	if err != nil || len(seed) != ed25519.SeedSize {
		fail("the secret SIGNING_KEY is missing or not correct")
	}
	exe, err := os.ReadFile(os.Args[2])
	if err != nil {
		fail(err.Error())
	}
	h := sha256.Sum256(exe)
	sum := hex.EncodeToString(h[:])
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), []byte("vts-bill-sender\n"+os.Args[1]+"\n"+sum))
	b, _ := json.Marshal(map[string]string{"Version": os.Args[1], "SHA256": sum, "Signature": base64.StdEncoding.EncodeToString(sig)})
	if err := os.WriteFile(os.Args[3], b, 0o644); err != nil {
		fail(err.Error())
	}
}

func fail(s string) { fmt.Fprintln(os.Stderr, s); os.Exit(1) }
