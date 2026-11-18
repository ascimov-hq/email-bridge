package imapclient

import (
	"strings"

	"github.com/ascimov-hq/email/pkg/goimap"
)

func (c *Client) handleVanished() error {
	earlier := false
	if c.dec.Special('(') {
		var tag string
		if !c.dec.ExpectAtom(&tag) || !c.dec.ExpectSpecial(')') || !c.dec.ExpectSP() {
			return c.dec.Err()
		}
		earlier = strings.EqualFold(tag, "EARLIER")
	}
	var uids imap.UIDSet
	if !c.dec.ExpectUIDSet(&uids) {
		return c.dec.Err()
	}

	if !earlier {
		c.mutex.Lock()
		if c.state == imap.ConnStateSelected {
			c.mailbox = c.mailbox.copy()
			for _, r := range uids {
				if r.Stop == 0 || r.Start == 0 {
					continue
				}
				n := uint32(r.Stop-r.Start) + 1
				if n > c.mailbox.NumMessages {
					c.mailbox.NumMessages = 0
				} else {
					c.mailbox.NumMessages -= n
				}
			}
		}
		c.mutex.Unlock()
	}

	if earlier {
		if cmd := findPendingCmdByType[*SelectCommand](c); cmd != nil {
			cmd.data.Vanished = append(cmd.data.Vanished, uids...)
			return nil
		}
		if cmd := findPendingCmdByType[*FetchCommand](c); cmd != nil {
			cmd.vanished = append(cmd.vanished, uids...)
			return nil
		}
	}
	if handler := c.options.unilateralDataHandler().Vanished; handler != nil {
		handler(uids, earlier)
	}
	return nil
}
