package main

import (
	_ "embed"
	"fmt"
	"html"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed names.tsv
var namesTSV string

type Line struct {
	Code, Name           string
	Weight, Price, Total float64
	Packs                float64
}

type Bill struct {
	No, Customer              string
	Date                      time.Time
	Printed, Reprinted        string // VTS stamps, HHMMSSYYMMDD
	Lines                     []Line
	Goods, Bags, Wages, Grand float64
	Held                      bool   `json:",omitempty"` // not printed yet
	Entered                   string `json:",omitempty"` // latest entry stamp of a held bill
}

// Key identifies one printing of one bill. It does not use the bill number, because VTS starts numbers again.
func (b Bill) Key() string { return b.Customer + "|" + b.Printed + "|" + b.Reprinted }

// Stamp is the time of the latest printing.
func (b Bill) Stamp() time.Time {
	if b.Held {
		t, _ := stamp(b.Entered)
		return t
	}
	if t, ok := stamp(b.Reprinted); ok {
		return t
	}
	t, _ := stamp(b.Printed)
	return t
}

func (b Bill) itemTotal() (t float64) {
	for _, l := range b.Lines {
		t += l.Total
	}
	return
}

// Changed: the item lines no longer add up to the total that VTS printed.
func (b Bill) Changed() bool {
	return math.Abs(b.itemTotal()-b.Goods) > 0.05 || math.Abs(b.Goods+b.Bags+b.Wages-b.Grand) > 0.05
}

func stamp(s string) (time.Time, bool) {
	t, err := time.ParseInLocation("150405060102", strings.TrimSpace(s), time.Local)
	return t, err == nil
}

func builtinNames() map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(namesTSV, "\n") {
		if a, b, ok := strings.Cut(strings.TrimRight(l, "\r"), "\t"); ok {
			m[a] = b
		}
	}
	return m
}

type snapshot struct {
	Bills    []Bill // printed customer bills, oldest printing first
	SalesRow int
	Rows     []Sale // every line in Sales (today's work), by ID
	Adjust   []Adjustment
	Logs     []LogRow // "farmer's bill given" lines of loginfo
}

// readBills reads the printed customer bills. The file is open only while this runs.
func readBills(path, password, extraNames string, history bool) (snapshot, error) {
	var s snapshot
	f, err := openShared(path)
	if err != nil {
		if os.IsNotExist(err) {
			return s, fmt.Errorf("the file %s was not found", path)
		}
		return s, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return s, err
	}
	db, err := openAccess(f, st.Size(), password)
	if err != nil {
		return s, err
	}
	sales, err := db.table("Sales")
	if err != nil {
		return s, err
	}
	s.SalesRow = len(sales)
	if history {
		if h, err := db.table("SalesHistory"); err == nil {
			sales = append(h, sales...)
		}
	}
	items, err := db.table("Items")
	if err != nil {
		return s, err
	}
	names := itemNames(items, extraNames)
	s.Rows = saleRows(sales[len(sales)-s.SalesRow:], names)
	s.Bills = groupBills(sales, names)
	// Older databases may lack these two tables; the customer bills must still work
	if t, err := db.table("SalesAdjustments"); err == nil {
		s.Adjust = adjustments(t, names)
	}
	if t, err := db.table("loginfo"); err == nil {
		s.Logs = supplierLogs(t)
	}
	return s, nil
}

func itemNames(items []row, extra string) map[string]string {
	names := builtinNames()
	// VTS and the new system use different codes for some items; Items.WebItemCode links them.
	byCode := map[string]string{}
	for _, it := range items {
		code, web := it.str("ItemCode"), it.str("WebItemCode")
		if web == "" {
			web = code
		}
		if n := names[web]; n != "" {
			byCode[code] = n
		}
	}
	for _, l := range strings.Split(extra, "\n") {
		if a, b, ok := strings.Cut(l, "="); ok && strings.TrimSpace(b) != "" {
			byCode[strings.ToUpper(strings.TrimSpace(a))] = strings.TrimSpace(b)
		}
	}
	return byCode
}

func groupBills(sales []row, byCode map[string]string) []Bill {
	sort.SliceStable(sales, func(i, j int) bool { return sales[i].num("ID") < sales[j].num("ID") })
	type gkey struct{ no, cust, date string }
	idx := map[gkey]*Bill{}
	var order []*Bill
	for _, r := range sales {
		no := r.str("SalesCode")
		if no == "" {
			continue
		}
		k := gkey{no, r.str("Customer"), r.date("TxnDate").Format("20060102")}
		b := idx[k]
		if b == nil {
			b = &Bill{No: no, Customer: k.cust, Date: r.date("TxnDate")}
			idx[k] = b
			order = append(order, b)
		}
		later := func(old, v string) string {
			tn, ok := stamp(v)
			if !ok {
				return old
			}
			if to, ok := stamp(old); ok && !tn.After(to) {
				return old
			}
			return v
		}
		b.Printed = later(b.Printed, r.str("OriginalCustBillPrintedTime"))
		b.Reprinted = later(b.Reprinted, r.str("AdjustCustBillPrintedTime"))
		code := r.str("ItemCode")
		name := byCode[strings.ToUpper(code)]
		b.Lines = append(b.Lines, Line{Code: code, Name: name, Weight: r.num("QtyIssued"),
			Price: r.num("Price"), Total: r.num("Total"), Packs: r.num("Packs")})
		b.Goods, b.Bags, b.Wages, b.Grand = r.num("PrevTotal"), r.num("PackCost"), r.num("LabourTotal"), r.num("GrandTotal")
	}
	var out []Bill
	for _, b := range order {
		if _, ok := stamp(b.Printed); ok {
			out = append(out, *b)
		} else if _, ok := stamp(b.Reprinted); ok {
			out = append(out, *b)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Stamp().Before(out[j].Stamp()) })
	return out
}

func money(v float64) string {
	s := strconv.FormatFloat(math.Abs(v), 'f', 2, 64)
	i := len(s) - 3
	for p := i - 3; p > 0; p -= 3 {
		s = s[:p] + "," + s[p:]
	}
	if v < 0 {
		s = "-" + s
	}
	return s
}

func short(v float64) string { return strconv.FormatFloat(math.Round(v*1000)/1000, 'f', -1, 64) }

func (l Line) label() string {
	if l.Name == "" {
		return l.Code
	}
	return l.Name + " " + l.Code
}

type sumLine struct {
	name, code    string
	weight, packs float64
}

func (b Bill) summary() []sumLine {
	var out []sumLine
	at := map[string]int{}
	for _, l := range b.Lines {
		i, ok := at[l.Code]
		if !ok {
			i = len(out)
			at[l.Code] = i
			n := l.Name
			if n == "" {
				n = l.Code
			}
			out = append(out, sumLine{name: n, code: l.Code})
		}
		out[i].weight += l.Weight
		out[i].packs += l.Packs
	}
	return out
}

// billHTML is the shop's A4 bill, written with tables and inline styles so that Gmail keeps the layout.
func billHTML(b Bill, c Config) string {
	e := html.EscapeString
	const font = "font-family:Arial,'Nirmala UI','Iskoola Pota','Noto Sans Sinhala',sans-serif;color:#000;font-weight:bold;"
	var w strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&w, f, a...) }
	t := b.Stamp()
	p(`<table role="presentation" cellpadding="0" cellspacing="0" border="0" width="100%%" style="max-width:560px;margin:0 auto;background:#fff;%s"><tr><td style="border-top:3px solid #000;padding:8px 6px;background:#fff;">`, font)
	p(`<div style="text-align:center;font-size:34px;line-height:1.3;">%s</div>`, e(c.ShopName))
	p(`<table role="presentation" cellpadding="0" cellspacing="0" border="0" width="100%%" style="%s"><tr>`, font)
	p(`<td style="border:2px solid #000;padding:4px 8px;font-size:28px;text-align:center;white-space:nowrap;">%s</td><td width="12"></td>`, e(c.Stall))
	p(`<td width="70%%" style="border:2px solid #000;padding:4px 8px;text-align:center;"><span style="font-size:16px;">ගණුම්කරු:</span> <span style="font-size:28px;">%s</span></td></tr></table>`, e(strings.ToUpper(b.Customer)))
	p(`<div style="text-align:center;font-size:17px;line-height:1.4;padding-top:4px;">%s</div>`, e(c.Address))
	p(`<div style="text-align:center;font-size:19px;line-height:1.4;">දුරකථන: %s</div>`, e(c.Phone))
	if b.Held {
		p(`<div style="text-align:center;font-size:16px;line-height:1.7;border:2px dashed #000;margin:4px 0;">මුද්‍රණය කර නැත (UNPRINTED)</div>`)
	} else if b.Reprinted != "" {
		p(`<div style="text-align:center;font-size:14px;line-height:1.6;">*** නැවත මුද්‍රණය (REPRINT) ***</div>`)
	}
	p(`<table role="presentation" cellpadding="0" cellspacing="0" border="0" width="100%%" style="%sfont-size:14px;"><tr>`, font)
	p(`<td style="padding:5px 0;">%s</td><td align="center">අංකය: %s</td><td align="center">දිනය: %s</td><td align="right">%s</td></tr></table>`,
		e(strings.ToUpper(b.Customer)), e(b.No), b.Date.Format("2006-01-02"), t.Format("15.04"))

	type col struct{ width, align string }
	cols := []col{{"6%", "center"}, {"30%", "left"}, {"17%", "right"}, {"16%", "right"}, {"9%", "center"}, {"22%", "right"}}
	tr := func(tag, bg string, cells ...string) {
		p(`<tr>`)
		for i, v := range cells {
			p(`<%s width="%s" align="%s" style="border:1px solid #000;padding:4px 5px;background:%s;font-weight:bold;">%s</%s>`, tag, cols[i].width, cols[i].align, bg, v, tag)
		}
		p(`</tr>`)
	}
	p(`<table cellpadding="0" cellspacing="0" border="0" width="100%%" style="border-collapse:collapse;%sfont-size:14px;">`, font)
	tr("th", "#eeeeee", "#", "අයිතමය", "බර(kg)", "මිල", "මලු", "එකතුව")
	var tw, tp float64
	for i, l := range b.Lines {
		tw += l.Weight
		tp += l.Packs
		tr("td", "#ffffff", strconv.Itoa(i+1), e(l.label()), money(l.Weight), money(l.Price), short(l.Packs), money(l.Total))
	}
	tr("td", "#eeeeee", "", "එකතුව", money(tw), "", short(tp), money(b.itemTotal()))
	p(`</table>`)

	p(`<table role="presentation" cellpadding="0" cellspacing="0" border="0" width="100%%" style="border-collapse:collapse;%s">`, font)
	tot := func(label string, v float64, style string) {
		p(`<tr><td style="padding:4px 5px;%s">%s</td><td align="right" style="padding:4px 5px;white-space:nowrap;%s">රු. %s</td></tr>`, style, label, style, money(v))
	}
	tot("භාණ්ඩ එකතුව:", b.Goods, "font-size:15px;")
	tot("මලු වියදම:", b.Bags, "font-size:15px;")
	tot("කුලිය:", b.Wages, "font-size:15px;")
	tot("මුළු ගෙවිය යුතු මුදල:", b.Grand, "font-size:19px;border-top:2px solid #000;border-bottom:2px solid #000;")
	p(`</table>`)
	if b.Changed() {
		p(`<div style="border:1px solid #000;margin:8px 0;padding:6px;font-size:13px;">Items were changed in VTS after this bill was printed. The total above is the one VTS stored for the bill, so the item lines do not add up to it.</div>`)
	}
	p(`<div style="padding:7px 5px;font-size:13px;line-height:1.6;border-bottom:1px solid #000;">`)
	for _, s := range b.summary() {
		p(`<span style="display:inline-block;margin-right:8px;">(%s %s/%s)</span> `, e(s.name), short(s.weight), short(s.packs))
	}
	p(`</div><div style="text-align:center;font-size:13px;padding-top:6px;">*** ස්තුතියි! නැවත පැමිණෙන්න ***</div></td></tr></table>`)
	return w.String()
}

func billPage(b Bill, c Config) string {
	return `<!DOCTYPE html><html><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light only"><title>Bill ` +
		html.EscapeString(b.No+" "+b.Customer) + `</title></head><body style="margin:0;padding:8px;background:#ffffff;">` + billHTML(b, c) + `</body></html>`
}

func smsText(b Bill, c Config) string {
	var w strings.Builder
	fmt.Fprintf(&w, "Bill %s - %s", b.No, b.Customer)
	if b.Reprinted != "" {
		w.WriteString(" (REPRINT)")
	}
	fmt.Fprintf(&w, "\n%s\n", b.Stamp().Format("2006-01-02 03:04 PM"))
	for _, s := range b.summary() {
		if c.SMSCodesOnly || s.name == s.code {
			fmt.Fprintf(&w, "%s=%s/%s\n", s.code, short(s.weight), short(s.packs))
		} else {
			fmt.Fprintf(&w, "%s(%s)=%s/%s\n", s.name, s.code, short(s.weight), short(s.packs))
		}
	}
	fmt.Fprintf(&w, "Bags: %s\nLabour: %s\nTotal: Rs. %s", money(b.Bags), money(b.Wages), money(b.Grand))
	return w.String()
}
