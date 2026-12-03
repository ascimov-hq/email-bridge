package imapclient

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ascimov-hq/email/pkg/goimap"
)

type scriptStep struct {
	expect  string
	replies []string
}

func runScript(t *testing.T, greeting string, steps []scriptStep) *Client {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	errs := make(chan string, 1)
	go func() {
		defer serverConn.Close()
		w := bufio.NewWriter(serverConn)
		r := bufio.NewReader(serverConn)
		w.WriteString(greeting)
		w.WriteString("\r\n")
		w.Flush()
		for _, step := range steps {
			line, err := r.ReadString('\n')
			if err != nil {
				errs <- err.Error()
				return
			}
			line = strings.TrimRight(line, "\r\n")
			tag, rest, _ := strings.Cut(line, " ")
			if rest != step.expect {
				errs <- "unexpected command: " + rest + " want: " + step.expect
				return
			}
			for _, reply := range step.replies {
				w.WriteString(strings.ReplaceAll(reply, "TAG", tag))
				w.WriteString("\r\n")
			}
			w.Flush()
		}
		close(errs)
		time.Sleep(100 * time.Millisecond)
	}()
	t.Cleanup(func() {
		if msg, ok := <-errs; ok {
			t.Error(msg)
		}
	})
	return New(clientConn, nil)
}

func TestSelectQResync(t *testing.T) {
	c := runScript(t, "* OK [CAPABILITY IMAP4rev1 CONDSTORE QRESYNC] hi", []scriptStep{
		{
			expect: "SELECT INBOX (QRESYNC (67890007 20050715194045000 41,43:211))",
			replies: []string{
				"* 314 EXISTS",
				"* OK [UIDVALIDITY 67890007] UIDs valid",
				"* OK [UIDNEXT 567] Predicted next UID",
				"* OK [HIGHESTMODSEQ 20060128194045000] Highest",
				"* XUNKNOWN some {3}",
				"abc",
				"* OK [XYMHIGHESTMODSEQ 99] yahoo",
				"* VANISHED (EARLIER) 41,43:116,118,120:211",
				"* 49 FETCH (UID 117 FLAGS (\\Seen \\Answered) MODSEQ (90060115194045001))",
				"TAG OK [READ-WRITE] done",
			},
		},
	})
	uids := imap.UIDSet{}
	uids.AddNum(41)
	uids.AddRange(43, 211)
	data, err := c.Select("INBOX", &imap.SelectOptions{QResync: &imap.SelectQResync{
		UIDValidity: 67890007,
		ModSeq:      20050715194045000,
		KnownUIDs:   uids,
	}}).Wait()
	if err != nil {
		t.Fatal(err)
	}
	if data.UIDValidity != 67890007 || data.HighestModSeq != 20060128194045000 || data.XYMHighestModSeq != 99 {
		t.Fatalf("bad select data: %+v", data)
	}
	if got := data.Vanished.String(); got != "41,43:116,118,120:211" {
		t.Fatalf("vanished = %q", got)
	}
}

func TestFetchGmailAndUnknown(t *testing.T) {
	c := runScript(t, "* OK [CAPABILITY IMAP4rev1 X-GM-EXT-1] hi", []scriptStep{
		{
			expect: "UID FETCH 1:* (UID X-GM-MSGID X-GM-THRID X-GM-LABELS) (CHANGEDSINCE 5 VANISHED)",
			replies: []string{
				"* VANISHED (EARLIER) 3:4",
				`* 1 FETCH (X-GM-THRID 1278455344230334865 X-GM-MSGID 1278455344230334866 UID 7 X-GM-LABELS (\Inbox \Sent "My Label" Work) X-SOMETHING (a b) X-FLAG foo)`,
				"TAG OK done",
			},
		},
	})
	opts := &imap.FetchOptions{
		UID:           true,
		GmailMsgID:    true,
		GmailThreadID: true,
		GmailLabels:   true,
		ChangedSince:  5,
		Vanished:      true,
	}
	var set imap.UIDSet
	set.AddRange(1, 0)
	cmd := c.Fetch(set, opts)
	msgs, err := cmd.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("got %d messages", len(msgs))
	}
	m := msgs[0]
	if m.UID != 7 || m.GmailMsgID != 1278455344230334866 || m.GmailThreadID != 1278455344230334865 {
		t.Fatalf("bad message: %+v", m)
	}
	want := []string{`\Inbox`, `\Sent`, "My Label", "Work"}
	if strings.Join(m.GmailLabels, "|") != strings.Join(want, "|") {
		t.Fatalf("labels = %q", m.GmailLabels)
	}
	if got := cmd.Vanished().String(); got != "3:4" {
		t.Fatalf("vanished = %q", got)
	}
}

func TestSearchGmailRaw(t *testing.T) {
	c := runScript(t, "* OK [CAPABILITY IMAP4rev1 X-GM-EXT-1] hi", []scriptStep{
		{
			expect: `UID SEARCH UID 5:9 X-GM-RAW "category:social"`,
			replies: []string{
				"* SEARCH 6 8",
				"TAG OK done",
			},
		},
	})
	var set imap.UIDSet
	set.AddRange(5, 9)
	data, err := c.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{set}, GmailRaw: "category:social"}, nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	uids := data.AllUIDs()
	if len(uids) != 2 || uids[0] != 6 || uids[1] != 8 {
		t.Fatalf("uids = %v", uids)
	}
}

func TestGmailCategories(t *testing.T) {
	c := runScript(t, "* OK [CAPABILITY IMAP4rev1 X-GM-EXT-1] hi", []scriptStep{
		{expect: `UID SEARCH UID 4,6,9 X-GM-RAW "category:updates"`, replies: []string{"* SEARCH 6", "TAG OK done"}},
		{expect: `UID SEARCH UID 4,9 X-GM-RAW "category:social"`, replies: []string{"* SEARCH 4", "TAG OK done"}},
		{expect: `UID SEARCH UID 9 X-GM-RAW "category:promotions"`, replies: []string{"* SEARCH", "TAG OK done"}},
		{expect: `UID SEARCH UID 9 X-GM-RAW "category:forums"`, replies: []string{"* SEARCH", "TAG OK done"}},
	})
	got, err := c.GmailCategories([]imap.UID{4, 6, 9})
	if err != nil {
		t.Fatal(err)
	}
	want := map[imap.UID]imap.GmailCategory{4: imap.GmailCategorySocial, 6: imap.GmailCategoryUpdates, 9: imap.GmailCategoryPrimary}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for uid, cat := range want {
		if got[uid] != cat {
			t.Fatalf("uid %d: got %q, want %q", uid, got[uid], cat)
		}
	}
}

func TestGmailCategoriesStopsEarly(t *testing.T) {
	c := runScript(t, "* OK [CAPABILITY IMAP4rev1 X-GM-EXT-1] hi", []scriptStep{
		{expect: `UID SEARCH UID 7 X-GM-RAW "category:updates"`, replies: []string{"* SEARCH 7", "TAG OK done"}},
	})
	got, err := c.GmailCategories([]imap.UID{7})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[7] != imap.GmailCategoryUpdates {
		t.Fatalf("got %v", got)
	}
}

func TestGmailCategoriesNeedsExtension(t *testing.T) {
	c := runScript(t, "* OK [CAPABILITY IMAP4rev1] hi", nil)
	if _, err := c.GmailCategories([]imap.UID{1}); err == nil {
		t.Fatal("expected an error without X-GM-EXT-1")
	}
}

func TestUnilateralVanished(t *testing.T) {
	got := make(chan string, 1)
	clientConn, serverConn := net.Pipe()
	go func() {
		w := bufio.NewWriter(serverConn)
		w.WriteString("* OK [CAPABILITY IMAP4rev1 QRESYNC] hi\r\n* VANISHED 5:6\r\n")
		w.Flush()
	}()
	c := New(clientConn, &Options{UnilateralDataHandler: &UnilateralDataHandler{
		Vanished: func(uids imap.UIDSet, earlier bool) {
			if !earlier {
				got <- uids.String()
			}
		},
	}})
	defer c.Close()
	select {
	case s := <-got:
		if s != "5:6" {
			t.Fatalf("vanished = %q", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no vanished event")
	}
}
