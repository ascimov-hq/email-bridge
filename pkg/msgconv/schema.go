package msgconv

import (
	"encoding/json"
	"sort"
	"strings"

	"golang.org/x/net/html"
)

func SchemaTypes(doc string) []string {
	if !strings.Contains(doc, "schema.org") && !strings.Contains(doc, "ld+json") {
		return nil
	}
	found := map[string]bool{}
	z := html.NewTokenizer(strings.NewReader(doc))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		tok := z.Token()
		isLD := false
		for _, a := range tok.Attr {
			switch strings.ToLower(a.Key) {
			case "itemtype":
				for _, field := range strings.Fields(a.Val) {
					if name := schemaName(field); name != "" {
						found[name] = true
					}
				}
			case "type":
				if tok.Data == "script" && strings.Contains(strings.ToLower(a.Val), "ld+json") {
					isLD = true
				}
			}
		}
		if isLD && tt == html.StartTagToken {
			if z.Next() == html.TextToken {
				collectJSONLDTypes([]byte(z.Token().Data), found)
			}
		}
	}
	if len(found) == 0 {
		return nil
	}
	out := make([]string, 0, len(found))
	for t := range found {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func schemaName(raw string) string {
	raw = strings.TrimSpace(raw)
	for _, prefix := range []string{"http://schema.org/", "https://schema.org/", "//schema.org/", "schema:"} {
		if strings.HasPrefix(raw, prefix) {
			return strings.TrimPrefix(raw, prefix)
		}
	}
	if raw != "" && !strings.Contains(raw, "/") && !strings.Contains(raw, ":") {
		return raw
	}
	return ""
}

func collectJSONLDTypes(data []byte, found map[string]bool) {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return
	}
	walkJSONLD(v, found, 0)
}

func walkJSONLD(v any, found map[string]bool, depth int) {
	if depth > 8 {
		return
	}
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			walkJSONLD(item, found, depth+1)
		}
	case map[string]any:
		switch t := x["@type"].(type) {
		case string:
			if name := schemaName(t); name != "" {
				found[name] = true
			}
		case []any:
			for _, item := range t {
				if s, ok := item.(string); ok {
					if name := schemaName(s); name != "" {
						found[name] = true
					}
				}
			}
		}
		for key, item := range x {
			if key == "@graph" || key == "potentialAction" || key == "action" || key == "reservationFor" || key == "partOfOrder" {
				walkJSONLD(item, found, depth+1)
			}
		}
	}
}
