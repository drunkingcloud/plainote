package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	anchorCommentRe = regexp.MustCompile(`<!--\s*(id:[0-9a-fA-F]{8,32}(?:\s+[a-zA-Z]+:[^\s]+)*)\s*-->\s*$`)
	dayFileRe       = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\.md$`)
	trashRe         = regexp.MustCompile(`\s*#trash\((\d{4}-\d{2}-\d{2})\)`)
	refLineRe       = regexp.MustCompile(`^>\s*↩\s*(.*?)\s*(?:<!--\s*ref:([0-9a-fA-F]{8,32})\s*-->)?\s*$`)
	commentRe       = regexp.MustCompile(`<!--.*?-->`)
	tagTokenRe      = regexp.MustCompile(`^([\p{L}\p{N}_\-]+)`)
)

func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func NewVaultID() string {
	return NewID()
}

func NewDeviceID(prefix string) string {
	b := make([]byte, 2)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func IsDayFile(name string) bool {
	return dayFileRe.MatchString(name)
}

func SHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func isFenceLine(trimmed string) (bool, byte) {
	if strings.HasPrefix(trimmed, "```") {
		return true, '`'
	}
	if strings.HasPrefix(trimmed, "~~~") {
		return true, '~'
	}
	return false, 0
}

func BodyText(text string) string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), ">") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func bodyWithoutCodeAndQuotes(text string) string {
	var lines []string
	inFence := false
	var fenceChar byte
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if ok, ch := isFenceLine(trimmed); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
			}
			continue
		}
		if inFence || strings.HasPrefix(trimmed, ">") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func ExtractTags(text string) []string {
	clean := bodyWithoutCodeAndQuotes(text)
	clean = trashRe.ReplaceAllString(clean, "")
	seen := map[string]bool{}
	var tags []string
	for _, line := range strings.Split(clean, "\n") {
		runes := []rune(line)
		for i := 0; i < len(runes); i++ {
			if runes[i] != '#' {
				continue
			}
			if i > 0 && !unicode.IsSpace(runes[i-1]) {
				continue
			}
			rest := string(runes[i+1:])
			m := tagTokenRe.FindStringSubmatch(rest)
			if m == nil {
				continue
			}
			tag := m[1]
			if tag == "trash" {
				continue
			}
			if !seen[tag] {
				seen[tag] = true
				tags = append(tags, tag)
			}
		}
	}
	if tags == nil {
		return []string{}
	}
	return tags
}

func NormalizeForRef(s string) string {
	s = BodyText(s)
	s = trashRe.ReplaceAllString(s, "")
	s = commentRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "**", "")
	return strings.Join(strings.Fields(s), " ")
}

func MakeSnapshot(text string) string {
	s := NormalizeForRef(text)
	r := []rune(s)
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

func MessageContentHash(m Message) string {
	h := sha256.Sum256([]byte(strings.TrimSpace(m.Text) + "\x00" + m.Side))
	return hex.EncodeToString(h[:12])
}

func Enrich(m *Message) {
	body := bodyWithoutCodeAndQuotes(m.Text)
	if tm := trashRe.FindStringSubmatch(body); tm != nil {
		m.Trashed = true
		m.TrashDate = tm[1]
	} else {
		m.Trashed = false
		m.TrashDate = ""
	}

	m.RefID, m.RefSnapshot = "", ""
	for _, line := range strings.Split(m.Text, "\n") {
		if mm := refLineRe.FindStringSubmatch(strings.TrimSpace(line)); mm != nil {
			m.RefSnapshot = mm[1]
			m.RefID = mm[2]
			break
		}
	}

	m.Todo = -1
	for _, line := range strings.Split(body, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "- [ ]") {
			m.Todo = 0
		} else if strings.HasPrefix(t, "- [x]") || strings.HasPrefix(t, "- [X]") {
			if m.Todo != 0 {
				m.Todo = 1
			}
		}
	}
	m.Tags = ExtractTags(m.Text)
}

func AnnotateRefs(all []Message) {
	byID := make(map[string]*Message, len(all))
	counts := make(map[string]int, len(all))
	for i := range all {
		byID[all[i].ID] = &all[i]
		if all[i].RefID != "" && all[i].RefID != all[i].ID {
			counts[all[i].RefID]++
		}
	}
	for i := range all {
		all[i].RefCount = counts[all[i].ID]
		if all[i].RefID == "" {
			all[i].RefState = ""
			continue
		}
		if all[i].RefID == all[i].ID {
			all[i].RefState = "ok"
			continue
		}
		target, ok := byID[all[i].RefID]
		switch {
		case !ok:
			all[i].RefState = "missing"
		case target.Trashed:
			all[i].RefState = "trashed"
		default:
			snap := strings.TrimSuffix(NormalizeForRef(all[i].RefSnapshot), "…")
			if snap == "" || strings.HasPrefix(NormalizeForRef(target.Text), snap) {
				all[i].RefState = "ok"
			} else {
				all[i].RefState = "edited"
			}
		}
	}
}

func parseAnchorKV(kvStr string) (id string, ts int64, mtime int64, dev string, side string) {
	for _, tok := range strings.Fields(kvStr) {
		k, v, ok := strings.Cut(tok, ":")
		if !ok {
			continue
		}
		switch k {
		case "id":
			id = strings.ToLower(v)
		case "ts":
			ts, _ = strconv.ParseInt(v, 10, 64)
		case "m", "mtime":
			mtime, _ = strconv.ParseInt(v, 10, 64)
		case "dev":
			dev = v
		case "side":
			if v == "l" || v == "r" {
				side = v
			}
		}
	}
	return
}

func ParseDay(date, content string) []Segment {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	var segs []Segment
	var buf []string
	inFence := false
	var fenceChar byte

	flushPlain := func() {
		if len(buf) > 0 {
			segs = append(segs, Segment{Raw: strings.Join(buf, "\n")})
			buf = nil
		}
	}

	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if ok, ch := isFenceLine(trimmed); ok {
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
			}
			buf = append(buf, line)
			continue
		}

		if !inFence {
			if m := anchorCommentRe.FindStringSubmatchIndex(line); m != nil {
				kvStr := line[m[2]:m[3]]
				id, ts, mtime, dev, side := parseAnchorKV(kvStr)

				textLines := append(append([]string{}, buf...), strings.TrimRight(line[:m[0]], " "))
				buf = nil
				for len(textLines) > 0 && strings.TrimSpace(textLines[0]) == "" {
					textLines = textLines[1:]
				}
				for len(textLines) > 0 && strings.TrimSpace(textLines[len(textLines)-1]) == "" {
					textLines = textLines[:len(textLines)-1]
				}
				var head []string
				for len(textLines) > 0 && strings.TrimSpace(textLines[0]) == "# "+date {
					head = append(head, textLines[0])
					textLines = textLines[1:]
					for len(textLines) > 0 && strings.TrimSpace(textLines[0]) == "" {
						textLines = textLines[1:]
					}
				}
				if len(head) > 0 {
					segs = append(segs, Segment{Raw: strings.Join(head, "\n")})
				}
				msg := &Message{
					ID:    id,
					Date:  date,
					TS:    ts,
					MTime: mtime,
					Dev:   dev,
					Side:  side,
					Text:  strings.Join(textLines, "\n"),
				}
				Enrich(msg)
				segs = append(segs, Segment{Raw: Serialize(msg), Msg: msg})
				continue
			}
		}
		buf = append(buf, line)
	}
	flushPlain()

	out := segs[:0]
	for _, s := range segs {
		if s.Msg != nil || strings.TrimSpace(s.Raw) != "" {
			out = append(out, s)
		}
	}
	return out
}

func Serialize(m *Message) string {
	var kv []string
	kv = append(kv, "id:"+m.ID)
	kv = append(kv, fmt.Sprintf("ts:%d", m.TS))
	if m.MTime > 0 && m.MTime != m.TS {
		kv = append(kv, fmt.Sprintf("m:%d", m.MTime))
	}
	if m.Dev != "" {
		kv = append(kv, "dev:"+m.Dev)
	}
	if m.Side == "l" || m.Side == "r" {
		kv = append(kv, "side:"+m.Side)
	}
	text := strings.TrimRight(m.Text, " \n")
	if text == "" {
		return fmt.Sprintf("<!-- %s -->", strings.Join(kv, " "))
	}
	return fmt.Sprintf("%s <!-- %s -->", text, strings.Join(kv, " "))
}

func RenderDay(date string, segs []Segment) string {
	var parts []string
	hasHead := false
	for _, s := range segs {
		if s.Msg == nil && strings.HasPrefix(strings.TrimSpace(s.Raw), "# ") {
			hasHead = true
		}
		parts = append(parts, strings.Trim(s.Raw, "\n"))
	}
	if !hasHead {
		parts = append([]string{"# " + date}, parts...)
	}
	return strings.Join(parts, "\n\n") + "\n"
}
