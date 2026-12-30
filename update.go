package main

// Automatic updates from GitHub releases.
//
// A release holds VTSBillSender.exe and update.json. An update is installed only when update.json is
// signed with the private key that belongs to publicKey, and the exe has the signed checksum.

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// These are variables so that the update test can be built with its own key and address.
var (
	releases  = "https://github.com/nethmavilhandesilva/vts-bill-sender/releases"
	publicKey = "p3vc6dLRUFhqqptg8tcxmibhS/dWwLg3pZ9iESOhNQ4="
)

const (
	updateEvery = time.Hour
	startLimit  = 90 * time.Second // the new version must work within this time
	tryAgain    = 24 * time.Hour   // after a version that did not work
	maxExe      = 100 << 20
)

type manifest struct{ Version, SHA256, Signature string }

func signedText(version, sum string) []byte {
	return []byte("vts-bill-sender\n" + version + "\n" + sum)
}

func (m manifest) valid() bool {
	k, err := base64.StdEncoding.DecodeString(publicKey)
	s, err2 := base64.StdEncoding.DecodeString(m.Signature)
	return err == nil && err2 == nil && len(k) == ed25519.PublicKeySize && ed25519.Verify(k, signedText(m.Version, m.SHA256), s)
}

func numbers(v string) (n [3]int, ok bool) {
	p := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if len(p) != 3 {
		return n, false
	}
	for i := range p {
		x, err := strconv.Atoi(p[i])
		if err != nil || x < 0 {
			return n, false
		}
		n[i] = x
	}
	return n, true
}

// newer tells whether version a comes after version b. A b that is not a number is always older.
func newer(a, b string) bool {
	x, ok := numbers(a)
	if !ok {
		return false
	}
	y, ok := numbers(b)
	if !ok {
		return true
	}
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func fetch(url string, max int64, limit time.Duration) ([]byte, error) {
	cl := http.Client{Timeout: limit}
	r, err := cl.Get(url)
	if err != nil {
		return nil, errors.New("GitHub could not be reached")
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub answered %s", r.Status)
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	if err == nil && int64(len(b)) > max {
		err = errors.New("the file is too large")
	}
	return b, err
}

func (a *App) updates() {
	time.Sleep(time.Minute + time.Duration(rand.Int63n(int64(2*time.Minute))))
	for {
		a.mu.Lock()
		on := a.cfg.AutoUpdate
		a.mu.Unlock()
		if on {
			a.guard(func() { a.checkUpdate(false) })
		}
		time.Sleep(updateEvery + time.Duration(rand.Int63n(int64(5*time.Minute))))
	}
}

func (a *App) badFile() string { return filepath.Join(a.dir, "bad-update.json") }

// checkUpdate installs a newer version if there is one. It returns a sentence for the page.
func (a *App) checkUpdate(asked bool) (string, error) {
	if !a.updMu.TryLock() {
		return "An update is already being checked.", nil
	}
	defer a.updMu.Unlock()
	b, err := fetch(releases+"/latest/download/update.json", 1<<16, 30*time.Second)
	if err != nil {
		return "", err
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil || !m.valid() {
		a.log("Update refused: its signature is not correct")
		return "", errors.New("the update was refused, because its signature is not correct")
	}
	if !newer(m.Version, version) {
		return "This is the newest version (" + version + ").", nil
	}
	bad := map[string]time.Time{}
	load(a.badFile(), &bad)
	if t, ok := bad[m.Version]; ok && !asked && a.now().Sub(t) < tryAgain {
		return "", nil
	}
	exe, err := fetch(releases+"/download/v"+m.Version+"/VTSBillSender.exe", maxExe, 15*time.Minute)
	if err != nil {
		return "", err
	}
	if s := sha256.Sum256(exe); hex.EncodeToString(s[:]) != m.SHA256 {
		a.log("Update refused: the downloaded file is not the signed one")
		return "", errors.New("the update was refused, because the downloaded file is damaged")
	}
	next := filepath.Join(a.dir, "download.exe")
	if err := os.WriteFile(next, exe, 0o700); err != nil {
		return "", err
	}
	a.log("Updating from %s to %s", version, m.Version)
	go a.replace(next, m.Version)
	return "Version " + m.Version + " is being installed. This page comes back in a few seconds.", nil
}

// replace starts the new version and goes back to this one if it does not work.
func (a *App) replace(next, v string) {
	time.Sleep(500 * time.Millisecond) // let the page get its answer
	cur, old := installedPath(), filepath.Join(a.dir, "previous.exe")
	// Nothing may be read or sent from here on, so that no bill goes out twice
	a.pollMu.Lock()
	a.sendMu.Lock()
	giveUp := func(err error) {
		a.log("The update could not be installed: %v", err)
		a.sendMu.Unlock()
		a.pollMu.Unlock()
	}
	worked := a.healthy()
	os.Remove(old)
	if err := os.Rename(cur, old); err != nil {
		giveUp(err)
		return
	}
	if err := os.Rename(next, cur); err != nil {
		os.Rename(old, cur)
		giveUp(err)
		return
	}
	a.srv.Close()
	cmd := exec.Command(cur, "--background", "--updated")
	ended := make(chan struct{})
	if err := cmd.Start(); err != nil {
		close(ended)
	} else {
		go func() { cmd.Wait(); close(ended) }()
	}
	for end := time.Now().Add(startLimit); time.Now().Before(end); {
		select {
		case <-ended:
			end = time.Time{}
			continue
		case <-time.After(time.Second):
		}
		var h health
		if b, err := fetch("http://"+addr+"/health", 1000, 3*time.Second); err == nil && json.Unmarshal(b, &h) == nil &&
			h.Version == v && (h.Database || !worked) {
			os.Exit(0)
		}
	}
	// It did not work: put this version back
	if cmd.Process != nil {
		cmd.Process.Kill()
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
		}
	}
	a.log("Version %s did not work on this PC. Going back to %s", v, version)
	bad := map[string]time.Time{}
	load(a.badFile(), &bad)
	bad[v] = time.Now()
	save(a.badFile(), bad)
	for i := 0; i < 20; i++ {
		os.Remove(cur)
		if err := os.Rename(old, cur); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	os.WriteFile(versionFile(), []byte(version), 0o600)
	if err := exec.Command(cur, "--background", "--updated").Start(); err != nil {
		a.log("The previous version could not be started: %v", err)
	}
	os.Exit(1)
}

type health struct {
	Version  string
	Database bool
}

func (a *App) healthy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.started && a.dbErr == ""
}
