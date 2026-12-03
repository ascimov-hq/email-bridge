package main

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	reHighestModSeq = regexp.MustCompile(`(?i)HIGHESTMODSEQ (\d+)`)
	reModSeq        = regexp.MustCompile(`(?i)MODSEQ \((\d+)\)`)
	reExists        = regexp.MustCompile(`(?i)^\* (\d+) EXISTS`)
	reFetch         = regexp.MustCompile(`(?i)^\* \d+ FETCH`)
)

type conn struct {
	c       net.Conn
	r       *bufio.Reader
	w       *bufio.Writer
	lines   chan string
	err     error
	tag     int
	label   string
	verbose bool
	caps    map[string]bool
}

type folder struct {
	name  string
	attrs []string
}

func dial(host string, port int, label string, verbose bool) (*conn, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	tc, err := tls.DialWithDialer(&net.Dialer{Timeout: 20 * time.Second}, "tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		return nil, err
	}
	cn := &conn{
		c:       tc,
		r:       bufio.NewReader(tc),
		w:       bufio.NewWriter(tc),
		lines:   make(chan string, 1024),
		label:   label,
		verbose: verbose,
		caps:    map[string]bool{},
	}
	go cn.readLoop()
	greeting, err := cn.next(30 * time.Second)
	if err != nil {
		cn.close()
		return nil, err
	}
	if cn.verbose {
		cn.logf("S: %s", greeting)
	}
	if !strings.HasPrefix(strings.ToUpper(greeting), "* OK") && !strings.HasPrefix(strings.ToUpper(greeting), "* PREAUTH") {
		cn.close()
		return nil, fmt.Errorf("unexpected greeting: %s", greeting)
	}
	cn.caps = parseCaps([]string{greeting})
	if len(cn.caps) == 0 {
		if err := cn.capability(); err != nil {
			cn.close()
			return nil, err
		}
	}
	return cn, nil
}

func (cn *conn) readLoop() {
	for {
		line, err := cn.readResponse()
		if err != nil {
			cn.err = err
			close(cn.lines)
			return
		}
		cn.lines <- line
	}
}

func (cn *conn) readResponse() (string, error) {
	var sb strings.Builder
	for {
		line, err := cn.r.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimRight(line, "\r\n")
		sb.WriteString(line)
		n, ok := literalSize(line)
		if !ok {
			return sb.String(), nil
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(cn.r, buf); err != nil {
			return "", err
		}
		sb.WriteString(strconv.Quote(string(buf)))
	}
}

func literalSize(line string) (int, bool) {
	if !strings.HasSuffix(line, "}") {
		return 0, false
	}
	open := strings.LastIndexByte(line, '{')
	if open < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(line[open+1:len(line)-1], "+"))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func (cn *conn) logf(format string, args ...any) {
	fmt.Printf("%s [%s] %s\n", time.Now().Format("15:04:05"), cn.label, fmt.Sprintf(format, args...))
}

func (cn *conn) next(d time.Duration) (string, error) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case line, ok := <-cn.lines:
		if !ok {
			if cn.err != nil {
				return "", cn.err
			}
			return "", io.EOF
		}
		return line, nil
	case <-t.C:
		return "", errors.New("timeout waiting for server")
	}
}

func (cn *conn) send(line string) error {
	if _, err := cn.w.WriteString(line); err != nil {
		return err
	}
	if _, err := cn.w.WriteString("\r\n"); err != nil {
		return err
	}
	return cn.w.Flush()
}

func (cn *conn) nextTag() string {
	cn.tag++
	return fmt.Sprintf("p%d", cn.tag)
}

func (cn *conn) wait(tag string) ([]string, error) {
	var untagged []string
	for {
		line, err := cn.next(2 * time.Minute)
		if err != nil {
			return untagged, err
		}
		if cn.verbose {
			cn.logf("S: %s", line)
		}
		if strings.HasPrefix(line, tag+" ") {
			status := line[len(tag)+1:]
			if len(status) >= 2 && strings.EqualFold(status[:2], "OK") {
				return untagged, nil
			}
			return untagged, errors.New(status)
		}
		untagged = append(untagged, line)
	}
}

func (cn *conn) cmd(format string, args ...any) ([]string, error) {
	tag := cn.nextTag()
	line := fmt.Sprintf(format, args...)
	if cn.verbose {
		cn.logf("C: %s %s", tag, line)
	}
	if err := cn.send(tag + " " + line); err != nil {
		return nil, err
	}
	return cn.wait(tag)
}

func (cn *conn) capability() error {
	lines, err := cn.cmd("CAPABILITY")
	if err != nil {
		return err
	}
	if caps := parseCaps(lines); len(caps) > 0 {
		cn.caps = caps
	}
	return nil
}

func (cn *conn) login(user, pass string) error {
	if !cn.caps["AUTH=PLAIN"] {
		if cn.caps["LOGINDISABLED"] {
			return errors.New("server disables password login (OAuth only)")
		}
		return cn.loginCommand(user, pass)
	}
	ir := base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + pass))
	tag := cn.nextTag()
	if cn.verbose {
		cn.logf("C: %s AUTHENTICATE PLAIN <redacted>", tag)
	}
	if cn.caps["SASL-IR"] {
		if err := cn.send(tag + " AUTHENTICATE PLAIN " + ir); err != nil {
			return err
		}
	} else {
		if err := cn.send(tag + " AUTHENTICATE PLAIN"); err != nil {
			return err
		}
		line, err := cn.next(time.Minute)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(line, "+") {
			return fmt.Errorf("unexpected response to AUTHENTICATE: %s", line)
		}
		if err := cn.send(ir); err != nil {
			return err
		}
	}
	if _, err := cn.wait(tag); err != nil {
		return fmt.Errorf("login failed: %w", err)
	}
	return cn.capability()
}

func (cn *conn) loginCommand(user, pass string) error {
	if strings.ContainsAny(user+pass, "\r\n") {
		return errors.New("credentials contain line breaks")
	}
	tag := cn.nextTag()
	if cn.verbose {
		cn.logf("C: %s LOGIN <redacted>", tag)
	}
	if err := cn.send(tag + " LOGIN " + quote(user) + " " + quote(pass)); err != nil {
		return err
	}
	if _, err := cn.wait(tag); err != nil {
		return fmt.Errorf("login failed: %w", err)
	}
	return cn.capability()
}

func (cn *conn) startIdle() (string, []string, error) {
	tag := cn.nextTag()
	if err := cn.send(tag + " IDLE"); err != nil {
		return "", nil, err
	}
	var pre []string
	for {
		line, err := cn.next(time.Minute)
		if err != nil {
			return "", pre, err
		}
		if strings.HasPrefix(line, "+") {
			return tag, pre, nil
		}
		if strings.HasPrefix(line, tag+" ") {
			return "", pre, fmt.Errorf("IDLE refused: %s", line)
		}
		pre = append(pre, line)
	}
}

func (cn *conn) endIdle(tag string) ([]string, error) {
	if err := cn.send("DONE"); err != nil {
		return nil, err
	}
	return cn.wait(tag)
}

func (cn *conn) list() ([]folder, error) {
	q := `LIST "" "*"`
	if cn.caps["SPECIAL-USE"] {
		q += " RETURN (SPECIAL-USE)"
	}
	lines, err := cn.cmd("%s", q)
	if err != nil {
		return nil, err
	}
	var out []folder
	for _, l := range lines {
		if f, ok := parseList(l); ok {
			out = append(out, f)
		}
	}
	return out, nil
}

func (cn *conn) logout() {
	_, _ = cn.cmd("LOGOUT")
	cn.close()
}

func (cn *conn) close() {
	_ = cn.c.Close()
}

func parseCaps(lines []string) map[string]bool {
	caps := map[string]bool{}
	for _, line := range lines {
		i := strings.Index(strings.ToUpper(line), "CAPABILITY ")
		if i < 0 {
			continue
		}
		rest := line[i+len("CAPABILITY "):]
		if j := strings.IndexByte(rest, ']'); j >= 0 {
			rest = rest[:j]
		}
		for f := range strings.FieldsSeq(rest) {
			caps[strings.ToUpper(f)] = true
		}
	}
	return caps
}

func parseList(line string) (folder, bool) {
	if len(line) < 8 || !strings.EqualFold(line[:7], "* LIST ") {
		return folder{}, false
	}
	rest := line[7:]
	if !strings.HasPrefix(rest, "(") {
		return folder{}, false
	}
	end := strings.IndexByte(rest, ')')
	if end < 0 {
		return folder{}, false
	}
	attrs := strings.Fields(rest[1:end])
	rest = strings.TrimSpace(rest[end+1:])
	if strings.HasPrefix(strings.ToUpper(rest), "NIL") {
		rest = strings.TrimSpace(rest[3:])
	} else {
		_, after, ok := readQuoted(rest)
		if !ok {
			return folder{}, false
		}
		rest = strings.TrimSpace(after)
	}
	name, ok := parseAstring(rest)
	if !ok {
		return folder{}, false
	}
	return folder{name: name, attrs: attrs}, true
}

func readQuoted(s string) (string, string, bool) {
	if !strings.HasPrefix(s, `"`) {
		return "", s, false
	}
	var sb strings.Builder
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i+1 < len(s) {
				i++
				sb.WriteByte(s[i])
			}
		case '"':
			return sb.String(), s[i+1:], true
		default:
			sb.WriteByte(s[i])
		}
	}
	return "", s, false
}

func parseAstring(s string) (string, bool) {
	switch {
	case strings.HasPrefix(s, `"`):
		v, _, ok := readQuoted(s)
		return v, ok
	case strings.HasPrefix(s, "{"):
		i := strings.IndexByte(s, '}')
		if i < 0 {
			return "", false
		}
		v, err := strconv.Unquote(s[i+1:])
		return v, err == nil
	case s == "":
		return "", false
	default:
		return s, true
	}
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func hasAttr(f folder, attr string) bool {
	for _, a := range f.attrs {
		if strings.EqualFold(a, attr) {
			return true
		}
	}
	return false
}

func findSpecial(folders []folder, attr string) string {
	for _, f := range folders {
		if hasAttr(f, attr) {
			return f.name
		}
	}
	return ""
}

func firstUint(re *regexp.Regexp, lines []string) uint64 {
	for _, l := range lines {
		if m := re.FindStringSubmatch(l); m != nil {
			n, _ := strconv.ParseUint(m[1], 10, 64)
			return n
		}
	}
	return 0
}

func parseSearch(lines []string) []string {
	var out []string
	for _, l := range lines {
		if len(l) >= 8 && strings.EqualFold(l[:8], "* SEARCH") {
			out = append(out, strings.Fields(l[8:])...)
		}
	}
	return out
}
