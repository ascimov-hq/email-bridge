package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type config struct {
	user       string
	pass       string
	provider   string
	imapHost   string
	imapPort   int
	smtpHost   string
	smtpPort   int
	checkEvery time.Duration
}

type preset struct {
	imap     string
	smtp     string
	smtpPort int
}

var presets = map[string]preset{
	"gmail":    {"imap.gmail.com", "smtp.gmail.com", 587},
	"icloud":   {"imap.mail.me.com", "smtp.mail.me.com", 587},
	"yahoo":    {"imap.mail.yahoo.com", "smtp.mail.yahoo.com", 465},
	"fastmail": {"imap.fastmail.com", "smtp.fastmail.com", 465},
	"zoho":     {"imap.zoho.com", "smtp.zoho.com", 465},
	"outlook":  {"outlook.office365.com", "smtp.office365.com", 587},
}

var domainProvider = map[string]string{
	"gmail.com":      "gmail",
	"googlemail.com": "gmail",
	"icloud.com":     "icloud",
	"me.com":         "icloud",
	"mac.com":        "icloud",
	"yahoo.com":      "yahoo",
	"ymail.com":      "yahoo",
	"fastmail.com":   "fastmail",
	"fastmail.fm":    "fastmail",
	"zoho.com":       "zoho",
	"zohomail.com":   "zoho",
	"outlook.com":    "outlook",
	"hotmail.com":    "outlook",
	"live.com":       "outlook",
}

const usage = `usage: imapprobe <command> [args]

commands:
  caps                     capabilities before and after login, special-use folders, STATUS of every folder
  idle [folder...]         IDLE on each folder (default: INBOX and the \All folder if present) and print every push
  labels [folder] [count]  UID, flags, Gmail labels and modseq of the newest messages (default: INBOX 10)
  categories [folder]      Gmail tabs via UID SEARCH X-GM-RAW "category:...", counts per tab, then X-GM-LABELS of the newest hits (default: INBOX)
  classify [folder] [shown] [newest]  run pkg/mailcat on the headers of the newest messages (default 500, 0 = all) and compare with Gmail's tabs; prints a matrix and the newest "shown" disagreements (default 25, -1 = every message)
  dump <folder> <dir> [newest]  save raw .eml files, Gmail tab index and Sent contacts into <dir> for offline work (folder may be a special-use name like \\Trash; PROBE_MAX_MB skips bigger messages, default 10; reruns skip files already saved)
  classify-dir <dir> [shown]    run pkg/mailcat on a saved dump with no network access
  gmsearch <folder> <query>  count messages matching a Gmail search query (X-GM-RAW)
  sendtest                 send one mail to yourself over SMTP, then look for it in Sent, INBOX and \All

environment:
  PROBE_USER, PROBE_PASS   login address and password or app password (required)
  PROBE_PROVIDER           gmail, icloud, yahoo, fastmail, zoho, outlook (guessed from the address)
  PROBE_IMAP_HOST, PROBE_IMAP_PORT (993), PROBE_SMTP_HOST, PROBE_SMTP_PORT
  PROBE_CHECK_EVERY        idle: CHANGEDSINCE check interval, e.g. 60s (default), 0 to only check after pushes
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if os.Args[1] == "classify-dir" {
		if err := runClassifyDir(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
		return
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		fmt.Fprint(os.Stderr, "\n"+usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch os.Args[1] {
	case "caps":
		err = runCaps(cfg)
	case "idle":
		err = runIdle(ctx, cfg, os.Args[2:])
	case "labels":
		err = runLabels(cfg, os.Args[2:])
	case "categories":
		err = runCategories(cfg, os.Args[2:])
	case "gmsearch":
		err = runGmSearch(cfg, os.Args[2:])
	case "dump":
		err = runDump(cfg, os.Args[2:])
	case "classify":
		err = runClassify(cfg, os.Args[2:])
	case "sendtest":
		err = runSendTest(ctx, cfg)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func loadConfig() (*config, error) {
	cfg := &config{
		user:       os.Getenv("PROBE_USER"),
		pass:       os.Getenv("PROBE_PASS"),
		provider:   strings.ToLower(os.Getenv("PROBE_PROVIDER")),
		imapPort:   993,
		checkEvery: 60 * time.Second,
	}
	if cfg.user == "" || cfg.pass == "" {
		return nil, errors.New("PROBE_USER and PROBE_PASS must be set")
	}
	if cfg.provider == "" {
		if at := strings.LastIndexByte(cfg.user, '@'); at >= 0 {
			cfg.provider = domainProvider[strings.ToLower(cfg.user[at+1:])]
		}
	}
	if p, ok := presets[cfg.provider]; ok {
		cfg.imapHost, cfg.smtpHost, cfg.smtpPort = p.imap, p.smtp, p.smtpPort
	}
	if v := os.Getenv("PROBE_IMAP_HOST"); v != "" {
		cfg.imapHost = v
	}
	if v := os.Getenv("PROBE_SMTP_HOST"); v != "" {
		cfg.smtpHost = v
	}
	for env, dst := range map[string]*int{"PROBE_IMAP_PORT": &cfg.imapPort, "PROBE_SMTP_PORT": &cfg.smtpPort} {
		if v := os.Getenv(env); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", env, err)
			}
			*dst = n
		}
	}
	if v := os.Getenv("PROBE_CHECK_EVERY"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return nil, fmt.Errorf("PROBE_CHECK_EVERY: %w", err)
		}
		cfg.checkEvery = d
	}
	if cfg.imapHost == "" {
		return nil, errors.New("unknown provider; set PROBE_PROVIDER or PROBE_IMAP_HOST")
	}
	if cfg.smtpPort == 0 {
		cfg.smtpPort = 587
	}
	return cfg, nil
}

func connect(cfg *config, label string, verbose bool) (*conn, error) {
	cn, err := dial(cfg.imapHost, cfg.imapPort, label, verbose)
	if err != nil {
		return nil, err
	}
	if err := cn.login(cfg.user, cfg.pass); err != nil {
		cn.close()
		return nil, err
	}
	return cn, nil
}

func sortedCaps(caps map[string]bool) []string {
	out := make([]string, 0, len(caps))
	for c := range caps {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func runCaps(cfg *config) error {
	fmt.Printf("provider=%s imap=%s:%d smtp=%s:%d\n\n", cfg.provider, cfg.imapHost, cfg.imapPort, cfg.smtpHost, cfg.smtpPort)
	cn, err := dial(cfg.imapHost, cfg.imapPort, "caps", true)
	if err != nil {
		return err
	}
	pre := sortedCaps(cn.caps)
	if err := cn.login(cfg.user, cfg.pass); err != nil {
		cn.close()
		return err
	}
	defer cn.logout()
	cn.verbose = false
	post := sortedCaps(cn.caps)

	fmt.Printf("\npre-login:  %s\n", strings.Join(pre, " "))
	fmt.Printf("post-login: %s\n\n", strings.Join(post, " "))
	for _, c := range []string{"IMAP4REV2", "IDLE", "CONDSTORE", "QRESYNC", "ENABLE", "MOVE", "UIDPLUS", "SPECIAL-USE", "LIST-STATUS", "ESEARCH", "NOTIFY", "X-GM-EXT-1", "XYMHIGHESTMODSEQ"} {
		fmt.Printf("  %-17s %v\n", c, cn.caps[c])
	}
	tier := "plain"
	switch {
	case cn.caps["QRESYNC"]:
		tier = "qresync"
	case cn.caps["CONDSTORE"]:
		tier = "condstore"
	}
	fmt.Printf("\ncatch-up tier: %s\n", tier)

	if cn.caps["ENABLE"] {
		var ext []string
		for _, c := range []string{"CONDSTORE", "QRESYNC"} {
			if cn.caps[c] {
				ext = append(ext, c)
			}
		}
		if len(ext) > 0 {
			lines, err := cn.cmd("ENABLE %s", strings.Join(ext, " "))
			if err != nil {
				fmt.Printf("ENABLE %s failed: %v\n", strings.Join(ext, " "), err)
			} else {
				fmt.Printf("ENABLE %s -> %s\n", strings.Join(ext, " "), strings.Join(lines, " | "))
			}
		}
	}

	fmt.Println("\nEXAMINE INBOX raw response:")
	if lines, err := cn.cmd("EXAMINE INBOX"); err != nil {
		fmt.Printf("  failed: %v\n", err)
	} else {
		for _, l := range lines {
			fmt.Printf("  %s\n", l)
		}
	}

	folders, err := cn.list()
	if err != nil {
		return fmt.Errorf("LIST: %w", err)
	}
	fmt.Println("\nspecial-use folders:")
	fmt.Printf("  %-12s %s\n", "inbox", "INBOX")
	for _, a := range []string{`\Sent`, `\Drafts`, `\Junk`, `\Trash`, `\Archive`, `\All`, `\Flagged`, `\Important`} {
		name := findSpecial(folders, a)
		if name == "" {
			name = "-"
		}
		fmt.Printf("  %-12s %s\n", a, name)
	}

	items := "MESSAGES UIDNEXT UIDVALIDITY UNSEEN"
	if cn.caps["CONDSTORE"] {
		items += " HIGHESTMODSEQ"
	}
	fmt.Printf("\nfolders (%d):\n", len(folders))
	for _, f := range folders {
		fmt.Printf("  %s  %s\n", f.name, strings.Join(f.attrs, " "))
		if hasAttr(f, `\Noselect`) || hasAttr(f, `\NonExistent`) {
			continue
		}
		lines, err := cn.cmd("STATUS %s (%s)", quote(f.name), items)
		if err != nil {
			fmt.Printf("    STATUS failed: %v\n", err)
			continue
		}
		for _, l := range lines {
			if i := strings.LastIndexByte(l, '('); i >= 0 && strings.HasPrefix(strings.ToUpper(l), "* STATUS") {
				fmt.Printf("    %s\n", l[i:])
			}
		}
	}
	return nil
}

func runIdle(ctx context.Context, cfg *config, names []string) error {
	if len(names) == 0 {
		cn, err := connect(cfg, "setup", false)
		if err != nil {
			return err
		}
		folders, err := cn.list()
		cn.logout()
		if err != nil {
			return err
		}
		names = []string{"INBOX"}
		if all := findSpecial(folders, `\All`); all != "" {
			names = append(names, all)
		}
	}
	fmt.Printf("watching %s, Ctrl-C to stop\n", strings.Join(names, ", "))
	var wg sync.WaitGroup
	errs := make(chan error, len(names))
	for _, name := range names {
		wg.Go(func() {
			if err := idleFolder(ctx, cfg, name); err != nil {
				errs <- fmt.Errorf("%s: %w", name, err)
			}
		})
	}
	wg.Wait()
	close(errs)
	var all []error
	for err := range errs {
		all = append(all, err)
	}
	return errors.Join(all...)
}

func idleFolder(ctx context.Context, cfg *config, name string) error {
	cn, err := connect(cfg, name, false)
	if err != nil {
		return err
	}
	defer cn.close()
	if !cn.caps["IDLE"] {
		return errors.New("server has no IDLE")
	}
	condstore := cn.caps["CONDSTORE"]
	gmail := cn.caps["X-GM-EXT-1"]
	sel := "EXAMINE " + quote(name)
	if condstore {
		sel += " (CONDSTORE)"
	}
	lines, err := cn.cmd("%s", sel)
	if err != nil {
		return fmt.Errorf("EXAMINE: %w", err)
	}
	modseq := firstUint(reHighestModSeq, lines)
	cn.logf("ready: exists=%d condstore=%v gmail=%v highestmodseq=%d", firstUint(reExists, lines), condstore, gmail, modseq)

	items := "UID FLAGS"
	if gmail {
		items += " X-GM-LABELS X-GM-MSGID"
	}
	check := func(reason string) error {
		if !condstore {
			return nil
		}
		lines, err := cn.cmd("UID FETCH 1:* (%s) (CHANGEDSINCE %d)", items, modseq)
		if err != nil {
			return fmt.Errorf("CHANGEDSINCE fetch: %w", err)
		}
		changed := 0
		highest := modseq
		for _, l := range lines {
			if reFetch.MatchString(l) {
				changed++
			}
			cn.logf("  CHANGED %s", l)
			if m := firstUint(reModSeq, []string{l}); m > highest {
				highest = m
			}
		}
		if changed > 0 || reason != "timer" {
			cn.logf("check (%s): %d changed since modseq %d, now %d", reason, changed, modseq, highest)
		}
		modseq = highest
		return nil
	}

	period := cfg.checkEvery
	if period <= 0 || period > 25*time.Minute {
		period = 25 * time.Minute
	}
	for {
		tag, pre, err := cn.startIdle()
		for _, l := range pre {
			cn.logf("PUSH %s", l)
		}
		if err != nil {
			return err
		}
		timer := time.NewTimer(period)
		var debounce <-chan time.Time
		reason := ""
	wait:
		for {
			select {
			case <-ctx.Done():
				reason = "stop"
				break wait
			case <-timer.C:
				reason = "timer"
				break wait
			case <-debounce:
				reason = "push"
				break wait
			case line, ok := <-cn.lines:
				if !ok {
					timer.Stop()
					return fmt.Errorf("connection closed: %v", cn.err)
				}
				cn.logf("PUSH %s", line)
				if debounce == nil {
					debounce = time.After(2 * time.Second)
				}
			}
		}
		timer.Stop()
		rest, err := cn.endIdle(tag)
		for _, l := range rest {
			cn.logf("PUSH %s", l)
		}
		if err != nil {
			return fmt.Errorf("DONE: %w", err)
		}
		if reason == "stop" {
			cn.logout()
			return nil
		}
		if reason == "push" || cfg.checkEvery > 0 {
			if err := check(reason); err != nil {
				return err
			}
		}
	}
}

func runLabels(cfg *config, args []string) error {
	name, count := "INBOX", 10
	if len(args) > 0 {
		name = args[0]
	}
	if len(args) > 1 {
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 {
			return fmt.Errorf("invalid count %q", args[1])
		}
		count = n
	}
	cn, err := connect(cfg, "labels", false)
	if err != nil {
		return err
	}
	defer cn.logout()
	lines, err := cn.cmd("EXAMINE %s", quote(name))
	if err != nil {
		return fmt.Errorf("EXAMINE: %w", err)
	}
	exists := int(firstUint(reExists, lines))
	if exists == 0 {
		fmt.Printf("%s is empty\n", name)
		return nil
	}
	items := "UID FLAGS INTERNALDATE"
	if cn.caps["X-GM-EXT-1"] {
		items += " X-GM-LABELS X-GM-MSGID X-GM-THRID"
	}
	if cn.caps["CONDSTORE"] {
		items += " MODSEQ"
	}
	cn.verbose = true
	_, err = cn.cmd("FETCH %d:%d (%s)", max(1, exists-count+1), exists, items)
	return err
}

func runCategories(cfg *config, args []string) error {
	name := "INBOX"
	if len(args) > 0 {
		name = args[0]
	}
	cn, err := connect(cfg, "categories", false)
	if err != nil {
		return err
	}
	defer cn.logout()
	if !cn.caps["X-GM-EXT-1"] {
		return errors.New("server has no X-GM-EXT-1, not a Gmail IMAP endpoint")
	}
	if _, err := cn.cmd("EXAMINE %s", quote(name)); err != nil {
		return fmt.Errorf("EXAMINE: %w", err)
	}
	byUID := map[uint64]string{}
	tabUIDs := map[uint64]int{}
	var primarySearch []string
	for _, cat := range []string{"primary", "social", "promotions", "updates", "forums"} {
		lines, err := cn.cmd("UID SEARCH X-GM-RAW %s", quote("category:"+cat))
		if err != nil {
			fmt.Printf("%-11s error: %v\n", cat, err)
			continue
		}
		uids := parseSearch(lines)
		fmt.Printf("%-11s %d\n", cat, len(uids))
		if cat == "primary" {
			primarySearch = uids
		}
		for _, u := range uids {
			n, _ := strconv.ParseUint(u, 10, 64)
			if cat != "primary" {
				tabUIDs[n]++
			}
			if prev, dup := byUID[n]; dup {
				byUID[n] = prev + "+" + cat
			} else {
				byUID[n] = cat
			}
		}
	}
	lines, err := cn.cmd("UID SEARCH ALL")
	if err != nil {
		return fmt.Errorf("SEARCH ALL: %w", err)
	}
	everything := parseSearch(lines)
	remainder, multi := 0, 0
	for _, u := range everything {
		n, _ := strconv.ParseUint(u, 10, 64)
		switch c := tabUIDs[n]; {
		case c == 0:
			remainder++
		case c > 1:
			multi++
		}
	}
	fmt.Printf("\nfolder total        %d\n", len(everything))
	fmt.Printf("in a non-primary tab %d\n", len(tabUIDs))
	fmt.Printf("in 2+ non-primary    %d\n", multi)
	fmt.Printf("remainder (primary)  %d\n", remainder)
	fmt.Printf("primary search hits  %d\n", len(primarySearch))
	all := make([]uint64, 0, len(byUID))
	for u := range byUID {
		all = append(all, u)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] > all[j] })
	if len(all) > 10 {
		all = all[:10]
	}
	if len(all) == 0 {
		return nil
	}
	set := make([]string, len(all))
	fmt.Println("\nnewest hits (uid -> searched category):")
	for i, u := range all {
		set[i] = strconv.FormatUint(u, 10)
		fmt.Printf("  %d -> %s\n", u, byUID[u])
	}
	fmt.Println("\nX-GM-LABELS for the same messages:")
	cn.verbose = true
	_, err = cn.cmd("UID FETCH %s (X-GM-LABELS)", strings.Join(set, ","))
	return err
}

func runSendTest(ctx context.Context, cfg *config) error {
	if cfg.smtpHost == "" {
		return errors.New("set PROBE_SMTP_HOST")
	}
	domain := "probe.local"
	if at := strings.LastIndexByte(cfg.user, '@'); at >= 0 {
		domain = cfg.user[at+1:]
	}
	id := fmt.Sprintf("imapprobe.%d.%s@%s", time.Now().UnixNano(), randHex(6), domain)
	fmt.Printf("sending to self via %s:%d, Message-ID <%s>\n", cfg.smtpHost, cfg.smtpPort, id)
	if err := sendMail(cfg, buildMessage(cfg.user, id)); err != nil {
		return fmt.Errorf("smtp: %w", err)
	}
	start := time.Now()
	fmt.Println("smtp: accepted")

	cn, err := connect(cfg, "sendtest", false)
	if err != nil {
		return err
	}
	defer cn.logout()
	folders, err := cn.list()
	if err != nil {
		return err
	}
	sent := findSpecial(folders, `\Sent`)
	targets := []string{"INBOX"}
	if sent != "" {
		targets = append(targets, sent)
	}
	if all := findSpecial(folders, `\All`); all != "" {
		targets = append(targets, all)
	}
	found := map[string]bool{}
	deadline := start.Add(90 * time.Second)
	for len(found) < len(targets) && time.Now().Before(deadline) {
		for _, f := range targets {
			if found[f] {
				continue
			}
			if _, err := cn.cmd("EXAMINE %s", quote(f)); err != nil {
				fmt.Printf("%s: EXAMINE failed: %v\n", f, err)
				continue
			}
			lines, err := cn.cmd("UID SEARCH HEADER Message-ID %s", quote("<"+id+">"))
			if err != nil {
				fmt.Printf("%s: SEARCH failed: %v\n", f, err)
				continue
			}
			if uids := parseSearch(lines); len(uids) > 0 {
				found[f] = true
				fmt.Printf("%s: found (uid %s) after %s\n", f, strings.Join(uids, ","), time.Since(start).Round(time.Second))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	for _, f := range targets {
		if !found[f] {
			fmt.Printf("%s: not found after %s\n", f, time.Since(start).Round(time.Second))
		}
	}
	switch {
	case sent == "":
		fmt.Println("\nresult: no \\Sent special-use folder found")
	case found[sent]:
		fmt.Println("\nresult: provider saves sent mail itself; the bridge must skip APPEND")
	default:
		fmt.Println("\nresult: no copy in Sent; the bridge must APPEND")
	}
	return nil
}
