package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed page.html
var pageHTML []byte

type view struct {
	Config    map[string]any
	DBError   string
	DBAt      string
	Autostart bool
	Version   string
	Bills     []map[string]any
	Jobs      []map[string]any
}

func (a *App) routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(pageHTML)
	})
	m.HandleFunc("GET /id", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("vts-bill-sender " + version)) })
	m.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(health{version, a.healthy()})
	})
	m.HandleFunc("POST /api/update", func(w http.ResponseWriter, r *http.Request) {
		s, err := a.checkUpdate(true)
		e := ""
		if err != nil {
			e = err.Error()
		}
		json.NewEncoder(w).Encode(map[string]string{"error": e, "message": s})
	})
	m.HandleFunc("GET /api/view", a.apiView)
	m.HandleFunc("GET /preview", a.apiPreview)
	m.HandleFunc("GET /sms", func(w http.ResponseWriter, r *http.Request) {
		if b, c, ok := a.find(r.FormValue("key")); ok {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte(smsText(b, c)))
			return
		}
		http.NotFound(w, r)
	})
	m.HandleFunc("POST /api/save", a.apiSave)
	m.HandleFunc("POST /api/send", a.apiSend)
	m.HandleFunc("POST /api/retry", func(w http.ResponseWriter, r *http.Request) { a.retry(); reply(w, nil) })
	m.HandleFunc("POST /api/test", a.apiTest)
	m.HandleFunc("POST /api/report", func(w http.ResponseWriter, r *http.Request) { reply(w, a.reportNow()) })
	m.HandleFunc("POST /api/stop", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("forever") == "1" {
			if err := setAutostart(false); err != nil {
				reply(w, fmt.Errorf("starting with Windows could not be turned off, so the program was not stopped: %w", err))
				return
			}
			a.log("Starting with Windows turned off")
		}
		a.log("Program stopped from its page")
		reply(w, nil)
		go func() { time.Sleep(400 * time.Millisecond); os.Exit(0) }()
	})
	// Only this program's own page on this PC may use it, not other websites open in the browser.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != addr || (r.Method != "GET" && r.Header.Get("X-VTS") != "1") {
			http.Error(w, "not allowed", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Cache-Control", "no-store")
		m.ServeHTTP(w, r)
	})
}

func reply(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "application/json")
	e := ""
	if err != nil {
		e = err.Error()
	}
	json.NewEncoder(w).Encode(map[string]string{"error": e})
}

func (a *App) apiView(w http.ResponseWriter, r *http.Request) {
	auto := autostart()
	a.mu.Lock()
	defer a.mu.Unlock()
	c := a.cfg
	v := view{Version: version, DBError: a.dbErr, Autostart: auto, Config: map[string]any{
		"DBPath": c.DBPath, "HasDBPass": c.DBPass != "", "EmailTo": c.EmailTo, "MailHost": c.MailHost, "MailPort": c.MailPort,
		"MailUser": c.MailUser, "HasMailPass": c.MailPass != "", "SMSTo": c.SMSTo, "HasSMSKey": c.SMSKey != "", "SMSSender": c.SMSSender,
		"SMSCodesOnly": c.SMSCodesOnly, "Reprints": c.Reprints, "ShopName": c.ShopName, "Stall": c.Stall, "Phone": c.Phone,
		"Address": c.Address, "Names": c.Names, "SendHeld": c.SendHeld, "SendReport": c.SendReport, "SendSupplier": c.SendSupplier, "SendAdjust": c.SendAdjust, "AutoUpdate": c.AutoUpdate}}
	if !a.dbAt.IsZero() {
		v.DBAt = a.dbAt.Format("15:04:05")
	}
	for _, b := range a.recentBills(200) {
		v.Bills = append(v.Bills, map[string]any{"Key": b.Key(), "No": b.No, "Customer": b.Customer,
			"Printed": b.Stamp().Format("2006-01-02 15:04"), "Total": money(b.Grand), "Reprint": b.Reprinted != ""})
	}
	for i := len(a.st.Jobs) - 1; i >= 0 && len(v.Jobs) < 100; i-- {
		j := a.st.Jobs[i]
		if j.Title != "" {
			v.Jobs = append(v.Jobs, map[string]any{"Title": j.Title, "Added": j.Added.Format("2006-01-02 15:04"), "Tasks": j.Tasks})
			continue
		}
		v.Jobs = append(v.Jobs, map[string]any{"No": j.Bill.No, "Customer": j.Bill.Customer, "Total": money(j.Bill.Grand),
			"Added": j.Added.Format("2006-01-02 15:04"), "Reprint": j.Bill.Reprinted != "", "Tasks": j.Tasks})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (a *App) find(key string) (Bill, Config, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, b := range a.latest {
		if b.Key() == key {
			return b, a.cfg, true
		}
	}
	return Bill{}, a.cfg, false
}

func (a *App) apiPreview(w http.ResponseWriter, r *http.Request) {
	b, c, ok := a.find(r.FormValue("key"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(billPage(b, c)))
}

func (a *App) apiSend(w http.ResponseWriter, r *http.Request) {
	b, _, ok := a.find(r.FormValue("key"))
	if !ok {
		reply(w, fmt.Errorf("that bill is no longer in the database"))
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.queue(b).Tasks) == 0 {
		a.st.Jobs = a.st.Jobs[:len(a.st.Jobs)-1]
		reply(w, fmt.Errorf("no email address or mobile number is filled in"))
		return
	}
	a.store()
	reply(w, nil)
}

func (a *App) apiSave(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Config
		Autostart bool
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		reply(w, err)
		return
	}
	c := in.Config
	c.DBPath = strings.Trim(strings.TrimSpace(c.DBPath), `"`)
	c.MailUser, c.SMSSender = strings.TrimSpace(c.MailUser), strings.TrimSpace(c.SMSSender)
	for _, e := range append(splitList(c.EmailTo), c.MailUser) {
		if p, err := mail.ParseAddress(e); e != "" && (err != nil || p.Address != e) {
			reply(w, fmt.Errorf("%q is not a correct email address", e))
			return
		}
	}
	// commas or new lines separate numbers; spaces and dashes inside a number are fine
	var nums []string
	for _, n := range strings.FieldsFunc(c.SMSTo, func(r rune) bool { return strings.ContainsRune(",;\r\n", r) }) {
		if strings.TrimSpace(n) == "" {
			continue
		}
		p, ok := phone(n)
		if !ok {
			reply(w, fmt.Errorf("%q is not a correct mobile number", strings.TrimSpace(n)))
			return
		}
		nums = append(nums, p)
	}
	c.SMSTo = strings.Join(nums, ", ")
	if c.MailPort == 0 {
		c.MailPort = 587
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// An empty password box means: keep the saved one
	for _, s := range []struct {
		new *string
		old string
	}{{&c.DBPass, a.cfg.DBPass}, {&c.MailPass, a.cfg.MailPass}, {&c.SMSKey, a.cfg.SMSKey}} {
		if *s.new == "" {
			*s.new = s.old
			continue
		}
		p, err := protect(*s.new)
		if err != nil {
			reply(w, err)
			return
		}
		*s.new = p
	}
	if c.DBPath != a.cfg.DBPath {
		a.started, a.rows, a.latest, a.snap, a.old = false, -1, nil, snapshot{}, nil
	}
	if err := save(filepath.Join(a.dir, "settings.json"), c); err != nil {
		reply(w, err)
		return
	}
	a.cfg = c
	a.log("Settings saved")
	if in.Autostart != autostart() {
		if err := setAutostart(in.Autostart); err != nil {
			reply(w, fmt.Errorf("saved, but starting with Windows could not be changed: %w", err))
			return
		}
	}
	reply(w, nil)
}

func (a *App) apiTest(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	c := a.cfg
	a.mu.Unlock()
	if r.FormValue("kind") == "email" {
		to := splitList(c.EmailTo)
		if len(to) == 0 {
			reply(w, fmt.Errorf("no email address is filled in"))
			return
		}
		reply(w, sendMail(c, to, "VTS Bill Sender test", "<p>This is a test email from VTS Bill Sender. Printed bills will arrive at this address.</p>", ""))
		return
	}
	to := splitList(c.SMSTo)
	if len(to) == 0 {
		reply(w, fmt.Errorf("no mobile number is filled in"))
		return
	}
	for _, t := range to {
		if err := sendSMS(c, t, "VTS Bill Sender test. Printed bills will arrive at this number."); err != nil {
			reply(w, fmt.Errorf("%s: %w", t, err))
			return
		}
	}
	reply(w, nil)
}
