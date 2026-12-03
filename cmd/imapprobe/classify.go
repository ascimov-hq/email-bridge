package main

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ascimov-hq/email/pkg/mailcat"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

var (
	reFetchUID = regexp.MustCompile(`UID (\d+)`)
	reLiteral  = regexp.MustCompile(`\{\d+\}`)
)

var tabCategories = []mailcat.Category{mailcat.Social, mailcat.Promotions, mailcat.Updates, mailcat.Forums}

var allCategories = []mailcat.Category{mailcat.Primary, mailcat.Social, mailcat.Promotions, mailcat.Updates, mailcat.Forums}

func splitLiteral(line string) (string, []byte) {
	loc := reLiteral.FindStringIndex(line)
	if loc == nil {
		return line, nil
	}
	rest := line[loc[1]:]
	quoted, err := strconv.QuotedPrefix(rest)
	if err != nil {
		return line, nil
	}
	s, err := strconv.Unquote(quoted)
	if err != nil {
		return line, nil
	}
	return line[:loc[0]] + rest[len(quoted):], []byte(s)
}

func extractHeader(line string) []byte {
	_, data := splitLiteral(line)
	return data
}

func sentContacts(cn *conn, limit int) (map[string]bool, error) {
	folders, err := cn.list()
	if err != nil {
		return nil, err
	}
	sent := findSpecial(folders, `\Sent`)
	if sent == "" {
		return nil, errors.New("no \\Sent folder")
	}
	if _, err := cn.cmd("EXAMINE %s", quote(sent)); err != nil {
		return nil, err
	}
	first := uint64(1)
	if limit > 0 {
		all, err := cn.cmd("UID SEARCH ALL")
		if err != nil {
			return nil, err
		}
		uids := parseSearch(all)
		if len(uids) > limit {
			first, _ = strconv.ParseUint(uids[len(uids)-limit], 10, 64)
		}
	}
	lines, err := cn.cmd("UID FETCH %d:* (UID BODY.PEEK[HEADER.FIELDS (TO CC)])", first)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, line := range lines {
		raw := extractHeader(line)
		if raw == nil {
			continue
		}
		p, _ := msgconv.Parse(raw)
		if p == nil {
			continue
		}
		for _, list := range [][]msgconv.Address{p.To, p.Cc} {
			for _, a := range list {
				out[strings.ToLower(a.Address)] = true
			}
		}
	}
	return out, nil
}

func runClassify(cfg *config, args []string) error {
	name, show, newest := "INBOX", 25, 500
	if len(args) > 0 {
		name = args[0]
	}
	if len(args) > 1 {
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return fmt.Errorf("invalid mismatch count %q", args[1])
		}
		show = n
	}
	if len(args) > 2 {
		n, err := strconv.Atoi(args[2])
		if err != nil || n < 0 {
			return fmt.Errorf("invalid newest count %q", args[2])
		}
		newest = n
	}
	cn, err := connect(cfg, "classify", false)
	if err != nil {
		return err
	}
	defer cn.logout()
	if !cn.caps["X-GM-EXT-1"] {
		return errors.New("server has no X-GM-EXT-1, not a Gmail IMAP endpoint")
	}
	if strings.HasPrefix(name, `\`) {
		folders, err := cn.list()
		if err != nil {
			return err
		}
		resolved := findSpecial(folders, name)
		if resolved == "" {
			return fmt.Errorf("no folder with special-use %s", name)
		}
		fmt.Printf("folder: %s\n", resolved)
		name = resolved
	}
	contacts, err := sentContacts(cn, 2000)
	if err != nil {
		fmt.Printf("sent-folder contacts unavailable: %v\n", err)
	}
	if _, err := cn.cmd("EXAMINE %s", quote(name)); err != nil {
		return fmt.Errorf("EXAMINE: %w", err)
	}
	truth := map[uint64]mailcat.Category{}
	for _, cat := range tabCategories {
		lines, err := cn.cmd("UID SEARCH X-GM-RAW %s", quote("category:"+string(cat)))
		if err != nil {
			return fmt.Errorf("search %s: %w", cat, err)
		}
		for _, u := range parseSearch(lines) {
			n, _ := strconv.ParseUint(u, 10, 64)
			truth[n] = cat
		}
	}
	first := uint64(1)
	if newest > 0 {
		all, err := cn.cmd("UID SEARCH ALL")
		if err != nil {
			return fmt.Errorf("SEARCH ALL: %w", err)
		}
		uids := parseSearch(all)
		if len(uids) > newest {
			first, _ = strconv.ParseUint(uids[len(uids)-newest], 10, 64)
		}
	}
	lines, err := cn.cmd("UID FETCH %d:* (UID BODY.PEEK[HEADER])", first)
	if err != nil {
		return fmt.Errorf("FETCH: %w", err)
	}
	var rows []classRow
	for _, line := range lines {
		meta, raw := splitLiteral(line)
		m := reFetchUID.FindStringSubmatch(meta)
		if m == nil || raw == nil {
			continue
		}
		uid, _ := strconv.ParseUint(m[1], 10, 64)
		p, _ := msgconv.Parse(raw)
		if p == nil {
			continue
		}
		id := p.MessageID
		if id == "" {
			id = "uid:" + m[1]
		}
		gmail, ok := truth[uid]
		if !ok {
			gmail = mailcat.Primary
		}
		res := mailcat.Classify(mailcat.Input{From: p.FromAddress(), Subject: p.Subject, Signals: p.Signals, KnownContact: contacts[strings.ToLower(p.FromAddress())]})
		rows = append(rows, classRow{id, p.Date, gmail, res.Category, res.Reason, p.Signals.FeedbackID, p.FromAddress(), p.Subject, p.Signals.SchemaTypes})
	}
	report(rows, len(contacts), show)
	return nil
}

type classRow struct {
	id          string
	date        time.Time
	gmail, ours mailcat.Category
	reason      string
	feedback    string
	from        string
	subject     string
	schema      []string
}

func report(rows []classRow, contactCount, show int) {
	matrix := map[mailcat.Category]map[mailcat.Category]int{}
	correct := 0
	ours := map[mailcat.Category]int{}
	for _, r := range rows {
		if matrix[r.gmail] == nil {
			matrix[r.gmail] = map[mailcat.Category]int{}
		}
		matrix[r.gmail][r.ours]++
		ours[r.ours]++
		if r.gmail == r.ours {
			correct++
		}
	}
	fmt.Printf("contacts from Sent: %d\n", contactCount)
	fmt.Printf("ours:")
	for _, c := range allCategories {
		fmt.Printf(" %s=%d", c, ours[c])
	}
	fmt.Println()
	fmt.Printf("messages classified: %d, agree with Gmail: %d (%.0f%%)\n\n", len(rows), correct, 100*float64(correct)/float64(max(1, len(rows))))
	fmt.Printf("%-12s", "gmail \\ ours")
	for _, c := range allCategories {
		fmt.Printf("%11s", c)
	}
	fmt.Println()
	for _, g := range allCategories {
		fmt.Printf("%-12s", g)
		for _, o := range allCategories {
			fmt.Printf("%11d", matrix[g][o])
		}
		fmt.Println()
	}
	typeCounts := map[string]map[string]int{}
	for _, r := range rows {
		for _, t := range r.schema {
			if typeCounts[t] == nil {
				typeCounts[t] = map[string]int{}
			}
			typeCounts[t][string(r.gmail)]++
		}
	}
	if len(typeCounts) > 0 {
		names := make([]string, 0, len(typeCounts))
		for t := range typeCounts {
			names = append(names, t)
		}
		sort.Strings(names)
		fmt.Printf("\nschema.org types by Gmail tab:\n")
		for _, t := range names {
			fmt.Printf("  %-28s", t)
			for _, c := range allCategories {
				if n := typeCounts[t][string(c)]; n > 0 {
					fmt.Printf(" %s=%d", c, n)
				}
			}
			fmt.Println()
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].date.After(rows[j].date) })
	fmt.Printf("\nnewest disagreements (uid gmail -> ours, reason, from-domain, subject):\n")
	shown := 0
	for _, r := range rows {
		if show >= 0 && (r.gmail == r.ours || shown >= show) {
			continue
		}
		domain := r.from
		if show < 0 {
			fb := r.feedback
			if len(fb) > 30 {
				fb = fb[:30]
			}
			fmt.Printf("%s | %s | %s | %s | %s\n", r.gmail, r.ours, r.from, fb, strings.Join(r.schema, ","))
			continue
		}
		if at := strings.LastIndexByte(domain, '@'); at >= 0 {
			domain = domain[at+1:]
		}
		subj := r.subject
		if len(subj) > 50 {
			subj = subj[:50]
		}
		id := r.id
		if len(id) > 44 {
			id = id[:44]
		}
		fmt.Printf("  <%s> %s -> %s | %s | %s | %q\n", id, r.gmail, r.ours, r.reason, domain, subj)
		shown++
	}
}
