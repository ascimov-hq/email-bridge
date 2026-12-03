package imapclient

import (
	"errors"
	"slices"

	"github.com/ascimov-hq/email/pkg/goimap"
)

const capGmailExt = imap.Cap("X-GM-EXT-1")

var errNoGmailExt = errors.New("imapclient: server does not support X-GM-EXT-1")

func (c *Client) GmailCategories(uids []imap.UID) (map[imap.UID]imap.GmailCategory, error) {
	if !c.Caps().Has(capGmailExt) {
		return nil, errNoGmailExt
	}
	out := make(map[imap.UID]imap.GmailCategory, len(uids))
	if len(uids) == 0 {
		return out, nil
	}
	remaining := append([]imap.UID(nil), uids...)
	for _, tab := range imap.GmailTabCategories {
		if len(remaining) == 0 {
			break
		}
		data, err := c.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{imap.UIDSetNum(remaining...)}, GmailRaw: tab.RawQuery()}, nil).Wait()
		if err != nil {
			return nil, err
		}
		for _, uid := range data.AllUIDs() {
			out[uid] = tab
		}
		remaining = slices.DeleteFunc(remaining, func(uid imap.UID) bool {
			_, matched := out[uid]
			return matched
		})
	}
	for _, uid := range remaining {
		out[uid] = imap.GmailCategoryPrimary
	}
	return out, nil
}
