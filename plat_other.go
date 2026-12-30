//go:build !windows

package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
)

// Used only to test on other systems; the real program is the Windows build.
func openShared(p string) (*os.File, error) { return os.Open(p) }
func protect(s string) (string, error)      { return base64.StdEncoding.EncodeToString([]byte(s)), nil }
func unprotect(s string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(s)
	return string(b), err
}
func dataDir() string {
	if d := os.Getenv("VTS_DATA"); d != "" {
		return d
	}
	return filepath.Join(os.TempDir(), "VTSBillSender")
}
func openBrowser(string)      {}
func message(string)          {}
func autostart() bool         { return false }
func setAutostart(bool) error { return nil }
