package mailclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/emersion/go-sasl"

	"github.com/ascimov-hq/email/pkg/goimap"
	"github.com/ascimov-hq/email/pkg/goimap/imapclient"
)

var (
	ErrAuthFailed    = errors.New("authentication failed")
	ErrLoginDisabled = errors.New("the server does not allow password login")
)

type Credentials struct {
	Address  string `json:"address"`
	Username string `json:"username"`
	Password string `json:"password"`
	Provider string `json:"provider,omitempty"`
	IMAPHost string `json:"imap_host"`
	IMAPPort int    `json:"imap_port"`
	SMTPHost string `json:"smtp_host"`
	SMTPPort int    `json:"smtp_port"`
}

func (c *Credentials) LoginName() string {
	if c.Username != "" {
		return c.Username
	}
	return c.Address
}

type Tier int

const (
	TierPlain Tier = iota
	TierCondStore
	TierQResync
)

func (t Tier) String() string {
	switch t {
	case TierQResync:
		return "qresync"
	case TierCondStore:
		return "condstore"
	default:
		return "plain"
	}
}

func TierFor(caps imap.CapSet) Tier {
	switch {
	case caps.Has(imap.CapQResync):
		return TierQResync
	case caps.Has(imap.CapCondStore):
		return TierCondStore
	default:
		return TierPlain
	}
}

func dialIMAP(ctx context.Context, creds *Credentials, handler *imapclient.UnilateralDataHandler) (*imapclient.Client, error) {
	addr := net.JoinHostPort(creds.IMAPHost, strconv.Itoa(creds.IMAPPort))
	opts := &imapclient.Options{
		TLSConfig:             &tls.Config{ServerName: creds.IMAPHost},
		UnilateralDataHandler: handler,
		Dialer:                &net.Dialer{Timeout: 30 * time.Second},
	}
	type result struct {
		c   *imapclient.Client
		err error
	}
	done := make(chan result, 1)
	go func() {
		var c *imapclient.Client
		var err error
		if creds.IMAPPort == 143 {
			c, err = imapclient.DialStartTLS(addr, opts)
		} else {
			c, err = imapclient.DialTLS(addr, opts)
		}
		if err == nil {
			err = c.WaitGreeting()
		}
		if err == nil {
			err = authenticate(c, creds)
		}
		if err != nil && c != nil {
			_ = c.Close()
			c = nil
		}
		done <- result{c, err}
	}()
	select {
	case res := <-done:
		return res.c, res.err
	case <-ctx.Done():
		go func() {
			if res := <-done; res.c != nil {
				_ = res.c.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

func authenticate(c *imapclient.Client, creds *Credentials) error {
	caps := c.Caps()
	var err error
	switch {
	case caps.Has(imap.AuthCap(sasl.Plain)):
		err = c.Authenticate(sasl.NewPlainClient("", creds.LoginName(), creds.Password))
	case caps.Has(imap.CapLoginDisabled):
		return ErrLoginDisabled
	default:
		err = c.Login(creds.LoginName(), creds.Password).Wait()
	}
	if err != nil {
		var imapErr *imap.Error
		if errors.As(err, &imapErr) && imapErr.Type == imap.StatusResponseTypeNo {
			return fmt.Errorf("%w: %s", ErrAuthFailed, imapErr.Text)
		}
		return err
	}
	return nil
}

func enableExtensions(c *imapclient.Client) Tier {
	tier := TierFor(c.Caps())
	switch tier {
	case TierQResync:
		if _, err := c.Enable(imap.CapQResync).Wait(); err != nil {
			tier = TierCondStore
		}
	case TierCondStore:
		_, _ = c.Enable(imap.CapCondStore).Wait()
	}
	return tier
}

func IsNetworkError(err error) bool {
	if err == nil {
		return false
	}
	var imapErr *imap.Error
	if errors.As(err, &imapErr) {
		return false
	}
	return true
}
