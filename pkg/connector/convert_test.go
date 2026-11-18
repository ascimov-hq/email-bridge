package connector

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/event"
)

func fieldsFor() map[string]any {
	return map[string]any{
		fieldPrefix + "subject": "Weekly digest",
		fieldPrefix + "to":      []RecipientField{{Address: "me@example.org"}},
	}
}

func TestFitTextKeepsSmallMailsWhole(t *testing.T) {
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: "Hello", Format: event.FormatHTML, FormattedBody: "<p>Hello</p>"}
	text, cut := fitText(content, fieldsFor(), "Hello")
	if cut || text != "Hello" || content.FormattedBody != "<p>Hello</p>" {
		t.Fatalf("small mail changed: cut=%v text=%q html=%q", cut, text, content.FormattedBody)
	}
}

func TestFitTextCountsJSONEscaping(t *testing.T) {
	text := strings.Repeat("<a>&", 8<<10)
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: text}
	extra := fieldsFor()
	if encodedSize(content, extra) <= maxEventBytes {
		t.Fatalf("test text should overflow once escaped, got %d bytes", encodedSize(content, extra))
	}
	fitted, cut := fitText(content, extra, text)
	extra[fieldPrefix+"text_truncated"] = true
	if !cut || len(fitted) >= len(text) || !strings.HasPrefix(text, fitted) {
		t.Fatalf("text not shortened: cut=%v len=%d", cut, len(fitted))
	}
	if size := encodedSize(content, extra); size > maxEventBytes {
		t.Fatalf("event still %d bytes, budget %d", size, maxEventBytes)
	}
}

func TestFitTextDropsInlineHTMLBeforeText(t *testing.T) {
	text := "Short text version"
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: text, Format: event.FormatHTML, FormattedBody: strings.Repeat("<td>x</td>", 10<<10)}
	fitted, cut := fitText(content, fieldsFor(), text)
	if cut || fitted != text || content.FormattedBody != "" || content.Format != "" {
		t.Fatalf("expected only the HTML dropped: cut=%v text=%q html=%d", cut, fitted, len(content.FormattedBody))
	}
}

func TestFitTextKeepsTheAttachedNote(t *testing.T) {
	text := strings.Repeat("word ", 12<<10)
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: text + fullAttachedNote}
	extra := fieldsFor()
	extra[fieldPrefix+"html"] = map[string]any{"mimetype": "text/html", "url": "mxc://example.org/abc"}
	fitted, cut := fitText(content, extra, text)
	if !cut || !strings.HasSuffix(content.Body, fullAttachedNote) || content.Body != fitted+fullAttachedNote {
		t.Fatalf("note lost or text not cut: cut=%v", cut)
	}
	if size := encodedSize(content, extra); size > maxEventBytes {
		t.Fatalf("event still %d bytes", size)
	}
}

func TestPermanentMatrixError(t *testing.T) {
	tooLarge := fmt.Errorf("failed to send message part to Matrix: %w", mautrix.HTTPError{RespError: &mautrix.RespError{ErrCode: "M_TOO_LARGE", StatusCode: 413}})
	if !permanentMatrixError(errors.Join(tooLarge)) {
		t.Fatal("M_TOO_LARGE should be permanent")
	}
	if permanentMatrixError(fmt.Errorf("dial tcp: connection refused")) {
		t.Fatal("network errors must be retried")
	}
	if permanentMatrixError(mautrix.HTTPError{RespError: &mautrix.RespError{ErrCode: "M_LIMIT_EXCEEDED", StatusCode: 429}}) {
		t.Fatal("rate limits must be retried")
	}
}

func TestHTMLToTextSkipsStylesAndScripts(t *testing.T) {
	html := `<html><head><title>LinkedIn Marketing Email</title><style>body, table { margin: 0; }</style></head>` +
		`<body><!-- hidden --><style type="text/css">@media (max-width:480px){.x{display:none}}</style>` +
		`<p>Hello Kiera</p><script>track()</script><p>4 ways to get started</p></body></html>`
	text := htmlToText(html)
	for _, unwanted := range []string{"margin", "@media", "track", "hidden", "Marketing Email"} {
		if strings.Contains(text, unwanted) {
			t.Fatalf("text still contains %q: %q", unwanted, text)
		}
	}
	if !strings.Contains(text, "Hello Kiera") || !strings.Contains(text, "4 ways to get started") {
		t.Fatalf("visible text lost: %q", text)
	}
}
