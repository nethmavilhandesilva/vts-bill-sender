package main

// Everything besides printed customer bills: held bills, supplier bills and sales adjustments.

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"sort"
	"strings"
	"time"
)

type Sale struct {
	ID                                     int
	Supplier, Customer, Code, Name, BillNo string
	Weight, Price, Total, Packs            float64
	BagCost, Wage                          float64
	FarmPrice, FarmTotal                   float64
	Entered, Saved, Changed                string // stamps
	FarmYes                                bool
	Farm, FarmAgain                        string // supplier bill printed / printed again
	Date                                   time.Time
}

type Adjustment struct {
	Key, Stamp string
	Sale
	RowTotal float64
}

type LogRow struct{ Key, Supplier, Stamp string }

// loginfo.workdone for "farmer's bill given", in the old Sinhala font of VTS
const supplierGiven = "ïªå—Æïªà ”È ó¾à¾å"

const (
	holdSettle   = 15 * time.Second // after someone starts on another customer
	holdIdle     = 5 * time.Minute  // or when nothing was typed for so long
	printSettle  = 12 * time.Second // VTS writes its log line and its stamp a few seconds apart
	adjustSettle = 9 * time.Second
	samePrint    = 30 * time.Second
	goneSettle   = 5 * time.Second // missing in more than one reading
)

func saleRows(rows []row, names map[string]string) []Sale {
	var out []Sale
	for _, r := range rows {
		code := r.str("ItemCode")
		out = append(out, Sale{ID: int(r.num("ID")), Supplier: r.str("SupplierCode"), Customer: r.str("Customer"), Code: code,
			Name: names[strings.ToUpper(code)], BillNo: r.str("SalesCode"), Weight: r.num("QtyIssued"), Price: r.num("Price"),
			Total: r.num("Total"), Packs: r.num("Packs"), BagCost: r.num("PacksTotal"), Wage: r.num("Labour"),
			FarmPrice: r.num("FarmPrice"), FarmTotal: r.num("FarmerTotal"), Entered: r.str("OriginalBillEneredTime"),
			Saved: r.str("txntime"), Changed: r.str("CustomerBillChanged"), FarmYes: strings.EqualFold(r.str("FarmPrint"), "Y"),
			Farm: r.str("OriginalFarmBillPrintedTime"), FarmAgain: r.str("AdjustFarmBillPrintedTime"), Date: r.date("TxnDate")})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func adjustments(rows []row, names map[string]string) []Adjustment {
	var out []Adjustment
	for _, r := range rows {
		s := saleRows([]row{r}, names)[0]
		s.Date = r.date("txndate")
		out = append(out, Adjustment{Key: fmt.Sprintf("A|%d|%s|%s|%s", s.ID, s.Saved, s.BillNo, s.Customer), Stamp: s.Saved,
			Sale: s, RowTotal: r.num("grandtotal")})
	}
	return out
}

func supplierLogs(rows []row) []LogRow {
	var out []LogRow
	for _, r := range rows {
		if s := r.str("SupplierCode"); s != "" && r.str("workdone") == supplierGiven {
			out = append(out, LogRow{fmt.Sprintf("L|%d|%s", int(r.num("ID")), r.str("txntime")), s, r.str("txntime")})
		}
	}
	return out
}

func (s Sale) farmPrinted() bool { _, ok := stamp(s.Farm); return s.FarmYes && ok }
func (s Sale) label() string     { return Line{Code: s.Code, Name: s.Name}.label() }

// ---- held customer bills

type heldBill struct {
	Bill
	lastID int
	left   bool // someone has already started on another customer
}

func (h heldBill) sig() string { b, _ := json.Marshal(h.Lines); return string(b) }

func heldBills(rows []Sale) []heldBill {
	idx := map[string]int{}
	var out []heldBill
	for _, r := range rows {
		if r.BillNo != "" {
			continue
		}
		i, ok := idx[r.Customer]
		if !ok {
			i = len(out)
			idx[r.Customer] = i
			out = append(out, heldBill{Bill: Bill{Customer: r.Customer, Date: r.Date, Held: true}})
		}
		h := &out[i]
		h.lastID = r.ID
		h.Lines = append(h.Lines, Line{r.Code, r.Name, r.Weight, r.Price, r.Total, r.Packs})
		h.Goods += r.Total
		h.Bags += r.BagCost
		h.Wages += r.Wage
		h.Grand = h.Goods + h.Bags + h.Wages
		for _, v := range []string{r.Entered, r.Saved} {
			t, ok := stamp(v)
			if old, had := stamp(h.Entered); ok && (!had || t.After(old)) {
				h.Entered = v
			}
		}
	}
	for i := range out {
		for _, r := range rows {
			if r.ID > out[i].lastID && r.Customer != out[i].Customer {
				out[i].left = true
				break
			}
		}
	}
	return out
}

// ---- supplier bills

type farmBill struct {
	Supplier, First, Again string
	Rows                   []Sale
	Unprinted              bool
}

func (f farmBill) sig() string {
	var p []string
	for _, r := range f.Rows {
		p = append(p, fmt.Sprintf("%d:%s:%g:%g:%g", r.ID, r.Code, r.Weight, r.FarmPrice, r.Packs))
	}
	return strings.Join(p, ",")
}

func (f farmBill) totals() (packs, goods, bags float64) {
	for _, r := range f.Rows {
		packs += r.Packs
		goods += r.FarmTotal
		bags += r.BagCost
	}
	return
}

// farmBills returns the printed supplier bills and, by supplier, the lines that are not on one.
func farmBills(rows []Sale) (printed []farmBill, open map[string]*farmBill) {
	idx := map[string]int{}
	open = map[string]*farmBill{}
	for _, r := range rows {
		if r.Supplier == "" {
			continue
		}
		if !r.farmPrinted() {
			if open[r.Supplier] == nil {
				open[r.Supplier] = &farmBill{Supplier: r.Supplier, Unprinted: true}
			}
			open[r.Supplier].Rows = append(open[r.Supplier].Rows, r)
			continue
		}
		k := r.Supplier + "|" + r.Farm
		i, ok := idx[k]
		if !ok {
			i = len(printed)
			idx[k] = i
			printed = append(printed, farmBill{Supplier: r.Supplier, First: r.Farm})
		}
		f := &printed[i]
		f.Rows = append(f.Rows, r)
		if t, ok := stamp(r.FarmAgain); ok {
			if old, had := stamp(f.Again); !had || t.After(old) {
				f.Again = r.FarmAgain
			}
		}
	}
	return
}

// ---- finding what is new

type quietly struct {
	sig    string
	since  time.Time
	before *Sale
}

// steady tells for how long this thing has looked the same.
func (a *App) steady(key, sig string) time.Duration {
	q := a.quiet[key]
	if q == nil || q.sig != sig {
		var before *Sale
		if q != nil {
			before = q.before
		}
		a.quiet[key] = &quietly{sig: sig, since: a.now(), before: before}
		return 0
	}
	return a.now().Sub(q.since)
}

func (a *App) fresh(st string) bool {
	t, ok := stamp(st)
	return ok && a.now().Sub(t) <= catchUp
}

// events is called with the lock held, after handle.
func (a *App) events(s snapshot) {
	now := a.now()
	first := a.st.Events != a.cfg.DBPath
	if first || a.st.Held == nil {
		a.st.Held, a.st.Farm, a.st.FarmHeld = map[string]string{}, map[string]string{}, map[string]string{}
	}
	changed := first
	mark := func(k string) { a.st.Seen[k] = now; changed = true }
	seen := func(k string) bool { _, ok := a.st.Seen[k]; return ok }
	used := map[string]bool{}
	steady := func(k, sig string) time.Duration { used[k] = true; return a.steady(k, sig) }

	// 1. held customer bills
	held := heldBills(s.Rows)
	here := map[string]bool{}
	newHold := false
	for _, h := range held {
		here[h.Customer] = true
		sig := h.sig()
		if first {
			a.st.Held[h.Customer] = sig
			continue
		}
		if a.st.Held[h.Customer] == sig {
			continue
		}
		d := steady("H|"+h.Customer, sig)
		if !(h.left && d >= holdSettle) && d < holdIdle {
			continue
		}
		_, again := a.st.Held[h.Customer]
		a.st.Held[h.Customer] = sig
		changed = true
		if !a.fresh(h.Entered) {
			continue
		}
		newHold = true
		if a.cfg.SendHeld {
			t := fmt.Sprintf("UNPRINTED bill - %s - Rs. %s", h.Customer, money(h.Grand))
			if again {
				t += " (changed)"
			}
			a.mail("held", t, billPage(h.Bill, a.cfg))
		}
	}
	for c := range a.st.Held { // printed or removed: if it comes back it is a new hold
		if !here[c] && steady("HX|"+c, "") >= goneSettle {
			delete(a.st.Held, c)
			changed = true
		}
	}
	if newHold && a.cfg.SendReport {
		a.mail("report", reportTitle(held), reportPage(held, nil, now, a.cfg))
	}

	// 2. supplier bills
	printed, open := farmBills(s.Rows)
	covered := func(l LogRow) bool {
		t, _ := stamp(l.Stamp)
		for _, f := range printed {
			for _, v := range []string{f.First, f.Again} {
				if u, ok := stamp(v); ok && f.Supplier == l.Supplier && t.Sub(u).Abs() <= samePrint {
					return true
				}
			}
		}
		return false
	}
	sendFarm := func(f farmBill, again bool, at string) {
		if !a.cfg.SendSupplier || !a.fresh(at) || (again && !a.cfg.Reprints) {
			return
		}
		_, g, b := f.totals()
		t := fmt.Sprintf("Supplier bill - %s - Rs. %s", f.Supplier, money(g+b))
		if again {
			t += " (Reprint)"
		}
		a.mail("supplier", t, farmPage(f, again, at, a.cfg))
	}
	for _, f := range printed {
		k1 := "S|" + f.Supplier + "|" + f.First
		k2 := k1 + "|" + f.Again
		if first {
			mark(k1)
			mark(k2)
			continue
		}
		isNew, isAgain := !seen(k1), f.Again != "" && !seen(k2)
		if (isNew || isAgain) && steady(k1, f.sig()+f.Again) >= printSettle {
			mark(k1)
			mark(k2)
			at := f.First
			if isAgain {
				at = f.Again
			}
			sendFarm(f, isAgain, at)
		}
	}
	for _, l := range s.Logs { // printed again without a new stamp
		if seen(l.Key) {
			continue
		}
		if first {
			mark(l.Key)
			continue
		}
		if steady(l.Key, "") < printSettle {
			continue
		}
		mark(l.Key)
		if covered(l) {
			continue
		}
		for i := len(printed) - 1; i >= 0; i-- {
			if printed[i].Supplier == l.Supplier {
				sendFarm(printed[i], true, l.Stamp)
				break
			}
		}
	}

	// 3. supplier bill back to unprinted: a printed line lost its print mark, or lines were added after printing
	was := map[string]bool{} // suppliers that have or had a printed bill
	for _, c := range a.st.Farm {
		was[c] = true
	}
	for _, f := range printed {
		was[f.Supplier] = true
	}
	for c, f := range open {
		sig := f.sig()
		if first {
			a.st.FarmHeld[c] = sig
			continue
		}
		if !was[c] || a.st.FarmHeld[c] == sig {
			continue
		}
		back, last := false, ""
		for _, r := range f.Rows {
			if _, ok := a.st.Farm[fmt.Sprint(r.ID)]; ok {
				back = true
			}
			last = r.Entered
		}
		d := steady("F|"+c, sig)
		if d < holdSettle || (!back && d < holdIdle) {
			continue
		}
		a.st.FarmHeld[c] = sig
		changed = true
		if a.cfg.SendSupplier && (back || a.fresh(last)) {
			_, g, b := f.totals()
			a.mail("supplier-unprinted", fmt.Sprintf("UNPRINTED supplier bill - %s - Rs. %s", c, money(g+b)), farmPage(*f, false, "", a.cfg))
		}
	}
	for c := range a.st.FarmHeld {
		if open[c] == nil && steady("FX|"+c, "") >= goneSettle {
			delete(a.st.FarmHeld, c)
			changed = true
		}
	}
	rowHere := map[string]*Sale{}
	for i := range s.Rows {
		r := &s.Rows[i]
		id := fmt.Sprint(r.ID)
		rowHere[id] = r
		if _, ok := a.st.Farm[id]; r.farmPrinted() && !ok {
			a.st.Farm[id] = r.Supplier
			changed = true
		}
	}
	for id, c := range a.st.Farm {
		r := rowHere[id]
		if r == nil || (!r.farmPrinted() && open[c] != nil && a.st.FarmHeld[c] == open[c].sig()) {
			delete(a.st.Farm, id)
			changed = true
		}
	}

	// 4. sales adjustments and changed lines of printed bills
	type group struct {
		no, cust string
		items    []adjItem
		keys     []string
		ready    bool
	}
	groups := map[string]*group{}
	var order []string
	put := func(no, cust, key string, it adjItem) {
		g := groups[no+"|"+cust]
		if g == nil {
			g = &group{no: no, cust: cust, ready: true}
			groups[no+"|"+cust] = g
			order = append(order, no+"|"+cust)
		}
		g.items = append(g.items, it)
		g.keys = append(g.keys, key)
		if steady(key, "") < adjustSettle {
			g.ready = false
		}
	}
	for _, d := range s.Adjust {
		if first || seen(d.Key) {
			if !seen(d.Key) {
				mark(d.Key)
			}
			continue
		}
		if !a.fresh(d.Stamp) {
			mark(d.Key)
			continue
		}
		it := adjItem{Old: &d.Sale, Stamp: d.Stamp, Listed: true}
		for i := range s.Rows { // is the same line still in the bill?
			r := &s.Rows[i]
			if r.Entered == d.Entered && r.Entered != "" && r.Customer == d.Customer && r.BillNo == d.BillNo {
				it.New = r
			}
		}
		put(d.BillNo, d.Customer, d.Key, it)
	}
	for i := range s.Rows {
		r := &s.Rows[i]
		if _, ok := stamp(r.Changed); !ok || r.BillNo == "" {
			continue
		}
		k := fmt.Sprintf("C|%d|%s", r.ID, r.Changed)
		if first || seen(k) {
			if !seen(k) {
				mark(k)
			}
			continue
		}
		if !a.fresh(r.Changed) {
			mark(k)
			continue
		}
		it := adjItem{New: r, Stamp: r.Changed}
		if a.quiet[k] == nil { // first sight: remember the line as it was before
			a.steady(k, "")
			if o, ok := a.old[r.ID]; ok {
				a.quiet[k].before = &o
			}
		}
		it.Old = a.quiet[k].before
		put(r.BillNo, r.Customer, k, it)
	}
	for _, k := range order {
		g := groups[k]
		if !g.ready {
			continue
		}
		for _, key := range g.keys {
			mark(key)
		}
		if !a.cfg.SendAdjust {
			continue
		}
		var now []Sale
		for _, r := range s.Rows {
			if r.BillNo == g.no && r.Customer == g.cust {
				now = append(now, r)
			}
		}
		a.mail("adjustment", fmt.Sprintf("Sales adjustment - Bill %s - %s", g.no, g.cust), adjustPage(g.no, g.cust, g.items, now, a.cfg))
	}

	a.old = map[int]Sale{}
	for _, r := range s.Rows {
		a.old[r.ID] = r
	}
	for k := range a.quiet {
		if !used[k] {
			delete(a.quiet, k)
		}
	}
	if first {
		a.st.Events = a.cfg.DBPath
		a.log("Held bills, supplier bills and adjustments that already exist will not be sent")
	}
	if changed {
		a.store()
	}
}

func (a *App) mail(kind, title, page string) *Job {
	j := &Job{Key: fmt.Sprintf("%s#%d", kind, a.now().UnixNano()), Kind: kind, Title: title, Page: page, Added: a.now()}
	for _, t := range splitList(a.cfg.EmailTo) {
		j.Tasks = append(j.Tasks, &Task{Kind: "email", To: t})
	}
	a.st.Jobs = append(a.st.Jobs, j)
	if len(a.st.Jobs) > 500 {
		a.st.Jobs = a.st.Jobs[len(a.st.Jobs)-500:]
	}
	a.log("%s queued", title)
	a.kick()
	return j
}

func (j *Job) finished() bool {
	for _, t := range j.Tasks {
		if !t.Done {
			return false
		}
	}
	return true
}

func (a *App) reportNow() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dbErr != "" || !a.started {
		return fmt.Errorf("the VTS database is not open")
	}
	if len(splitList(a.cfg.EmailTo)) == 0 {
		return fmt.Errorf("no email address is filled in")
	}
	held := heldBills(a.snap.Rows)
	_, open := farmBills(a.snap.Rows)
	a.mail("report", reportTitle(held), reportPage(held, open, a.now(), a.cfg))
	a.store()
	return nil
}

// ---- the emails

const font = "font-family:Arial,'Nirmala UI','Iskoola Pota','Noto Sans Sinhala',sans-serif;color:#000;"

func wrap(title, body string) string {
	return `<!DOCTYPE html><html><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light only"><title>` +
		html.EscapeString(title) + `</title></head><body style="margin:0;padding:8px;background:#ffffff;"><div style="max-width:560px;margin:0 auto;font-size:14px;line-height:1.45;` + font + `">` + body + `</div></body></html>`
}

// grid makes a table; align has one letter for each column: l, c or r. The first row is the heading.
func grid(align string, rows [][]string, foot bool) string {
	var w strings.Builder
	fmt.Fprintf(&w, `<table cellpadding="0" cellspacing="0" border="0" width="100%%" style="border-collapse:collapse;font-size:13px;%s">`, font)
	for i, r := range rows {
		bg, weight := "#ffffff", "normal"
		if i == 0 || (foot && i == len(rows)-1) {
			bg, weight = "#eeeeee", "bold"
		}
		w.WriteString("<tr>")
		for j, v := range r {
			al := map[byte]string{'l': "left", 'c': "center", 'r': "right"}[align[j]]
			fmt.Fprintf(&w, `<td align="%s" style="border:1px solid #000;padding:4px 5px;background:%s;font-weight:%s;">%s</td>`, al, bg, weight, html.EscapeString(v))
		}
		w.WriteString("</tr>")
	}
	w.WriteString("</table>")
	return w.String()
}

func clock(s string) string {
	if t, ok := stamp(s); ok {
		return t.Format("2006-01-02 03:04 PM")
	}
	return "-"
}

func farmPage(f farmBill, again bool, at string, c Config) string {
	e := html.EscapeString
	var w strings.Builder
	p := func(s string, a ...any) { fmt.Fprintf(&w, s, a...) }
	date := ""
	if len(f.Rows) > 0 {
		date = f.Rows[0].Date.Format("2006-01-02")
	}
	p(`<table role="presentation" cellpadding="0" cellspacing="0" width="100%%" style="%s"><tr><td style="font-size:15px;">අයිතිය : <span style="border:2px solid #000;padding:2px 16px;font-size:22px;font-weight:bold;">%s</span></td><td align="right"><span style="border:2px solid #000;padding:2px 8px;font-size:20px;font-weight:bold;">%s</span></td></tr></table>`, font, e(strings.ToUpper(f.Supplier)), e(c.Stall))
	p(`<div style="font-size:28px;font-weight:bold;padding-top:8px;">%s</div>`, e(c.ShopName))
	p(`<table role="presentation" cellpadding="0" cellspacing="0" width="100%%" style="font-size:14px;%s"><tr><td>%s<br>දුර : %s</td><td align="right" valign="bottom">දිනය : %s</td></tr></table>`, font, e(c.Address), e(c.Phone), date)
	if f.Unprinted {
		p(`<div style="text-align:center;font-size:16px;font-weight:bold;border:2px dashed #000;margin:6px 0;padding:3px;">මුද්‍රණය කර නැත (UNPRINTED)</div>`)
	} else {
		re := ""
		if again {
			re = " (REPRINT)"
		}
		p(`<div style="font-size:13px;padding:4px 0;">Printed: %s%s</div>`, clock(at), re)
	}
	rows := [][]string{{"වර්ගය", "මලු", "බර", "මිල", "එකතුව"}}
	var weight float64
	for _, r := range f.Rows {
		weight += r.Weight
		rows = append(rows, []string{r.label(), short(r.Packs), money(r.Weight), money(r.FarmPrice), money(r.FarmTotal)})
	}
	packs, goods, bags := f.totals()
	rows = append(rows, []string{"", short(packs), money(weight), "", money(goods)})
	w.WriteString(grid("lcrrr", rows, true))
	p(`<table role="presentation" cellpadding="0" cellspacing="0" width="100%%" style="%s"><tr><td style="padding:6px 5px;">මලු</td><td align="right" style="padding:6px 5px;">%s</td></tr><tr><td style="padding:6px 5px;font-size:18px;font-weight:bold;border-top:1px solid #000;border-bottom:3px double #000;">එකතුව</td><td align="right" style="padding:6px 5px;font-size:18px;font-weight:bold;border-top:1px solid #000;border-bottom:3px double #000;">%s</td></tr></table>`, font, money(bags), money(goods+bags))
	return wrap("Supplier bill "+f.Supplier, w.String())
}

func reportTitle(held []heldBill) string {
	var t float64
	for _, h := range held {
		t += h.Grand
	}
	return fmt.Sprintf("Unprinted customer bills report - %d bills - Rs. %s", len(held), money(t))
}

func reportPage(held []heldBill, open map[string]*farmBill, now time.Time, c Config) string {
	var w strings.Builder
	head := func(s string) {
		fmt.Fprintf(&w, `<div style="font-size:18px;font-weight:bold;padding:12px 0 5px;">%s</div>`, s)
	}
	fmt.Fprintf(&w, `<div style="font-size:24px;font-weight:bold;">%s</div><div>%s</div>`, html.EscapeString(c.ShopName), now.Format("2006-01-02 03:04 PM"))
	head("මුද්‍රණය නොකළ ගණුම්කරු බිල් (Unprinted customer bills)")
	rows := [][]string{{"ගණුම්කරු", "අයිතම", "බර(kg)", "මලු", "මුළු මුදල"}}
	var tw, tp, tg float64
	for _, h := range held {
		var kg, packs float64
		for _, l := range h.Lines {
			kg += l.Weight
			packs += l.Packs
		}
		tw, tp, tg = tw+kg, tp+packs, tg+h.Grand
		rows = append(rows, []string{h.Customer, fmt.Sprint(len(h.Lines)), money(kg), short(packs), money(h.Grand)})
	}
	if len(held) == 0 {
		w.WriteString("There are no unprinted customer bills.")
	} else {
		rows = append(rows, []string{"එකතුව", "", money(tw), short(tp), money(tg)})
		w.WriteString(grid("lcrcr", rows, true))
		head("අයිතම (Items)")
		rows = [][]string{{"ගණුම්කරු", "අයිතමය", "බර(kg)", "මිල", "මලු", "එකතුව"}}
		for _, h := range held {
			for _, l := range h.Lines {
				rows = append(rows, []string{h.Customer, l.label(), money(l.Weight), money(l.Price), short(l.Packs), money(l.Total)})
			}
		}
		w.WriteString(grid("llrrcr", rows, false))
		w.WriteString(`<div style="font-size:12px;padding-top:5px;">මුළු මුදල = එකතුව + මලු වියදම + කුලිය</div>`)
	}
	if len(open) > 0 {
		head("මුද්‍රණය නොකළ ගොවි බිල් (Unprinted supplier bills)")
		var codes []string
		for k := range open {
			codes = append(codes, k)
		}
		sort.Strings(codes)
		rows = [][]string{{"අයිතිය", "අයිතම", "මලු", "එකතුව"}}
		for _, k := range codes {
			packs, g, b := open[k].totals()
			rows = append(rows, []string{k, fmt.Sprint(len(open[k].Rows)), short(packs), money(g + b)})
		}
		w.WriteString(grid("lccr", rows, false))
	}
	return wrap("Unprinted bills", w.String())
}

type adjItem struct {
	Old, New *Sale
	Stamp    string
	Listed   bool // from the SalesAdjustments table
}

func adjustPage(no, cust string, items []adjItem, now []Sale, c Config) string {
	var w strings.Builder
	fmt.Fprintf(&w, `<div style="font-size:24px;font-weight:bold;">%s</div><div style="font-size:18px;font-weight:bold;">Sales adjustment</div><div>අංකය: <b>%s</b> &nbsp; ගණුම්කරු: <b>%s</b></div>`,
		html.EscapeString(c.ShopName), html.EscapeString(no), html.EscapeString(cust))
	line := func(what string, s *Sale) []string {
		return []string{what, s.Supplier, s.label(), money(s.Weight), money(s.Price), short(s.Packs), money(s.Total)}
	}
	for _, it := range items {
		what := "Line changed"
		if it.Listed && it.New == nil {
			what = "Line removed from the bill"
		}
		fmt.Fprintf(&w, `<div style="padding:12px 0 4px;"><b>%s</b> - %s</div>`, what, clock(it.Stamp))
		rows := [][]string{{"", "අයිතිය", "අයිතමය", "බර(kg)", "මිල", "මලු", "එකතුව"}}
		if it.Old != nil {
			rows = append(rows, line("Before", it.Old))
		}
		if it.New != nil {
			rows = append(rows, line("Now", it.New))
		}
		w.WriteString(grid("lllrrcr", rows, false))
		if it.Old == nil {
			w.WriteString(`<div style="font-size:12px;">The earlier values are not known, because the program was closed at that time.</div>`)
		} else if it.New != nil && math.Abs(it.Old.Total-it.New.Total) < 0.005 && it.Old.label() == it.New.label() && it.Old.Packs == it.New.Packs && it.Old.Supplier == it.New.Supplier {
			w.WriteString(`<div style="font-size:12px;">VTS marked this line as changed, but these values are the same.</div>`)
		}
	}
	w.WriteString(`<div style="padding:14px 0 4px;"><b>The bill in VTS now</b></div>`)
	if len(now) == 0 {
		w.WriteString("No lines are left in this bill.")
	} else {
		rows := [][]string{{"අයිතිය", "අයිතමය", "බර(kg)", "මිල", "මලු", "එකතුව"}}
		var g, b, l, p float64
		for i := range now {
			rows = append(rows, line("", &now[i])[1:])
			g, b, l, p = g+now[i].Total, b+now[i].BagCost, l+now[i].Wage, p+now[i].Packs
		}
		rows = append(rows, []string{"", "එකතුව", "", "", short(p), money(g)})
		w.WriteString(grid("llrrcr", rows, true))
		fmt.Fprintf(&w, `<div style="padding-top:5px;">මලු වියදම: %s &nbsp; කුලිය: %s &nbsp; <b>මුළු මුදල: රු. %s</b></div>`, money(b), money(l), money(g+b+l))
	}
	return wrap("Sales adjustment "+no, w.String())
}
