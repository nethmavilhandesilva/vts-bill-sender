package main

import (
	"strings"
	"testing"
	"time"
)

const st12 = "150405060102"

func TestEvents(t *testing.T) {
	s := read(t)
	a, _ := newApp(t.TempDir())
	clk := time.Date(2026, 11, 30, 22, 0, 0, 0, time.Local)
	a.now = func() time.Time { return clk }
	seenJobs := 0
	run := func(sec int) []string {
		for i := 0; i < sec; i += 3 {
			c := s
			c.Rows = append([]Sale{}, s.Rows...)
			a.mu.Lock()
			a.handle(c)
			a.events(c)
			a.mu.Unlock()
			clk = clk.Add(3 * time.Second)
		}
		var out []string
		for _, j := range a.st.Jobs[seenJobs:] {
			out = append(out, j.Title)
		}
		seenJobs = len(a.st.Jobs)
		return out
	}
	want := func(name string, got []string, w ...string) {
		t.Helper()
		if len(got) != len(w) {
			t.Fatalf("%s: got %q", name, got)
		}
		for i := range w {
			if !strings.HasPrefix(got[i], w[i]) {
				t.Fatalf("%s: got %q want %q", name, got, w)
			}
		}
		t.Log(name, got)
	}
	add := func(id int, sup, cust string) {
		n := clk.Format(st12)
		s.Rows = append(s.Rows, Sale{ID: id, Supplier: sup, Customer: cust, Code: "WAA", Name: "වම්බටු", Weight: 20, Price: 100, Total: 2000, Packs: 1,
			BagCost: 50, Wage: 50, FarmPrice: 97, FarmTotal: 1940, Entered: n, Saved: n, Date: clk})
	}
	at := func(id int) *Sale {
		for i := range s.Rows {
			if s.Rows[i].ID == id {
				return &s.Rows[i]
			}
		}
		return nil
	}
	want("first start", run(600))
	add(1000001, "NEWS", "AAA")
	want("being typed", run(120))
	at(1000001).BillNo = "1648"
	want("normal print is no hold", run(600))
	add(1000002, "NEWS", "BBB")
	run(60)
	add(1000003, "NEWS", "CCC")
	want("held when next customer starts", run(30), "UNPRINTED bill - BBB - Rs. 2,100.00", "Unprinted customer bills report - 4 bills")
	want("held after idle", run(400), "UNPRINTED bill - CCC", "Unprinted customer bills report - 4 bills")
	at(1000002).Price, at(1000002).Total = 110, 2200
	want("held changed", run(60), "UNPRINTED bill - BBB - Rs. 2,300.00 (changed)", "Unprinted")
	want("quiet", run(900))
	at(1000002).BillNo = "1649"
	want("held then printed", run(30))
	at(1000002).BillNo = ""
	want("back to unprinted", run(60), "UNPRINTED bill - BBB - Rs. 2,300.00", "Unprinted")

	// supplier bill printed: stamp, then the log line 2 seconds later
	stampNow := clk.Format(st12)
	for i := range s.Rows {
		if s.Rows[i].Supplier == "NEWS" {
			s.Rows[i].FarmYes, s.Rows[i].Farm = true, stampNow
		}
	}
	s.Logs = append(s.Logs, LogRow{"L|new1", "NEWS", clk.Add(2 * time.Second).Format(st12)})
	want("supplier print", run(60), "Supplier bill - NEWS - Rs. 5,970")
	s.Logs = append(s.Logs, LogRow{"L|new2", "NEWS", clk.Format(st12)})
	want("supplier reprint, log only", run(60), "Supplier bill - NEWS - Rs. 5,970")
	s.Logs = append(s.Logs, LogRow{"L|new3", "NEWS", clk.Format(st12)})
	run(6)
	for i := range s.Rows {
		if s.Rows[i].Supplier == "NEWS" {
			s.Rows[i].FarmAgain = clk.Format(st12)
		}
	}
	want("supplier reprint, log and stamp once", run(60), "Supplier bill - NEWS - Rs. 5,970")
	for i := range s.Rows {
		if s.Rows[i].Supplier == "NEWS" {
			s.Rows[i].FarmYes, s.Rows[i].Farm, s.Rows[i].FarmAgain = false, "", ""
		}
	}
	want("supplier back to unprinted", run(60), "UNPRINTED supplier bill - NEWS")
	want("supplier quiet", run(900))
	add(1000004, "F1", "BBB")
	at(1000004).BillNo = "1650"
	want("line added after supplier print", run(400), "UNPRINTED supplier bill - F1")

	// adjustments
	d := *at(1)
	d.Saved = clk.Format(st12)
	for i := range s.Rows {
		if s.Rows[i].ID == 1 {
			s.Rows = append(s.Rows[:i:i], s.Rows[i+1:]...)
			break
		}
	}
	s.Adjust = append(s.Adjust, Adjustment{Key: "A|5", Stamp: d.Saved, Sale: d})
	want("line removed", run(30), "Sales adjustment - Bill 101 - C1")
	if p := a.st.Jobs[len(a.st.Jobs)-1].Page; !strings.Contains(p, "Line removed") {
		t.Fatal(p)
	}
	r := at(2)
	r.Price, r.Total, r.Changed = 300, 11550, clk.Format(st12)
	want("line changed", run(30), "Sales adjustment - Bill 102 - C2")
	if p := a.st.Jobs[len(a.st.Jobs)-1].Page; !strings.Contains(p, "13,860.00") || !strings.Contains(p, "11,550.00") {
		t.Fatal("before and after missing")
	}
	b, err := newApp(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	b.now, b.cfg = a.now, a.cfg
	a = b
	want("restart", run(900))
	s.Rows, s.Adjust, s.Logs = nil, nil, nil
	want("day end", run(300))
}
