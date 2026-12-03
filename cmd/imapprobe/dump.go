package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/ascimov-hq/email/pkg/mailcat"
	"github.com/ascimov-hq/email/pkg/msgconv"
)

var reSize = regexp.MustCompile(`RFC822\.SIZE (\d+)`)

type datasetEntry struct {
	MessageID string `json:"message_id"`
	Tab       string `json:"tab,omitempty"`
}

type datasetIndex struct {
	Messages map[string]datasetEntry `json:"messages"`
	Skipped  map[string]string       `json:"skipped_too_large,omitempty"`
}

func messageKey(messageID string, rawHeaders []byte) string {
	src := messageID
	if src == "" {
		src = "no-message-id\x00" + string(rawHeaders)
	}
	sum := sha256.Sum256([]byte(src))
	return hex.EncodeToString(sum[:12])
}

func loadIndex(dir string) datasetIndex {
	index := datasetIndex{Messages: map[string]datasetEntry{}, Skipped: map[string]string{}}
	if data, err := os.ReadFile(filepath.Join(dir, "index.json")); err == nil {
		_ = json.Unmarshal(data, &index)
	}
	if index.Messages == nil {
		index.Messages = map[string]datasetEntry{}
	}
	if index.Skipped == nil {
		index.Skipped = map[string]string{}
	}
	return index
}

func resolveFolder(cn *conn, name string) (string, error) {
	if !strings.HasPrefix(name, `\`) {
		return name, nil
	}
	folders, err := cn.list()
	if err != nil {
		return "", err
	}
	resolved := findSpecial(folders, name)
	if resolved == "" {
		return "", fmt.Errorf("no folder with special-use %s", name)
	}
	return resolved, nil
}

func runDump(cfg *config, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: dump <folder> <dir> [newest]")
	}
	name, dir := args[0], args[1]
	newest := 0
	if len(args) > 2 {
		n, err := strconv.Atoi(args[2])
		if err != nil || n < 0 {
			return fmt.Errorf("invalid newest count %q", args[2])
		}
		newest = n
	}
	maxBytes := 10 << 20
	if v := os.Getenv("PROBE_MAX_MB"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return fmt.Errorf("invalid PROBE_MAX_MB %q", v)
		}
		maxBytes = n << 20
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	cn, err := connect(cfg, "dump", false)
	if err != nil {
		return err
	}
	defer cn.logout()
	name, err = resolveFolder(cn, name)
	if err != nil {
		return err
	}
	fmt.Printf("folder: %s\n", name)
	contacts, err := sentContacts(cn, 5000)
	if err != nil {
		fmt.Printf("sent-folder contacts unavailable: %v\n", err)
	}
	for _, a := range strings.Fields(readFileOrEmpty(filepath.Join(dir, "contacts.txt"))) {
		contacts[a] = true
	}
	addrs := make([]string, 0, len(contacts))
	for a := range contacts {
		addrs = append(addrs, a)
	}
	sort.Strings(addrs)
	if err := os.WriteFile(filepath.Join(dir, "contacts.txt"), []byte(strings.Join(addrs, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	if _, err := cn.cmd("EXAMINE %s", quote(name)); err != nil {
		return fmt.Errorf("EXAMINE: %w", err)
	}
	gmail := cn.caps["X-GM-EXT-1"]
	tabByUID := map[string]string{}
	if gmail {
		for _, cat := range tabCategories {
			lines, err := cn.cmd("UID SEARCH X-GM-RAW %s", quote("category:"+string(cat)))
			if err != nil {
				return fmt.Errorf("search %s: %w", cat, err)
			}
			for _, u := range parseSearch(lines) {
				tabByUID[u] = string(cat)
			}
		}
	}
	all, err := cn.cmd("UID SEARCH ALL")
	if err != nil {
		return fmt.Errorf("SEARCH ALL: %w", err)
	}
	uids := parseSearch(all)
	if newest > 0 && len(uids) > newest {
		uids = uids[len(uids)-newest:]
	}
	if len(uids) == 0 {
		fmt.Println("folder is empty")
		return nil
	}
	sizeLines, err := cn.cmd("UID FETCH %s:* (UID RFC822.SIZE)", uids[0])
	if err != nil {
		return fmt.Errorf("FETCH sizes: %w", err)
	}
	sizes := map[string]int{}
	for _, l := range sizeLines {
		u, sz := reFetchUID.FindStringSubmatch(l), reSize.FindStringSubmatch(l)
		if u != nil && sz != nil {
			n, _ := strconv.Atoi(sz[1])
			sizes[u[1]] = n
		}
	}
	idLines, err := cn.cmd("UID FETCH %s:* (UID BODY.PEEK[HEADER.FIELDS (MESSAGE-ID FROM DATE SUBJECT)])", uids[0])
	if err != nil {
		return fmt.Errorf("FETCH ids: %w", err)
	}
	keyByUID := map[string]string{}
	idByUID := map[string]string{}
	for _, l := range idLines {
		meta, raw := splitLiteral(l)
		m := reFetchUID.FindStringSubmatch(meta)
		if m == nil || raw == nil {
			continue
		}
		p, _ := msgconv.Parse(raw)
		msgID := ""
		if p != nil {
			msgID = p.MessageID
		}
		keyByUID[m[1]] = messageKey(msgID, raw)
		idByUID[m[1]] = msgID
	}
	index := loadIndex(dir)
	seen := map[string]bool{}
	var todo []string
	have, dupes := 0, 0
	for _, u := range uids {
		key := keyByUID[u]
		if key == "" {
			continue
		}
		tab := tabByUID[u]
		if gmail && tab == "" {
			tab = string(mailcat.Primary)
		}
		index.Messages[key] = datasetEntry{MessageID: idByUID[u], Tab: tab}
		if seen[key] {
			dupes++
			continue
		}
		seen[key] = true
		if _, err := os.Stat(filepath.Join(dir, key+".eml")); err == nil {
			have++
			continue
		}
		if sizes[u] > maxBytes {
			index.Skipped[key] = idByUID[u]
			continue
		}
		todo = append(todo, u)
	}
	fmt.Printf("messages: %d, already in dataset: %d, duplicates in folder: %d, to fetch: %d, skipped as too large: %d\n", len(uids), have, dupes, len(todo), len(index.Skipped))
	const batch = 10
	written := 0
	for i := 0; i < len(todo); i += batch {
		end := min(i+batch, len(todo))
		lines, err := cn.cmd("UID FETCH %s (UID BODY.PEEK[])", strings.Join(todo[i:end], ","))
		if err != nil {
			return fmt.Errorf("FETCH bodies: %w", err)
		}
		for _, l := range lines {
			meta, raw := splitLiteral(l)
			m := reFetchUID.FindStringSubmatch(meta)
			if m == nil || raw == nil {
				continue
			}
			if err := os.WriteFile(filepath.Join(dir, keyByUID[m[1]]+".eml"), raw, 0o600); err != nil {
				return err
			}
			written++
		}
		fmt.Printf("\rfetched %d/%d", end, len(todo))
	}
	fmt.Println()
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), data, 0o600); err != nil {
		return err
	}
	fmt.Printf("wrote %d new messages; dataset now has %d messages, %d contacts (%s)\n", written, len(index.Messages), len(addrs), dir)
	return nil
}

func readFileOrEmpty(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

func runClassifyDir(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: classify-dir <dir> [shown]")
	}
	dir, show := args[0], 25
	if len(args) > 1 {
		n, err := strconv.Atoi(args[1])
		if err != nil {
			return fmt.Errorf("invalid mismatch count %q", args[1])
		}
		show = n
	}
	index := loadIndex(dir)
	contacts := map[string]bool{}
	for _, a := range strings.Fields(readFileOrEmpty(filepath.Join(dir, "contacts.txt"))) {
		contacts[a] = true
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.eml"))
	if err != nil {
		return err
	}
	var rows []classRow
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		p, _ := msgconv.Parse(raw)
		if p == nil {
			continue
		}
		key := strings.TrimSuffix(filepath.Base(f), ".eml")
		entry := index.Messages[key]
		id := entry.MessageID
		if id == "" {
			id = p.MessageID
		}
		if id == "" {
			id = "(no message-id) " + key
		}
		res := mailcat.Classify(mailcat.Input{
			From:         p.FromAddress(),
			Subject:      p.Subject,
			Signals:      p.Signals,
			KnownContact: contacts[strings.ToLower(p.FromAddress())],
		})
		rows = append(rows, classRow{id, p.Date, mailcat.Category(entry.Tab), res.Category, res.Reason, p.Signals.FeedbackID, p.FromAddress(), p.Subject, p.Signals.SchemaTypes})
	}
	report(rows, len(contacts), show)
	return nil
}

func runGmSearch(cfg *config, args []string) error {
	if len(args) < 2 {
		return errors.New("usage: gmsearch <folder> <gmail search query>")
	}
	cn, err := connect(cfg, "gmsearch", false)
	if err != nil {
		return err
	}
	defer cn.logout()
	name, err := resolveFolder(cn, args[0])
	if err != nil {
		return err
	}
	if _, err := cn.cmd("EXAMINE %s", quote(name)); err != nil {
		return fmt.Errorf("EXAMINE: %w", err)
	}
	lines, err := cn.cmd("UID SEARCH X-GM-RAW %s", quote(strings.Join(args[1:], " ")))
	if err != nil {
		return fmt.Errorf("SEARCH: %w", err)
	}
	uids := parseSearch(lines)
	fmt.Printf("%d matches in %s for %q\n", len(uids), name, strings.Join(args[1:], " "))
	return nil
}
