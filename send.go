package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

var smsURL = "https://app.text.lk/api/v3/sms/send"
var testTLS *tls.Config // only set by the tests

func b64lines(b []byte) string {
	s := base64.StdEncoding.EncodeToString(b)
	var w strings.Builder
	for len(s) > 76 {
		w.WriteString(s[:76] + "\r\n")
		s = s[76:]
	}
	return w.String() + s + "\r\n"
}

func buildMail(from, fromName string, to []string, subject, page, attachName string) []byte {
	var r [12]byte
	rand.Read(r[:])
	id := hex.EncodeToString(r[:])
	dom := "localhost"
	if _, d, ok := strings.Cut(from, "@"); ok {
		dom = d
	}
	var w bytes.Buffer
	h := func(k, v string) {
		fmt.Fprintf(&w, "%s: %s\r\n", k, strings.NewReplacer("\r", "", "\n", "").Replace(v))
	}
	h("From", mime.BEncoding.Encode("UTF-8", fromName)+" <"+from+">")
	h("To", strings.Join(to, ", "))
	h("Subject", mime.BEncoding.Encode("UTF-8", subject))
	h("Date", time.Now().Format(time.RFC1123Z))
	h("Message-ID", "<"+id+"@"+dom+">")
	h("MIME-Version", "1.0")
	h("Content-Type", `multipart/mixed; boundary="b`+id+`"`)
	fmt.Fprintf(&w, "\r\n--b%s\r\nContent-Type: text/html; charset=UTF-8\r\nContent-Transfer-Encoding: base64\r\n\r\n%s", id, b64lines([]byte(page)))
	if attachName != "" {
		fmt.Fprintf(&w, "--b%s\r\nContent-Type: text/html; charset=UTF-8; name=%q\r\nContent-Disposition: attachment; filename=%q\r\nContent-Transfer-Encoding: base64\r\n\r\n%s", id, attachName, attachName, b64lines([]byte(page)))
	}
	fmt.Fprintf(&w, "--b%s--\r\n", id)
	return w.Bytes()
}

func sendMail(c Config, to []string, subject, page, attach string) error {
	pass := strings.ReplaceAll(c.secret(c.MailPass), " ", "") // Google shows app passwords with spaces
	if c.MailUser == "" || pass == "" {
		return errors.New("the sending email address or its app password is not filled in")
	}
	d := &net.Dialer{Timeout: 20 * time.Second}
	conn, err := d.Dial("tcp", net.JoinHostPort(c.MailHost, strconv.Itoa(c.MailPort)))
	if err != nil {
		return fmt.Errorf("could not reach the mail server: %w", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(90 * time.Second))
	tc := &tls.Config{ServerName: c.MailHost}
	if testTLS != nil {
		tc = testTLS
	}
	if c.MailPort == 465 {
		conn = tls.Client(conn, tc)
	}
	cl, err := smtp.NewClient(conn, c.MailHost)
	if err != nil {
		return err
	}
	defer cl.Close()
	if c.MailPort != 465 {
		if err := cl.StartTLS(tc); err != nil {
			return fmt.Errorf("a secure connection to the mail server failed: %w", err)
		}
	}
	if err := cl.Auth(smtp.PlainAuth("", c.MailUser, pass, c.MailHost)); err != nil {
		return fmt.Errorf("the mail server refused the email address or app password: %w", err)
	}
	if err := cl.Mail(c.MailUser); err != nil {
		return err
	}
	for _, t := range to {
		if err := cl.Rcpt(t); err != nil {
			return fmt.Errorf("%s was refused: %w", t, err)
		}
	}
	wr, err := cl.Data()
	if err != nil {
		return err
	}
	if _, err := wr.Write(buildMail(c.MailUser, "VTS Bills", to, subject, page, attach)); err != nil {
		return err
	}
	if err := wr.Close(); err != nil {
		return err
	}
	cl.Quit() // the message is already accepted: an error here must not cause a second email
	return nil
}

// errUnsure: the SMS may have gone out, so it is not tried again by itself.
var errUnsure = errors.New("no answer from Text.lk, so the SMS may or may not have been sent")

func sendSMS(c Config, to, text string) error {
	key := c.secret(c.SMSKey)
	if key == "" || c.SMSSender == "" {
		return errors.New("the Text.lk API key or sender ID is not filled in")
	}
	body, _ := json.Marshal(map[string]string{"recipient": to, "sender_id": c.SMSSender, "message": text})
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", smsURL, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		var op *net.OpError
		var dns *net.DNSError
		if errors.As(err, &dns) || (errors.As(err, &op) && op.Op == "dial") {
			return errors.New("could not reach Text.lk (is the internet working?)")
		}
		return errUnsure
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	var a struct{ Status, Message string }
	json.Unmarshal(b, &a)
	if a.Status == "success" {
		return nil
	}
	if a.Message == "" {
		a.Message = res.Status
	}
	return fmt.Errorf("Text.lk: %s", a.Message)
}

// phone turns 0771234567 into 94771234567.
func phone(s string) (string, bool) {
	var d strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			d.WriteRune(r)
		}
	}
	n := d.String()
	if strings.HasPrefix(n, "0") && !strings.HasPrefix(n, "00") {
		n = "94" + n[1:]
	} else if len(n) == 9 {
		n = "94" + n
	}
	n = strings.TrimPrefix(n, "00")
	return n, len(n) >= 10 && len(n) <= 15 && (!strings.HasPrefix(n, "94") || len(n) == 11)
}

func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t' })
}
