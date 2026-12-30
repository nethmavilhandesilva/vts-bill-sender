package main

// Read-only reader for password protected Access 2007 (.accdb, RC4 CryptoAPI) files.
// It only ever opens the file for reading, with full sharing, for a few milliseconds.

import (
	"bytes"
	"crypto/rc4"
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode/utf16"
)

const pageSize = 4096

var errPassword = errors.New("the database password is not correct")
var le = binary.LittleEndian

type accessDB struct {
	r      io.ReaderAt
	pages  int64
	crypt  bool
	base   []byte
	dbKey  [4]byte
	klen   int
	cache  map[uint32][]byte
	tables map[string]uint32
}

type column struct {
	name           string
	typ            byte
	num            int
	varIdx, fixOff int
	size           int
	fixed          bool
}

type row map[string]any

func rc4x(key, in []byte) []byte {
	c, _ := rc4.NewCipher(key)
	out := make([]byte, len(in))
	c.XORKeyStream(out, in)
	return out
}

func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = le.AppendUint16(b, u)
	}
	return b
}

func openAccess(r io.ReaderAt, size int64, password string) (db *accessDB, err error) {
	defer func() {
		if e := recover(); e != nil {
			db, err = nil, fmt.Errorf("the database file could not be understood (%v)", e)
		}
	}()
	h := make([]byte, pageSize)
	if _, err := r.ReadAt(h, 0); err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(h[4:], []byte("Standard ACE DB")) {
		return nil, errors.New("this is not an Access .accdb file")
	}
	db = &accessDB{r: r, pages: size / pageSize, cache: map[uint32][]byte{}}
	hdr := rc4x([]byte{0xc7, 0xda, 0x39, 0x6b}, h[0x18:0x98])
	copy(db.dbKey[:], hdr[0x3e-0x18:])
	const p = 0x299
	if n := int(le.Uint16(h[p:])); n > 0 {
		e := h[p+2 : p+2+n]
		major, minor, hs := le.Uint16(e), le.Uint16(e[2:]), int(le.Uint32(e[8:]))
		eh := e[12 : 12+hs]
		if minor != 2 || major < 2 || major > 4 || le.Uint32(eh[8:]) != 0x6801 {
			return nil, errors.New("this database uses a newer kind of encryption that this program does not support")
		}
		db.crypt = true
		db.klen = int(le.Uint32(eh[16:])) / 8
		if db.klen == 0 {
			db.klen = 5
		}
		v := e[12+hs:]
		sl := int(le.Uint32(v))
		salt := v[4 : 4+sl]
		enc := append([]byte{}, v[4+sl:20+sl]...)
		hl := int(le.Uint32(v[20+sl:]))
		enc = append(enc, v[24+sl:24+sl+hl]...)
		s := sha1.Sum(append(append([]byte{}, salt...), utf16le(password)...))
		db.base = s[:]
		d := rc4x(db.key([]byte{0, 0, 0, 0}), enc)
		if c := sha1.Sum(d[:16]); !bytes.Equal(c[:], d[16:36]) {
			return nil, errPassword
		}
	}
	return db, db.catalog()
}

func (d *accessDB) key(block []byte) []byte {
	s := sha1.Sum(append(append([]byte{}, d.base...), block...))
	if d.klen == 5 { // 40 bit keys are padded with zeros to 128 bit
		return append(append([]byte{}, s[:5]...), make([]byte, 11)...)
	}
	return append([]byte{}, s[:d.klen]...)
}

func (d *accessDB) page(n uint32) ([]byte, error) {
	if b, ok := d.cache[n]; ok {
		return b, nil
	}
	if n == 0 || int64(n) >= d.pages {
		return nil, fmt.Errorf("page %d is outside the file", n)
	}
	b := make([]byte, pageSize)
	if _, err := d.r.ReadAt(b, int64(n)*pageSize); err != nil {
		return nil, err
	}
	if d.crypt {
		var k [4]byte
		le.PutUint32(k[:], n)
		for i := range k {
			k[i] ^= d.dbKey[i]
		}
		b = rc4x(d.key(k[:]), b)
	}
	d.cache[n] = b
	return b, nil
}

// slot returns the bytes of row i of a page together with its flags.
func slot(p []byte, i int) ([]byte, uint16) {
	raw := le.Uint16(p[14+2*i:])
	start, end := int(raw&0x1fff), pageSize
	if i > 0 {
		end = int(le.Uint16(p[14+2*i-2:]) & 0x1fff)
	}
	if start > end {
		return nil, 0x8000
	}
	return p[start:end], raw & 0xc000
}

func (d *accessDB) pointer(ptr uint32) ([]byte, uint16, error) {
	p, err := d.page(ptr >> 8)
	if err != nil {
		return nil, 0, err
	}
	b, f := slot(p, int(ptr&0xff))
	return b, f, nil
}

func (d *accessDB) usedPages(ptr uint32) ([]uint32, error) {
	m, _, err := d.pointer(ptr)
	if err != nil {
		return nil, err
	}
	var out []uint32
	add := func(start uint32, bits []byte) {
		for i, b := range bits {
			for j := 0; j < 8; j++ {
				if b&(1<<j) != 0 {
					out = append(out, start+uint32(i*8+j))
				}
			}
		}
	}
	if len(m) < 5 {
		return nil, errors.New("bad usage map")
	}
	if m[0] == 0 {
		add(le.Uint32(m[1:]), m[5:])
		return out, nil
	}
	for i := 0; 1+i*4+4 <= len(m); i++ {
		pg := le.Uint32(m[1+i*4:])
		if pg == 0 {
			continue
		}
		p, err := d.page(pg)
		if err != nil {
			return nil, err
		}
		add(uint32(i*(pageSize-4)*8), p[4:])
	}
	return out, nil
}

func (d *accessDB) readTable(def uint32) (rows []row, err error) {
	defer func() {
		if e := recover(); e != nil {
			rows, err = nil, fmt.Errorf("the table could not be read (%v)", e)
		}
	}()
	t := []byte{}
	for pg, n := def, 0; pg != 0; n++ {
		p, err := d.page(pg)
		if err != nil {
			return nil, err
		}
		if p[0] != 2 || n > 50 {
			return nil, errors.New("bad table definition")
		}
		if n == 0 {
			t = append(t, p...)
		} else {
			t = append(t, p[8:]...)
		}
		pg = le.Uint32(p[4:])
	}
	ncol, nidx := int(le.Uint16(t[45:])), int(le.Uint32(t[51:]))
	used := le.Uint32(t[55:])
	at := 63 + nidx*12
	cols := make([]column, ncol)
	for i := range cols {
		c := t[at+i*25:]
		cols[i] = column{typ: c[0], num: int(le.Uint16(c[5:])), varIdx: int(le.Uint16(c[7:])),
			fixed: c[15]&1 != 0, fixOff: int(le.Uint16(c[21:])), size: int(le.Uint16(c[23:]))}
	}
	at += ncol * 25
	for i := range cols {
		n := int(le.Uint16(t[at:]))
		cols[i].name = plainUTF16(t[at+2 : at+2+n])
		at += 2 + n
	}
	pages, err := d.usedPages(used)
	if err != nil {
		return nil, err
	}
	for _, pg := range pages {
		p, err := d.page(pg)
		if err != nil {
			return nil, err
		}
		if p[0] != 1 || le.Uint32(p[4:]) != def {
			continue
		}
		for i, n := 0, int(le.Uint16(p[12:])); i < n; i++ {
			b, flags := slot(p, i)
			if flags&0x8000 != 0 {
				continue
			}
			if flags&0x4000 != 0 { // the row has moved to another page
				if len(b) < 4 {
					continue
				}
				if b, _, err = d.pointer(le.Uint32(b)); err != nil {
					return nil, err
				}
			}
			if len(b) > 4 {
				rows = append(rows, decodeRow(b, cols))
			}
		}
	}
	return rows, nil
}

func decodeRow(b []byte, cols []column) row {
	n := int(le.Uint16(b))
	mask := (n + 7) / 8
	end := len(b) - mask
	nulls := b[end:]
	nvar := int(le.Uint16(b[end-2:]))
	off := func(i int) int { return int(le.Uint16(b[end-4-2*i:])) }
	r := row{}
	for _, c := range cols {
		set := c.num < n && nulls[c.num/8]&(1<<(c.num%8)) != 0
		if c.typ == 1 {
			r[c.name] = set
			continue
		}
		if !set {
			continue
		}
		var v []byte
		if c.fixed {
			v = b[2+c.fixOff : 2+c.fixOff+c.size]
		} else {
			if c.varIdx >= nvar {
				continue
			}
			v = b[off(c.varIdx):off(c.varIdx+1)]
		}
		switch c.typ {
		case 2:
			r[c.name] = float64(v[0])
		case 3:
			r[c.name] = float64(int16(le.Uint16(v)))
		case 4:
			r[c.name] = float64(int32(le.Uint32(v)))
		case 5:
			r[c.name] = float64(int64(le.Uint64(v))) / 10000
		case 6:
			r[c.name] = float64(math.Float32frombits(le.Uint32(v)))
		case 7:
			r[c.name] = math.Float64frombits(le.Uint64(v))
		case 8:
			days := math.Float64frombits(le.Uint64(v))
			r[c.name] = time.Date(1899, 12, 30, 0, 0, int(math.Round(days*86400)), 0, time.Local)
		case 10:
			r[c.name] = accessText(v)
		}
	}
	return r
}

func plainUTF16(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = le.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

func accessText(b []byte) string {
	if len(b) < 2 || b[0] != 0xff || b[1] != 0xfe {
		return plainUTF16(b)
	}
	var u []uint16
	small := true
	for i := 2; i < len(b); {
		if b[i] == 0 && (small || i+1 >= len(b)) {
			small = !small
			i++
			continue
		}
		if small {
			u = append(u, uint16(b[i]))
			i++
		} else {
			// a wide run also ends with a single zero byte
			if b[i] == 0 {
				small = true
				i++
				continue
			}
			u = append(u, le.Uint16(b[i:]))
			i += 2
		}
	}
	return string(utf16.Decode(u))
}

func (d *accessDB) catalog() error {
	rows, err := d.readTable(2)
	if err != nil {
		return err
	}
	d.tables = map[string]uint32{}
	for _, r := range rows {
		if r.num("Type") == 1 {
			d.tables[strings.ToLower(r.str("Name"))] = uint32(int32(r.num("Id"))) & 0xffffff
		}
	}
	return nil
}

func (d *accessDB) table(name string) ([]row, error) {
	def, ok := d.tables[strings.ToLower(name)]
	if !ok {
		return nil, fmt.Errorf("the table %q is not in this database", name)
	}
	return d.readTable(def)
}

func (r row) num(k string) float64 { v, _ := r[k].(float64); return v }
func (r row) str(k string) string  { v, _ := r[k].(string); return strings.TrimSpace(v) }
func (r row) date(k string) time.Time {
	v, _ := r[k].(time.Time)
	return v
}
