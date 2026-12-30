package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{{"1.1.0", "", true}, {"1.1.0", "1.0.9", true}, {"1.10.0", "1.9.0", true}, {"1.1.0", "1.1.0", false}, {"1.0.0", "1.1.0", false},
		{"x", "1.0.0", false}, {"1.2", "1.0.0", false}, {"v2.0.0", "1.9.9", true}} {
		if newer(c.a, c.b) != c.want {
			t.Error(c)
		}
	}
}

func TestUnsignedIsRefused(t *testing.T) {
	if (manifest{Version: "9.9.9", SHA256: "00", Signature: ""}).valid() {
		t.Fatal("accepted")
	}
}

// Before a release: its signature must fit the public key inside the exe.
func TestSignedRelease(t *testing.T) {
	p := os.Getenv("UPDATE_JSON")
	if p == "" {
		t.Skip("only for a release")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := os.ReadFile("VERSION")
	var m manifest
	json.Unmarshal(b, &m)
	if !m.valid() || m.Version != strings.TrimSpace(string(v)) {
		t.Fatal("SIGNING_KEY does not belong to the public key in update.go")
	}
}
