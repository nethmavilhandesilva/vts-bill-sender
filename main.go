package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const addr = "127.0.0.1:48716"

// version is set by the build (see .github/workflows/release.yml).
var version = "0.0.0"

func installedPath() string { return filepath.Join(dataDir(), "VTSBillSender.exe") }
func versionFile() string   { return filepath.Join(dataDir(), "version.txt") }

// running tells which version is running on this PC. Versions before 1.1.0 do not say their number.
func running() (v string, ok bool) {
	cl := http.Client{Timeout: 3 * time.Second}
	r, err := cl.Get("http://" + addr + "/id")
	if err != nil {
		return "", false
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 200))
	name, v, _ := strings.Cut(string(b), " ")
	return v, name == "vts-bill-sender"
}

func stopRunning() bool {
	req, _ := http.NewRequest("POST", "http://"+addr+"/api/stop", nil)
	req.Header.Set("X-VTS", "1")
	cl := http.Client{Timeout: 5 * time.Second}
	if r, err := cl.Do(req); err == nil {
		r.Body.Close()
	}
	for i := 0; i < 40; i++ {
		time.Sleep(500 * time.Millisecond)
		if _, ok := running(); !ok {
			return true
		}
	}
	return false
}

func main() {
	url := "http://" + addr + "/"
	background, updated := false, false
	for _, a := range os.Args[1:] {
		background = background || a == "--background"
		updated = updated || a == "--updated"
	}
	if !updated {
		if v, ok := running(); ok {
			if !newer(version, v) || !stopRunning() {
				if !background {
					openBrowser(url)
				}
				return
			}
		}
	}
	// The program always runs from its own folder, so that it can update itself there.
	self, err := os.Executable()
	if err == nil && !strings.EqualFold(self, installedPath()) {
		if err := install(self); err == nil {
			if err = exec.Command(installedPath(), os.Args[1:]...).Start(); err == nil {
				return
			}
		}
	}

	var ln net.Listener
	for i := 0; i < 60; i++ {
		if ln, err = net.Listen("tcp", addr); err == nil || !updated {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		if !updated {
			message("VTS Bill Sender could not start: " + err.Error())
		}
		return
	}
	app, err := newApp(dataDir())
	if err != nil {
		if !updated {
			message(fmt.Sprintf("VTS Bill Sender could not read its settings.\n\n%v", err))
		}
		return
	}
	app.log("Program started, version %s", version)
	os.WriteFile(versionFile(), []byte(version), 0o600)
	if autostart() {
		if err := setAutostart(true); err != nil {
			app.log("Start with Windows: %v", err)
		}
	}
	app.srv = &http.Server{Handler: app.routes(), ReadHeaderTimeout: 10 * time.Second}
	app.run()
	go app.updates()
	if !background {
		openBrowser(url)
	}
	app.srv.Serve(ln)
	select {} // only an update closes the server; it ends the program itself
}

// install copies this exe to the program's folder, unless a newer one is already there.
func install(self string) error {
	if _, err := os.Stat(installedPath()); err == nil {
		b, _ := os.ReadFile(versionFile())
		if v := strings.TrimSpace(string(b)); v != "" && !newer(version, v) {
			return nil
		}
	}
	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		return err
	}
	var err error
	for i := 0; i < 20; i++ { // an older version may still be closing
		if err = copyFile(self, installedPath()); err == nil {
			return os.WriteFile(versionFile(), []byte(version), 0o600)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return err
}

func copyFile(from, to string) error {
	r, err := os.Open(from)
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.Create(to + ".new")
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	if e := w.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(to+".new", to)
}
