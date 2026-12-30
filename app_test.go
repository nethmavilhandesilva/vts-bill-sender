package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"math/big"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

var file, pass = os.Getenv("VTS_DB"), os.Getenv("VTS_PASS")

// Every value of every table must equal what the independent mdbtools reader exports.
func TestReaderMatchesMdbtools(t *testing.T) {
	needDB(t)
	f, _ := openShared(file)
	st, _ := f.Stat()
	db, err := openAccess(f, st.Size(), pass)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openAccess(f, st.Size(), "wrong"); err != errPassword {
		t.Fatal("wrong password accepted", err)
	}
	cells, nt := 0, 0
	for name := range db.tables {
		if strings.HasPrefix(name, "f_") || name == "paste errors" || strings.HasPrefix(name, "msys") || strings.HasPrefix(name, "~") {
			continue
		}
		out, err := exec.Command("mdb-export", "-D", "%Y-%m-%d", "-T", "%Y-%m-%d %H:%M:%S", os.Getenv("VTS_PLAIN"), name).Output()
		if err != nil {
			t.Log("skip", name)
			continue
		}
		want, err := csv.NewReader(strings.NewReader(string(out))).ReadAll()
		if err != nil {
			t.Log("csv", name, err)
			continue
		}
		got, err := db.table(name)
		if err != nil {
			t.Fatal(name, err)
		}
		if len(got) != len(want)-1 {
			t.Errorf("%s rows %d want %d", name, len(got), len(want)-1)
			continue
		}
		nt++
		for i, r := range got {
			for j, col := range want[0] {
				w := want[i+1][j]
				var g string
				ok := false
				switch v := r[col].(type) {
				case string:
					g = v
					ok = strings.TrimSpace(v) == strings.TrimSpace(w)
				case float64:
					x, _ := strconv.ParseFloat(w, 64)
					g = fmt.Sprint(v)
					ok = math.Abs(x-v) <= 1e-6*math.Max(1, math.Abs(v))
				case time.Time:
					g = v.Format("2006-01-02")
					ok = strings.HasPrefix(w, g)
				case nil:
					ok = w == ""
				case bool:
					ok = true
				}
				cells++
				if !ok {
					t.Fatalf("%s row %d %s: got %q want %q", name, i, col, g, w)
				}
			}
		}
	}
	t.Log("tables", nt, "cells", cells)
}

func needDB(t *testing.T) {
	if file == "" {
		t.Skip("needs a real VTS database in VTS_DB")
	}
}

// read gives invented bills, so that the tests run without a real database.
func read(t *testing.T) snapshot {
	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	var rows []row
	add := func(id int, sup, code, cust, no, printed, farm string) {
		r := row{"ID": float64(id), "SupplierCode": sup, "ItemCode": "WAA", "Customer": cust, "SalesCode": no, "QtyIssued": 38.5, "Price": 360.0,
			"Total": 13860.0, "Packs": 1.0, "PacksTotal": 50.0, "Labour": 50.0, "FarmPrice": 355.0, "FarmerTotal": 13667.5, "FarmPrint": "N",
			"OriginalBillEneredTime": code, "txntime": code, "OriginalCustBillPrintedTime": printed, "TxnDate": day}
		if no != "" {
			r["PrevTotal"], r["PackCost"], r["LabourTotal"], r["GrandTotal"] = 13860.0, 50.0, 50.0, 13960.0
		}
		if farm != "" {
			r["FarmPrint"], r["OriginalFarmBillPrintedTime"] = "Y", farm
		}
		rows = append(rows, r)
	}
	add(1, "F1", "060000261130", "C1", "101", "060010261130", "090000261130")
	add(2, "F1", "060100261130", "C2", "102", "060110261130", "090000261130")
	add(3, "F2", "060200261130", "H1", "", "", "")
	add(4, "F2", "060300261130", "H2", "", "", "")
	add(5, "F2", "060400261130", "C3", "103", "060410261130", "")
	names := itemNames([]row{{"ItemCode": "WAA", "WebItemCode": "WAA"}}, "")
	return snapshot{Rows: saleRows(rows, names), Bills: groupBills(rows, names), SalesRow: len(rows)}
}

func TestBills(t *testing.T) {
	needDB(t)
	s, err := readBills(file, pass, "", true)
	if err != nil {
		t.Fatal(err)
	}
	ch, noname := 0, 0
	for _, b := range s.Bills {
		if b.Changed() {
			ch++
			t.Log("changed", b.No)
		}
		for _, l := range b.Lines {
			if l.Name == "" {
				noname++
			}
		}
	}
	if len(s.Bills) != 63 || noname != 0 {
		t.Fatal(len(s.Bills), noname)
	}
	t.Log("changed", ch, smsText(s.Bills[len(s.Bills)-1], defaults()))
}

func fakeSMTP(t *testing.T) (int, chan string) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"127.0.0.1"}, NotAfter: time.Now().Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
	testTLS = &tls.Config{InsecureSkipVerify: true, ServerName: "127.0.0.1"}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	ch := make(chan string, 50)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				rd := bufio.NewReader(c)
				say := func(s string) { fmt.Fprint(c, s+"\r\n") }
				say("220 x")
				for {
					l, err := rd.ReadString('\n')
					if err != nil {
						return
					}
					switch u := strings.ToUpper(l); {
					case strings.HasPrefix(u, "EHLO"):
						say("250-x\r\n250-STARTTLS\r\n250 AUTH PLAIN")
					case strings.HasPrefix(u, "STARTTLS"):
						say("220 go")
						c = tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}})
						rd = bufio.NewReader(c)
					case strings.HasPrefix(u, "AUTH"):
						say("235 ok")
					case strings.HasPrefix(u, "DATA"):
						say("354 go")
						var b strings.Builder
						for {
							l, _ := rd.ReadString('\n')
							if l == ".\r\n" {
								break
							}
							b.WriteString(l)
						}
						ch <- b.String()
						say("250 ok")
					case strings.HasPrefix(u, "QUIT"):
						say("221 bye")
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, ch
}

func drain(a *App) {
	for a.sendOne() {
	}
}

func TestFlow(t *testing.T) {
	port, mails := fakeSMTP(t)
	var sms []string
	fail := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if fail {
			w.Write([]byte(`{"status":"error","message":"Insufficient balance"}`))
			return
		}
		sms = append(sms, string(b))
		w.Write([]byte(`{"status":"success","message":"ok"}`))
	}))
	defer srv.Close()
	smsURL = srv.URL
	dir := t.TempDir()
	a, _ := newApp(dir)
	p, _ := protect("x")
	a.cfg.MailHost, a.cfg.MailPort, a.cfg.MailUser, a.cfg.MailPass = "127.0.0.1", port, "shop@example.com", p
	a.cfg.SMSTo, a.cfg.SMSKey, a.cfg.SMSSender = "077 1234567,", p, "Shop"
	a.cfg.SMSTo = "0771234567"
	a.cfg.EmailTo = "a@example.com, b@example.com"
	s := read(t)
	last := s.Bills[len(s.Bills)-1]
	clock := last.Stamp().Add(time.Minute)
	a.now = func() time.Time { return clock }
	tick := func(s snapshot) { a.mu.Lock(); a.handle(s); a.mu.Unlock(); clock = clock.Add(3 * time.Second) }
	with := func(b ...Bill) snapshot {
		return snapshot{Bills: append(append([]Bill{}, s.Bills...), b...), SalesRow: 90}
	}

	tick(s)
	tick(s)
	if len(a.st.Jobs) != 0 {
		t.Fatal("old bills were queued")
	}
	n := last
	n.No, n.Customer, n.Printed, n.Reprinted = "1648", "NEW", clock.Format("150405060102"), ""
	n.Lines, n.Goods, n.Bags, n.Wages, n.Grand = []Line{{"WAA", "වම්බටු", 20, 100, 2000, 1}}, 2000, 50, 50, 2100
	half := n
	half.Grand = 0 // VTS has not written the total yet
	tick(with(half))
	tick(with(half))
	tick(with(half))
	if len(a.st.Jobs) != 0 {
		t.Fatal("half written bill was queued")
	}
	tick(with(n))
	tick(with(n))
	tick(with(n))
	if len(a.st.Jobs) != 1 || len(a.st.Jobs[0].Tasks) != 3 {
		t.Fatal("jobs", len(a.st.Jobs))
	}
	drain(a)
	if len(mails) != 2 || a.st.Jobs[0].Tasks[2].Error != "Text.lk: Insufficient balance" {
		t.Fatal(len(mails), a.st.Jobs[0].Tasks[2])
	}
	fail = false
	clock = clock.Add(time.Minute)
	drain(a)
	drain(a)
	if len(sms) != 1 || len(mails) != 2 || !strings.Contains(sms[0], "94771234567") {
		t.Fatal("sms", sms)
	}
	// restart: nothing may be sent twice
	b, err := newApp(dir)
	if err != nil {
		t.Fatal(err)
	}
	b.cfg, b.now = a.cfg, a.now
	a = b
	tick(with(n))
	tick(with(n))
	if len(a.st.Jobs) != 1 {
		t.Fatal("sent again after restart")
	}
	// printed again
	re := n
	re.Reprinted = clock.Format("150405060102")
	tick(with(re))
	tick(with(re))
	if len(a.st.Jobs) != 2 {
		t.Fatal("reprint")
	}
	// day end while the program was closed: old ones are skipped
	old := n
	old.Customer, old.Printed = "OLD", clock.Add(-72*time.Hour).Format("150405060102")
	tick(with(re, old))
	tick(with(re, old))
	if len(a.st.Jobs) != 2 {
		t.Fatal("old bill sent")
	}
	m, err := mail.ReadMessage(strings.NewReader(<-mails))
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	_, pr, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	mr := multipart.NewReader(m.Body, pr["boundary"])
	parts := 0
	for {
		q, err := mr.NextPart()
		if err != nil {
			break
		}
		x, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, q))
		if err != nil || !strings.Contains(string(x), "වම්බටු WAA") || !strings.Contains(string(x), "2,100.00") {
			t.Fatal("mail body", err)
		}
		parts++
	}
	if parts != 2 {
		t.Fatal(parts)
	}
	t.Log(sub, sms[0])
}
