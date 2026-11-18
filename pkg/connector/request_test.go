package connector

import "testing"

func TestParseMailRequest(t *testing.T) {
	raw := map[string]any{
		"request_id": " r1 ",
		"action":     " Reply_All ",
		"thread":     "!room:x",
		"to":         []any{map[string]any{"address": "Bob@Example.com", "name": "Bob"}},
		"cc":         []any{},
		"subject":    "Re: hi",
		"body":       "ok",
		"attachments": []any{
			map[string]any{"name": "a.pdf", "mime": "application/pdf", "size": 3, "url": "mxc://x/y"},
		},
	}
	req, err := parseMailRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if req.RequestID != "r1" || req.Action != "reply_all" || req.Thread != "!room:x" {
		t.Fatalf("bad header: %+v", req)
	}
	to, hasTo := normalizeAddresses(req.To)
	if !hasTo || len(to) != 1 || to[0].Address != "bob@example.com" || to[0].Name != "Bob" {
		t.Fatalf("bad to: %+v", to)
	}
	cc, hasCc := normalizeAddresses(req.Cc)
	if !hasCc || len(cc) != 0 {
		t.Fatalf("empty cc must override: %+v %v", cc, hasCc)
	}
	if _, hasBcc := normalizeAddresses(req.Bcc); hasBcc {
		t.Fatal("missing bcc must not override")
	}
	if req.Subject == nil || *req.Subject != "Re: hi" || len(req.Attachments) != 1 || req.Attachments[0].URL != "mxc://x/y" {
		t.Fatalf("bad body: %+v", req)
	}
}

func TestRequestLogDedupes(t *testing.T) {
	var rl requestLog
	if _, seen := rl.begin("k"); seen {
		t.Fatal("first call seen")
	}
	if res, seen := rl.begin("k"); !seen || res != nil {
		t.Fatal("in-flight repeat must be seen without a result")
	}
	rl.finish("k", MailResult{RequestID: "r", OK: true})
	res, seen := rl.begin("k")
	if !seen || res == nil || !res.OK {
		t.Fatalf("finished repeat must return the result: %+v", res)
	}
}
