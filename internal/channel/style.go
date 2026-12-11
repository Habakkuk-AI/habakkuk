package channel

import (
	"regexp"
	"strings"
)

// The dashes rewrite (config dashes: replace). Some owners never want an
// em dash, an en dash or a middle dot in what their agents send, and models
// write them anyway, so the gateway takes them out of every chat message
// on the way out: replies, deliveries, progress drafts, button prompts and
// file captions. Code spans and fenced blocks are sent as written.

var (
	// An en dash or em dash between two numbers is a range: 3–5 is "3 to 5".
	dashRange = regexp.MustCompile(`(\d)\s*[–—]\s*(\d)`)
	// A dash that opens a line is a list bullet.
	dashBullet = regexp.MustCompile(`(?m)^(\s*)[—–](\s+)`)
	// Any other em dash, en dash or spaced double hyphen joins two parts of
	// a sentence: a comma does the same job.
	dashJoin = regexp.MustCompile(`\s*[—–]+\s*|\s+--\s+`)
	// A middle dot between words separates items.
	dotJoin = regexp.MustCompile(`\s*·\s*`)
	// What the joins can leave behind.
	commaBeforeStop = regexp.MustCompile(`,\s*([,.;:!?)\]])`)
	commaAtEnd      = regexp.MustCompile(`(?m),[ \t]*$`)
	commaAtStart    = regexp.MustCompile(`(?m)^([ \t]*),\s*`)
	spaceBeforeComa = regexp.MustCompile(`[ \t]+,`)
)

// ReplaceDashes rewrites em dashes, en dashes, spaced double hyphens and
// middle dots out of chat markdown, leaving code alone.
func ReplaceDashes(md string) string {
	if !strings.ContainsAny(md, "—–·") && !strings.Contains(md, " -- ") {
		return md
	}
	var b strings.Builder
	for i, part := range splitCode(md) {
		if i%2 == 1 {
			b.WriteString(part) // code, as written
			continue
		}
		b.WriteString(replaceDashesText(part))
	}
	return b.String()
}

func replaceDashesText(s string) string {
	s = dashRange.ReplaceAllString(s, "$1 to $2")
	s = dashBullet.ReplaceAllString(s, "$1-$2")
	s = dashJoin.ReplaceAllString(s, ", ")
	s = dotJoin.ReplaceAllString(s, ", ")
	s = spaceBeforeComa.ReplaceAllString(s, ",")
	s = commaBeforeStop.ReplaceAllString(s, "$1")
	s = commaAtEnd.ReplaceAllString(s, "")
	s = commaAtStart.ReplaceAllString(s, "$1")
	return s
}

// splitCode cuts markdown into text and code, alternating: even indexes
// are text, odd ones are a fenced block or an inline code span with its
// backticks. An unclosed fence or backtick counts as text.
func splitCode(md string) []string {
	var parts []string
	text := 0
	for i := 0; i < len(md); {
		if md[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(md) && md[i+n] == '`' {
			n++
		}
		fence := strings.Repeat("`", n)
		end := strings.Index(md[i+n:], fence)
		if end < 0 {
			i += n
			continue
		}
		close := i + n + end + n
		parts = append(parts, md[text:i], md[i:close])
		text, i = close, close
	}
	return append(parts, md[text:])
}
