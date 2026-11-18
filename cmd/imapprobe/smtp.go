package main

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

func sendMail(cfg *config, msg []byte) error {
	addr := net.JoinHostPort(cfg.smtpHost, strconv.Itoa(cfg.smtpPort))
	tlsCfg := &tls.Config{ServerName: cfg.smtpHost}
	dialer := &net.Dialer{Timeout: 20 * time.Second}
	var c *smtp.Client
	if cfg.smtpPort == 465 {
		tc, err := tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
		if err != nil {
			return err
		}
		c, err = smtp.NewClient(tc, cfg.smtpHost)
		if err != nil {
			_ = tc.Close()
			return err
		}
	} else {
		nc, err := dialer.Dial("tcp", addr)
		if err != nil {
			return err
		}
		c, err = smtp.NewClient(nc, cfg.smtpHost)
		if err != nil {
			_ = nc.Close()
			return err
		}
		if ok, _ := c.Extension("STARTTLS"); !ok {
			_ = c.Close()
			return errors.New("server does not offer STARTTLS")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			_ = c.Close()
			return err
		}
	}
	defer c.Close()
	if err := c.Auth(smtp.PlainAuth("", cfg.user, cfg.pass, cfg.smtpHost)); err != nil {
		return fmt.Errorf("auth: %w", err)
	}
	if err := c.Mail(cfg.user); err != nil {
		return fmt.Errorf("MAIL FROM: %w", err)
	}
	if err := c.Rcpt(cfg.user); err != nil {
		return fmt.Errorf("RCPT TO: %w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("DATA: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("DATA end: %w", err)
	}
	return c.Quit()
}

func buildMessage(addr, msgID string) []byte {
	lines := []string{
		"From: " + addr,
		"To: " + addr,
		"Subject: imapprobe sent-copy test",
		"Date: " + time.Now().Format(time.RFC1123Z),
		"Message-ID: <" + msgID + ">",
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"Automated test mail from imapprobe. It can be deleted.",
		"",
	}
	return []byte(strings.Join(lines, "\r\n"))
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
