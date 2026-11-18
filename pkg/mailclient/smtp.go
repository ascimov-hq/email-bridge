package mailclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"net/textproto"
	"strconv"
	"time"
)

type SendError struct {
	Err       error
	Permanent bool
}

func (e *SendError) Error() string {
	return e.Err.Error()
}

func (e *SendError) Unwrap() error {
	return e.Err
}

func classify(err error) error {
	if err == nil {
		return nil
	}
	var tpErr *textproto.Error
	if errors.As(err, &tpErr) {
		return &SendError{Err: err, Permanent: tpErr.Code >= 500 && tpErr.Code < 600}
	}
	return &SendError{Err: err}
}

func dialSMTP(ctx context.Context, creds *Credentials) (*smtp.Client, error) {
	addr := net.JoinHostPort(creds.SMTPHost, strconv.Itoa(creds.SMTPPort))
	tlsCfg := &tls.Config{ServerName: creds.SMTPHost}
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	var conn net.Conn
	var err error
	if creds.SMTPPort == 465 {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, err
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(2 * time.Minute))
	}
	c, err := smtp.NewClient(conn, creds.SMTPHost)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if creds.SMTPPort != 465 {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			_ = c.Close()
			return nil, errors.New("SMTP server does not offer STARTTLS")
		}
		if err := c.StartTLS(tlsCfg); err != nil {
			_ = c.Close()
			return nil, err
		}
	}
	if err := c.Auth(smtp.PlainAuth("", creds.LoginName(), creds.Password, creds.SMTPHost)); err != nil {
		_ = c.Close()
		var tpErr *textproto.Error
		if errors.As(err, &tpErr) && tpErr.Code == 535 {
			return nil, fmt.Errorf("%w: %s", ErrAuthFailed, tpErr.Msg)
		}
		return nil, err
	}
	return c, nil
}

func CheckSMTP(ctx context.Context, creds *Credentials) error {
	c, err := dialSMTP(ctx, creds)
	if err != nil {
		return err
	}
	return c.Quit()
}

func CheckIMAP(ctx context.Context, creds *Credentials) error {
	c, err := dialIMAP(ctx, creds, nil)
	if err != nil {
		return err
	}
	_ = c.Logout().Wait()
	return c.Close()
}

func Send(ctx context.Context, creds *Credentials, from string, rcpts []string, raw []byte) error {
	c, err := dialSMTP(ctx, creds)
	if err != nil {
		if errors.Is(err, ErrAuthFailed) {
			return &SendError{Err: err, Permanent: true}
		}
		return classify(err)
	}
	defer c.Close()
	if err := c.Mail(from); err != nil {
		return classify(err)
	}
	for _, r := range rcpts {
		if err := c.Rcpt(r); err != nil {
			return classify(fmt.Errorf("recipient %s: %w", r, err))
		}
	}
	w, err := c.Data()
	if err != nil {
		return classify(err)
	}
	if _, err := w.Write(raw); err != nil {
		return classify(err)
	}
	if err := w.Close(); err != nil {
		return classify(err)
	}
	_ = c.Quit()
	return nil
}

func SendWithRetry(ctx context.Context, creds *Credentials, from string, rcpts []string, raw []byte, retries int) error {
	var err error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 && !sleepCtx(ctx, time.Duration(1<<attempt)*time.Second) {
			return ctx.Err()
		}
		err = Send(ctx, creds, from, rcpts, raw)
		var sendErr *SendError
		if err == nil || (errors.As(err, &sendErr) && sendErr.Permanent) {
			return err
		}
	}
	return err
}
