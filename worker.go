package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

type Config struct {
	DBPath, DBPass           string
	EmailTo                  string
	MailHost                 string
	MailPort                 int
	MailUser, MailPass       string
	SMSTo, SMSKey, SMSSender string
	SMSCodesOnly, Reprints   bool
	ShopName, Stall, Phone   string
	Address, Names           string
	SendHeld, SendReport     bool
	SendSupplier, SendAdjust bool
	AutoUpdate               bool
}

func (c Config) secret(s string) string { v, _ := unprotect(s); return v }

func defaults() Config {
	return Config{DBPath: `D:\vts\dbf\art.accdb`, AutoUpdate: true,
		MailHost: "smtp.gmail.com", MailPort: 587, Reprints: true,
		SendHeld: true, SendReport: true, SendSupplier: true, SendAdjust: true,
		ShopName: "ශාන්ත ට්‍රේඩර්ස්", Stall: "B-2-3", Phone: "0662284697", Address: "දඹුල්ල විශේෂ ආර්ථික මධ්‍යස්ථානය"}
}

// Task is one email or one SMS that must go out.
type Task struct {
	Kind, To string // email or sms
	Done     bool
	Stopped  bool // needs a person: press "Try again"
	Tries    int
	Next     time.Time
	Error    string
	DoneAt   time.Time
}

type Job struct {
	Key   string
	Bill  Bill
	Kind  string `json:",omitempty"` // empty for a printed customer bill
	Title string `json:",omitempty"`
	Page  string `json:",omitempty"` // the email, kept until it is sent
	Added time.Time
	Tasks []*Task
}

type State struct {
	Baseline string               // database path for which the already printed bills were marked
	Seen     map[string]time.Time // printings already handled
	Jobs     []*Job
	Events   string            // database path for which older holds, supplier prints and adjustments were marked
	Held     map[string]string // unprinted customer bill -> contents last sent
	Farm     map[string]string // printed supplier line (row ID) -> supplier
	FarmHeld map[string]string // supplier -> unprinted contents last sent
}

type App struct {
	mu      sync.Mutex
	dir     string
	cfg     Config
	st      State
	latest  []Bill
	dbErr   string
	dbAt    time.Time
	rows    int
	started bool
	wait    map[string]*settling
	wake    chan struct{}
	now     func() time.Time
	snap    snapshot
	old     map[int]Sale // the lines as they were at the previous reading
	quiet   map[string]*quietly
	srv     *http.Server
	pollMu  sync.Mutex // held while the database is read
	sendMu  sync.Mutex // held while something is sent
	updMu   sync.Mutex
}

type settling struct {
	first time.Time
	sig   string
	same  int
}

func newApp(dir string) (*App, error) {
	a := &App{dir: dir, cfg: defaults(), wait: map[string]*settling{}, quiet: map[string]*quietly{}, wake: make(chan struct{}, 1), now: time.Now, rows: -1}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := load(filepath.Join(dir, "settings.json"), &a.cfg); err != nil {
		return nil, err
	}
	if err := load(filepath.Join(dir, "state.json"), &a.st); err != nil {
		return nil, err
	}
	if a.st.Seen == nil {
		a.st.Seen = map[string]time.Time{}
	}
	return a, nil
}

func load(p string, v any) error {
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", p, err)
	}
	return nil
}

func save(p string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p+".new", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(p+".new", p)
}

func (a *App) saveState() error { return save(filepath.Join(a.dir, "state.json"), a.st) }

func (a *App) log(f string, v ...any) {
	p := filepath.Join(a.dir, "log.txt")
	if s, err := os.Stat(p); err == nil && s.Size() > 2<<20 {
		os.Rename(p, p+".old")
	}
	if w, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		fmt.Fprintf(w, "%s  %s\r\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(f, v...))
		w.Close()
	}
}

const (
	pollEvery  = 3 * time.Second
	catchUp    = 48 * time.Hour   // bills printed while the program was closed
	mismatchOK = 60 * time.Second // how long to wait for VTS to finish writing a bill
)

func (a *App) poll() {
	a.pollMu.Lock()
	defer a.pollMu.Unlock()
	a.mu.Lock()
	c, history := a.cfg, !a.started
	rows := a.rows
	a.mu.Unlock()
	if c.DBPass == "" {
		a.setErr("Type the database password below and press Save.")
		return
	}
	s, err := readBills(c.DBPath, c.secret(c.DBPass), c.Names, history)
	if err == nil && rows >= 0 && s.SalesRow < rows { // day end moved the bills to SalesHistory
		s, err = readBills(c.DBPath, c.secret(c.DBPass), c.Names, true)
	}
	if err != nil {
		a.setErr(err.Error())
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.DBPath != c.DBPath {
		return
	}
	a.handle(s)
	a.events(s)
}

func (a *App) setErr(e string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dbErr != e {
		a.log("Database: %s", e)
	}
	a.dbErr = e
}

// handle is called with the lock held.
func (a *App) handle(s snapshot) {
	now := a.now()
	if a.dbErr != "" || !a.started {
		a.log("Database is being read (%d printed bills)", len(s.Bills))
	}
	a.dbErr, a.dbAt, a.rows, a.started, a.latest = "", now, s.SalesRow, true, s.Bills
	a.snap = s
	if a.st.Baseline != a.cfg.DBPath { // first start: bills printed before today's installation are not sent
		for _, b := range s.Bills {
			a.st.Seen[b.Key()] = now
		}
		a.st.Baseline = a.cfg.DBPath
		a.log("First start: %d bills that were already printed will not be sent", len(s.Bills))
		a.store()
		return
	}
	changed := false
	present := map[string]bool{}
	for _, b := range s.Bills {
		k := b.Key()
		present[k] = true
		if _, ok := a.st.Seen[k]; ok {
			continue
		}
		if b.Reprinted != "" && !a.cfg.Reprints {
			// still send it if the first printing was missed
			first := b
			first.Reprinted = ""
			if _, ok := a.st.Seen[first.Key()]; ok {
				a.st.Seen[k], changed = now, true
				continue
			}
		}
		if now.Sub(b.Stamp()) > catchUp {
			a.log("Bill %s (%s) was printed more than 2 days ago and is not sent", b.No, b.Customer)
			a.st.Seen[k], changed = now, true
			continue
		}
		sig, _ := json.Marshal(b)
		w := a.wait[k]
		if w == nil {
			w = &settling{first: now}
			a.wait[k] = w
		}
		if w.sig == string(sig) {
			w.same++
		} else {
			w.sig, w.same = string(sig), 0
		}
		// Send only a bill that was read twice the same way and adds up
		if w.same < 1 || (b.Changed() && now.Sub(w.first) < mismatchOK) {
			continue
		}
		delete(a.wait, k)
		a.st.Seen[k], changed = now, true
		a.queue(b)
	}
	for k := range a.wait {
		if !present[k] {
			delete(a.wait, k)
		}
	}
	for k, t := range a.st.Seen { // keep the list short; bills this old are never sent anyway
		if !present[k] && now.Sub(t) > 60*24*time.Hour {
			delete(a.st.Seen, k)
			changed = true
		}
	}
	if changed {
		a.store()
	}
}

func (a *App) store() {
	if err := a.saveState(); err != nil {
		a.log("Could not save: %v", err)
	}
}

func (a *App) queue(b Bill) *Job {
	j := &Job{Key: fmt.Sprintf("%s#%d", b.Key(), a.now().UnixNano()), Bill: b, Added: a.now()}
	for _, t := range splitList(a.cfg.EmailTo) {
		j.Tasks = append(j.Tasks, &Task{Kind: "email", To: t})
	}
	for _, t := range splitList(a.cfg.SMSTo) {
		if n, ok := phone(t); ok {
			j.Tasks = append(j.Tasks, &Task{Kind: "sms", To: n})
		}
	}
	a.st.Jobs = append(a.st.Jobs, j)
	if len(a.st.Jobs) > 500 {
		a.st.Jobs = a.st.Jobs[len(a.st.Jobs)-500:]
	}
	a.log("Bill %s (%s) Rs. %s queued", b.No, b.Customer, money(b.Grand))
	a.kick()
	return j
}

func (a *App) kick() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *App) sendOne() bool {
	a.sendMu.Lock()
	defer a.sendMu.Unlock()
	a.mu.Lock()
	var job *Job
	var task *Task
	for _, j := range a.st.Jobs {
		for _, t := range j.Tasks {
			if !t.Done && !t.Stopped && !t.Next.After(a.now()) {
				job, task = j, t
				break
			}
		}
		if task != nil {
			break
		}
	}
	if task == nil {
		a.mu.Unlock()
		return false
	}
	c, b, kind, to, page, title := a.cfg, job.Bill, task.Kind, task.To, job.Page, job.Title
	a.mu.Unlock()

	var err error
	if page != "" {
		err = sendMail(c, []string{to}, title, page, safe(title)+".html")
	} else if kind == "email" {
		sub := fmt.Sprintf("Bill %s - %s - Rs. %s", b.No, b.Customer, money(b.Grand))
		if b.Reprinted != "" {
			sub += " (Reprint)"
		}
		err = sendMail(c, []string{to}, sub, billPage(b, c), "bill-"+safe(b.No+"-"+b.Customer)+".html")
	} else {
		err = sendSMS(c, to, smsText(b, c))
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	task.Tries++
	name := "Bill " + b.No
	if title != "" {
		name = title
	}
	if err == nil {
		task.Done, task.Error, task.DoneAt = true, "", a.now()
		a.log("%s: %s to %s sent", name, kind, to)
		if job.finished() {
			job.Page = ""
		}
	} else {
		task.Error = err.Error()
		wait := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute}
		task.Next = a.now().Add(wait[min(task.Tries-1, len(wait)-1)])
		task.Stopped = errors.Is(err, errUnsure) || a.now().Sub(job.Added) > 48*time.Hour
		a.log("%s: %s to %s failed: %v", name, kind, to, err)
	}
	a.store()
	return true
}

func (a *App) retry() {
	a.mu.Lock()
	for _, j := range a.st.Jobs {
		for _, t := range j.Tasks {
			if !t.Done {
				t.Stopped, t.Next = false, time.Time{}
			}
		}
	}
	a.store()
	a.mu.Unlock()
	a.kick()
}

func safe(s string) string {
	b := []byte(s)
	for i, c := range b {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-') {
			b[i] = '_'
		}
	}
	return string(b)
}

func (a *App) run() {
	go func() {
		for {
			a.guard(a.poll)
			time.Sleep(pollEvery)
		}
	}()
	go func() {
		for {
			more := false
			a.guard(func() { more = a.sendOne() })
			if !more {
				select {
				case <-a.wake:
				case <-time.After(5 * time.Second):
				}
			}
		}
	}()
}

func (a *App) guard(f func()) {
	defer func() {
		if e := recover(); e != nil {
			a.log("Unexpected error: %v", e)
			time.Sleep(time.Second)
		}
	}()
	f()
}

func (a *App) recentBills(n int) []Bill {
	b := append([]Bill{}, a.latest...)
	sort.SliceStable(b, func(i, j int) bool { return b[i].Stamp().After(b[j].Stamp()) })
	return b[:min(n, len(b))]
}
