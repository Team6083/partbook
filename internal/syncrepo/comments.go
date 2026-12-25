package syncrepo

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"go.yaml.in/yaml/v3"
)

// YAML reads "Screw #8-32" as "Screw" and a comment, so text can get lost
// without a word. cutText reports the comments of a file that look like text: a
// "#" with no space after it that
//
//   - follows something else on its line, or
//   - is on a line of its own, where the text of an unquoted value would go on
//     or inside [] or {}.
//
// yaml.Node has comments too, but attaches them to different nodes depending on
// the syntax and does not say where they start.
func cutText(data []byte, doc *yaml.Node) []fieldError {
	s := &source{lines: splitLines(data)}
	s.mask(doc, -1)
	var errs []fieldError
	for i := range s.lines {
		if col := s.comment(i); col >= 0 && !s.blankBefore(i, col) && s.looksLikeText(i, col) {
			errs = append(errs, s.cut(i, col))
		}
	}
	errs = s.continued(doc, errs)
	slices.SortStableFunc(errs, func(a, b fieldError) int { return cmp.Compare(a.line, b.line) })
	return errs
}

// source is the text of a file. The text of scalars is overwritten by mask, so
// that what is left of "#" starts a comment, unless it is part of a name such as
// that of an anchor.
type source struct{ lines [][]rune }

// quoted overwrites quoted text, and any other rune the rest: a "#" right after
// a quote starts a comment, but one in unquoted text does not.
const quoted = '\x01'

func (s *source) cut(line, col int) fieldError {
	return fieldError{line: line + 1, message: fmt.Sprintf(
		"%q was read as a comment and cut off: put the text in quotes, or write a space after # if it is a comment",
		strings.TrimSpace(string(s.lines[line][col:])))}
}

// comment is the column where the comment of a line starts, or -1.
func (s *source) comment(line int) int {
	for i, r := range s.lines[line] {
		if r == '#' && (i == 0 || strings.ContainsRune(" \t[]{},:"+string(quoted), s.lines[line][i-1])) {
			return i
		}
	}
	return -1
}

func (s *source) looksLikeText(line, col int) bool {
	rest := s.lines[line][col+1:]
	return len(rest) > 0 && !blank(rest[0])
}

// indent is the column of the first character that is not blank, or -1.
func (s *source) indent(line int) int {
	for i, r := range s.lines[line] {
		if !blank(r) {
			return i
		}
	}
	return -1
}

func (s *source) blankBefore(line, col int) bool { return s.indent(line) == col }

// continued adds the comments on lines of their own that stand where an
// unquoted value of a block mapping or list would go on.
func (s *source) continued(n *yaml.Node, errs []fieldError) []fieldError {
	if n.Style&yaml.FlowStyle != 0 {
		return append(errs, s.inFlow(n)...)
	}
	for i, c := range n.Content {
		var line, col int // of the key or dash, from 0
		if n.Kind == yaml.MappingNode {
			if i%2 == 0 {
				continue // a key
			}
			line, col = s.key(n.Content[i-1])
		} else {
			// The value may start on a line below its dash.
			col, line = s.dash(n), c.Line-1
			for line > 0 && (line >= len(s.lines) || col >= len(s.lines[line]) ||
				s.lines[line][col] != '-' || s.indent(line) > col) {
				line--
			}
		}
		switch {
		case c.Kind != yaml.ScalarNode:
			errs = s.continued(c, errs)
		case n.Kind != yaml.DocumentNode && c.Style&^yaml.TaggedStyle == 0:
			if line, col := s.after(c, line, col); line >= 0 {
				errs = append(errs, s.cut(line, col))
			}
		}
	}
	return errs
}

// inFlow finds the comments that look like text on lines of their own between
// the brackets of n.
func (s *source) inFlow(n *yaml.Node) (errs []fieldError) {
	c := cursor{s.lines, n.Line - 1, n.Column - 1}
	c.properties()
	for depth := 0; c.line < len(s.lines); c.line, c.col = c.line+1, 0 {
		end := s.comment(c.line)
		if end >= 0 && end == s.indent(c.line) && s.lostText(c.line, end) {
			errs = append(errs, s.cut(c.line, end))
		}
		for ; c.peek() != 0 && c.col != end; c.col++ {
			switch c.peek() {
			case '[', '{':
				depth++
			case ']', '}':
				if depth--; depth == 0 {
					return errs
				}
			}
		}
	}
	return errs
}

// key is the line and column that the value of a key of a block mapping is
// indented against: those of the key, or of the ":" below "? key".
func (s *source) key(key *yaml.Node) (line, col int) {
	line, col = key.Line-1, key.Column-1
	if line >= len(s.lines) || col > len(s.lines[line]) {
		return line, col
	}
	before := strings.TrimRight(string(s.lines[line][:col]), " \t")
	if !strings.HasSuffix(before, "?") {
		return line, col
	}
	col = len([]rune(before)) - 1
	for i := line + 1; i < len(s.lines); i++ {
		if s.indent(i) == col && s.lines[i][col] == ':' {
			return i, col
		}
	}
	return line, col
}

// after finds a comment that looks like text on a line of its own, where the
// text of the unquoted value val could stand or go on. line and col are those
// of its key or dash.
func (s *source) after(val *yaml.Node, line, col int) (int, int) {
	first := len(s.lines) // the line where the text starts, if there is any
	if val.Value != "" {
		c := cursor{s.lines, val.Line - 1, val.Column - 1}
		c.properties()
		first = c.line
	}
	for i := line; i < len(s.lines); i++ {
		at := s.indent(i)
		if at < 0 {
			continue
		}
		c := s.comment(i)
		if i > line && at <= col && c != at {
			break // the next field or item
		}
		if c < 0 {
			continue
		}
		if c == at && at > col && s.lostText(i, c) {
			return i, c
		}
		if i >= first {
			break // the comment ended the value
		}
	}
	return -1, -1
}

// lostText tells whether a comment on a line of its own looks like text.
func (s *source) lostText(line, col int) bool {
	return s.looksLikeText(line, col) && !commentedOut.MatchString(string(s.lines[line][col:]))
}

// commentedOut matches a list item or a field that was commented out.
var commentedOut = regexp.MustCompile(`^#(-|[A-Za-z]+:)([ \t]|$)`)

// dash is the column of the dashes of a block list, which n.Column is not if
// the list has an anchor.
func (s *source) dash(n *yaml.Node) int {
	c := cursor{s.lines, n.Line - 1, n.Column - 1}
	c.properties()
	return c.col
}

// mask overwrites the text of the scalars in and below n. indent
// is the column of the key or list that n belongs to.
func (s *source) mask(n *yaml.Node, indent int) {
	switch {
	case n.Kind == yaml.MappingNode:
		for i, c := range n.Content {
			_, col := s.key(n.Content[i&^1])
			s.mask(c, col)
		}
	case n.Kind == yaml.SequenceNode:
		dash := s.dash(n)
		for _, c := range n.Content {
			s.mask(c, dash)
		}
	case n.Kind == yaml.DocumentNode:
		for _, c := range n.Content {
			s.mask(c, -1)
		}
	case n.Kind != yaml.ScalarNode: // an alias
	case n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0:
		c := cursor{s.lines, n.Line - 1, n.Column - 1}
		c.properties()
		c.maskQuoted()
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		c := cursor{s.lines, n.Line - 1, n.Column - 1}
		c.properties()
		s.maskBlock(c, indent)
	case n.Value != "":
		c := cursor{s.lines, n.Line - 1, n.Column - 1}
		c.properties()
		c.maskPlain(n.Value)
	}
}

// maskBlock overwrites the lines of the block scalar whose "|" or ">" is at c.
func (s *source) maskBlock(c cursor, indent int) {
	width := -1 // the indentation of the text
	for c.col++; c.peek() != 0 && strings.ContainsRune("+-123456789", c.peek()); c.col++ {
		if r := c.peek(); r >= '1' {
			width = max(indent, 0) + int(r-'0')
		}
	}
	s.lines[c.line][c.col-1] = quoted // a "#" may follow at once
	for i := c.line + 1; i < len(s.lines); i++ {
		at := s.indent(i)
		if at < 0 {
			continue
		}
		if width < 0 {
			if width = at; at <= indent {
				return // no text at all
			}
		}
		if at < width {
			return
		}
		for j := range s.lines[i] {
			s.lines[i][j] = 'x'
		}
	}
}

// cursor is a place in the lines of a file.
type cursor struct {
	lines     [][]rune
	line, col int // from 0
}

// peek is the character at the cursor, or 0 at the end of a line.
func (c *cursor) peek() rune {
	if c.line < len(c.lines) && c.col < len(c.lines[c.line]) {
		return c.lines[c.line][c.col]
	}
	return 0
}

// skip moves over blanks, line ends and comments.
func (c *cursor) skip() {
	for c.line < len(c.lines) {
		switch r := c.peek(); {
		case c.col >= len(c.lines[c.line]), r == '#':
			c.line, c.col = c.line+1, 0
		case blank(r):
			c.col++
		default:
			return
		}
	}
}

// properties moves over the anchor and the tag of a node.
func (c *cursor) properties() {
	for c.peek() == '&' || c.peek() == '!' {
		for r := c.peek(); r != 0 && !blank(r); r = c.peek() {
			c.col++
		}
		c.skip()
	}
}

// maskPlain overwrites the unquoted text at the cursor. Line folding only
// changes its blanks, so only the rest is compared.
func (c *cursor) maskPlain(text string) {
	for _, r := range text {
		if strings.ContainsRune(" \t\r\n\u0085\u2028\u2029", r) {
			continue
		}
		for c.line < len(c.lines) && (c.peek() == 0 || blank(c.peek())) {
			if c.col++; c.col >= len(c.lines[c.line]) {
				c.line, c.col = c.line+1, 0
			}
		}
		if c.peek() != r {
			return
		}
		c.lines[c.line][c.col] = 'x'
		c.col++
	}
}

// maskQuoted overwrites the quoted text at the cursor, its quotes included.
func (c *cursor) maskQuoted() {
	quote := c.peek()
	if quote != '"' && quote != '\'' {
		return
	}
	put := func() {
		if c.peek() != 0 {
			c.lines[c.line][c.col] = quoted
		}
		c.col++
	}
	put()
	for c.line < len(c.lines) {
		if c.col >= len(c.lines[c.line]) {
			c.line, c.col = c.line+1, 0
			continue
		}
		r := c.peek()
		put()
		switch {
		case r == '\\' && quote == '"' && c.col < len(c.lines[c.line]):
			put()
		case r == quote && quote == '\'' && c.peek() == quote:
			put()
		case r == quote:
			return
		}
	}
}

func blank(r rune) bool { return r == ' ' || r == '\t' }

// splitLines splits data where the YAML library does, so that its line and
// column numbers can be used.
func splitLines(data []byte) [][]rune {
	text := []rune(string(data))
	// The library reads UTF-16 with a byte order mark too.
	if len(data) >= 2 && (data[0] == 0xff && data[1] == 0xfe || data[0] == 0xfe && data[1] == 0xff) {
		units := make([]uint16, len(data)/2-1)
		for i := range units {
			hi, lo := data[2*i+2], data[2*i+3]
			if data[0] == 0xff {
				hi, lo = lo, hi
			}
			units[i] = uint16(hi)<<8 | uint16(lo)
		}
		text = utf16.Decode(units)
	}
	if len(text) > 0 && text[0] == '\ufeff' {
		text = text[1:]
	}
	var lines [][]rune
	start := 0
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '\r', '\n', '\u0085', '\u2028', '\u2029':
			lines = append(lines, text[start:i])
			if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	return append(lines, text[start:])
}
