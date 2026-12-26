package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// editConfig returns src changed from the servers in before to those in after.
// Only the blocks of servers that differ are touched: comments, order and layout
// of the rest stay. It returns an error, and no text, if the result would not
// read back as after.
func editConfig(src string, before, after *Config) (string, error) {
	eol := "\n"
	if strings.Contains(src, "\r\n") {
		eol = "\r\n"
	}
	block := func(name string) string {
		text := strings.TrimSuffix(formatMCPBlock(after.MCPs[name]), "\n\n")
		return strings.ReplaceAll(text, "\n", eol)
	}

	errByHand := fmt.Errorf("this change cannot be made without disturbing the rest of the file; nothing was written, please edit it by hand")
	out := src
	seen := map[string]bool{}
	// From the end to the start, so that the offsets of the earlier nodes hold.
	for _, node := range slices.Backward(nodeSpans(src)) {
		// An unreadable part cannot be a server of before; the check below decides.
		parsed, err := ParseKDLConfig(src[node.start:node.end]+"\n", SourceProject)
		if err != nil || len(parsed.MCPs) != 1 {
			continue
		}
		for name := range parsed.MCPs {
			if _, listed := before.MCPs[name]; !listed {
				continue
			}
			// The parser refuses two servers of one name, so it leaves out one of these.
			if seen[name] {
				return "", errByHand
			}
			seen[name] = true
			if _, kept := after.MCPs[name]; !kept {
				start, end := removalSpan(out, node)
				out = out[:start] + out[end:]
			} else if !sameMCP(before.MCPs[name], after.MCPs[name]) {
				out = out[:node.start] + block(name) + out[node.end:]
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(after.MCPs)) {
		if _, listed := before.MCPs[name]; listed {
			continue
		}
		if out != "" && !strings.HasSuffix(out, "\n") {
			out += eol
		}
		if out != "" && !strings.HasSuffix(out, eol+eol) {
			out += eol
		}
		out += block(name) + eol
	}

	written, err := ParseKDLConfig(out, SourceProject)
	if err != nil || !maps.EqualFunc(written.MCPs, after.MCPs, sameMCP) {
		return "", errByHand
	}
	return out, nil
}

// sameMCP reports whether two servers have the same settings. "command" is
// another name for "stdio".
func sameMCP(a, b MCPConfig) bool {
	for _, m := range []*MCPConfig{&a, &b} {
		if m.Type == "command" {
			m.Type = "stdio"
		}
	}
	return formatMCPBlock(a) == formatMCPBlock(b)
}

// removalSpan widens a node to what goes with it: the ";" behind it, and if it
// has its lines to itself, those lines with a comment behind the node and one
// of the blank lines around it. Comments above the node stay.
func removalSpan(src string, node nodeSpan) (start, end int) {
	start, end = node.start, node.end
	skipBlanks := func() {
		for end < len(src) && (src[end] == ' ' || src[end] == '\t') {
			end++
		}
	}
	skipBlanks()
	if end < len(src) && src[end] == ';' {
		end++
		skipBlanks()
	}

	lineStart := len(strings.TrimRight(src[:start], " \t"))
	if lineStart > 0 && src[lineStart-1] != '\n' {
		return start, end
	}
	if strings.HasPrefix(src[end:], "//") {
		end = lineEnd(src, end)
	}
	rest, ok := cutNewline(src[end:])
	if !ok && rest != "" {
		return start, end
	}
	start = lineStart
	if above := src[:start]; above == "" || strings.HasSuffix(above, "\n\n") || strings.HasSuffix(above, "\r\n\r\n") {
		rest, _ = cutNewline(rest)
	}
	return start, len(src) - len(rest)
}

func cutNewline(s string) (rest string, ok bool) {
	if rest, ok = strings.CutPrefix(s, "\r\n"); ok {
		return rest, true
	}
	return strings.CutPrefix(s, "\n")
}

// nodeSpan is a node's place in the source, from its name to the end of its
// last value or block. The ";" or newline that ends it is not included.
type nodeSpan struct{ start, end int }

// nodeSpans finds the top-level nodes of src, which must be valid KDL: the
// parser does not tell where a node stands. Nodes commented out with /- are
// left out.
func nodeSpans(src string) []nodeSpan {
	var spans []nodeSpan
	node := nodeSpan{start: -1}
	commentedOut := false // by a /-, which may stand lines before its node
	continued := false    // by a \, up to the next thing that is no comment or newline
	depth := 0
	finish := func() {
		if node.start < 0 {
			return
		}
		if !commentedOut {
			spans = append(spans, node)
		}
		node = nodeSpan{start: -1}
		commentedOut = false
	}

	inWord := false // the last character belongs to a bare word, where r" starts no raw string
	for i := 0; i < len(src); {
		c, size := utf8.DecodeRuneInString(src[i:])
		next := i + size
		content, word := true, false
		switch {
		case strings.HasPrefix(src[i:], "//"):
			next, content = lineEnd(src, i), false
		case strings.HasPrefix(src[i:], "/*"):
			next, content = blockCommentEnd(src, i), false
		case strings.HasPrefix(src[i:], "/-"):
			next = i + len("/-")
			if node.start < 0 {
				commentedOut, content = true, false
			}
		case c == '"':
			next = quotedEnd(src, i)
		case c == 'r' && !inWord && rawStringEnd(src, i) > 0:
			next = rawStringEnd(src, i)
		case isKDLNewline(c), c == ';':
			content = false
			if c == ';' {
				continued = false
			}
			if depth == 0 && !continued {
				finish()
			}
		case unicode.IsSpace(c), c == '\uFEFF':
			content = false
		case c == '{':
			depth++
		case c == '}':
			depth--
		default:
			word = !strings.ContainsRune(`=()<>[],\`, c)
		}
		if content {
			continued = c == '\\'
			if node.start < 0 {
				node.start = i
			}
			node.end = next
		}
		inWord = word
		i = next
	}
	finish()
	return spans
}

func isKDLNewline(c rune) bool {
	switch c {
	case '\r', '\n', '\u0085', '\u000c', '\u2028', '\u2029':
		return true
	}
	return false
}

// lineEnd returns the offset of the newline that ends the line of i.
func lineEnd(src string, i int) int {
	if n := strings.IndexFunc(src[i:], isKDLNewline); n >= 0 {
		return i + n
	}
	return len(src)
}

// blockCommentEnd returns the offset behind the comment that starts at i. Block
// comments nest in KDL.
func blockCommentEnd(src string, i int) int {
	depth := 0
	for i < len(src) {
		switch {
		case strings.HasPrefix(src[i:], "/*"):
			depth++
			i += 2
		case strings.HasPrefix(src[i:], "*/"):
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return i
}

// quotedEnd returns the offset behind the quoted string that starts at i.
func quotedEnd(src string, i int) int {
	for i++; i < len(src); i++ {
		switch src[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(src)
}

// rawStringEnd returns the offset behind the raw string (r"...", r#"..."#) that
// starts at i, or 0 if none starts there.
func rawStringEnd(src string, i int) int {
	body := strings.TrimLeft(src[i+1:], "#")
	hashes := src[i+1 : len(src)-len(body)]
	if !strings.HasPrefix(body, `"`) {
		return 0
	}
	closing := `"` + hashes
	start := len(src) - len(body) + 1
	if n := strings.Index(src[start:], closing); n >= 0 {
		return start + n + len(closing)
	}
	return len(src)
}
