package main

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	reTag  = regexp.MustCompile(`(^|\s)#(\p{L}[\p{L}\p{N}_:-]*)`)
	reDue  = regexp.MustCompile(`(^|\s)\^("[^"]+"|\S+)`)
	rePrio = regexp.MustCompile(`(^|\s)!([1-9])(\s|$)`)
	days   = map[string]time.Weekday{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
)

// parseDue understands the common part of Checkvist's smart syntax. Dates are
// stored as 2006/01/02, plus the special value ASAP. ok is false if unknown.
func parseDue(s string, today time.Time) (due string, ok bool) {
	s = strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimPrefix(strings.TrimSpace(s), "^"), `"`)))
	out := func(t time.Time) (string, bool) { return t.Format("2006/01/02"), true }
	switch s {
	case "", "none", "no":
		return "", true
	case "asap":
		return "ASAP", true
	case "today":
		return out(today)
	case "tomorrow", "tom":
		return out(today.AddDate(0, 0, 1))
	case "yesterday":
		return out(today.AddDate(0, 0, -1))
	case "next week":
		return out(today.AddDate(0, 0, 7))
	case "next month":
		return out(today.AddDate(0, 1, 0))
	}
	for _, f := range []string{"2006/1/2", "2006-1-2", "2.1.2006", "Jan 2 2006", "2 Jan 2006", "Jan 2, 2006"} {
		if t, err := time.Parse(f, s); err == nil {
			return out(t)
		}
	}
	// Without a year: the next time this date comes up.
	for _, f := range []string{"2.1.", "2.1", "Jan 2", "2 Jan"} {
		if t, err := time.Parse(f, s); err == nil {
			t = time.Date(today.Year(), t.Month(), t.Day(), 0, 0, 0, 0, today.Location())
			if t.Format("20060102") < today.Format("20060102") {
				t = t.AddDate(1, 0, 0)
			}
			return out(t)
		}
	}
	if len(s) >= 3 {
		if d, found := days[s[:3]]; found && strings.HasPrefix(strings.ToLower(d.String()), s) {
			n := (int(d) - int(today.Weekday()) + 7) % 7
			if n == 0 {
				n = 7
			}
			return out(today.AddDate(0, 0, n))
		}
	}
	if strings.HasPrefix(s, "+") {
		num, unit := strings.TrimSpace(s[1:]), byte('d')
		if num != "" && strings.IndexByte("dwmy", num[len(num)-1]) >= 0 {
			unit, num = num[len(num)-1], strings.TrimSpace(num[:len(num)-1])
		}
		if n, err := strconv.Atoi(num); err == nil && n >= 0 && n < 10000 {
			switch unit {
			case 'w':
				return out(today.AddDate(0, 0, 7*n))
			case 'm':
				return out(today.AddDate(0, n, 0))
			case 'y':
				return out(today.AddDate(n, 0, 0))
			}
			return out(today.AddDate(0, 0, n))
		}
	}
	return "", false
}

// smart takes #tags, ^due and !priority out of an item's text. Anything not
// understood stays in the text.
func smart(text string, today time.Time) (content string, tags []string, due *string, prio *int64) {
	content = reTag.ReplaceAllStringFunc(text, func(m string) string {
		g := reTag.FindStringSubmatch(m)
		tags = append(tags, g[2])
		return g[1]
	})
	content = reDue.ReplaceAllStringFunc(content, func(m string) string {
		g := reDue.FindStringSubmatch(m)
		d, ok := parseDue(g[2], today)
		if !ok {
			return m
		}
		due = &d
		return g[1]
	})
	content = rePrio.ReplaceAllStringFunc(content, func(m string) string {
		g := rePrio.FindStringSubmatch(m)
		n, _ := strconv.ParseInt(g[2], 10, 64)
		prio = &n
		return g[1]
	})
	if tags == nil && due == nil && prio == nil {
		return text, nil, nil, nil
	}
	lines := strings.Split(content, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.TrimSpace(strings.Join(lines, "\n")), tags, due, prio
}

type node struct {
	text string
	kids []*node
}

var reBullet = regexp.MustCompile(`^(?:[-*+•]\s+|\d+[.)]\s+)`)

// parseOutline turns indented text into a tree. mode: "" = one item per line,
// "singleItem" = all one item, anything else = items separated by empty lines.
func parseOutline(text, mode string) []*node {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if mode == "singleItem" {
		if t := strings.TrimSpace(text); t != "" {
			return []*node{{text: t}}
		}
		return nil
	}
	root := &node{}
	if mode != "" {
		for _, p := range regexp.MustCompile(`\n[ \t]*\n`).Split(text, -1) {
			if p = strings.TrimSpace(p); p != "" {
				root.kids = append(root.kids, &node{text: p})
			}
		}
		return root.kids
	}
	type level struct {
		indent int
		n      *node
	}
	stack := []level{{-1, root}}
	for _, line := range strings.Split(text, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		indent := 0
		for _, r := range line {
			if r == '\t' {
				indent += 4
			} else if r == ' ' {
				indent++
			} else {
				break
			}
		}
		for stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		n := &node{text: reBullet.ReplaceAllString(t, "")}
		p := stack[len(stack)-1].n
		p.kids = append(p.kids, n)
		stack = append(stack, level{indent, n})
	}
	return root.kids
}
