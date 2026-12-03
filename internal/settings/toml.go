package settings

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DecodeError represents a syntax error encountered when parsing a TOML file.
type DecodeError struct {
	Line int
	Msg  string
}

func (e *DecodeError) Error() string {
	return fmt.Sprintf("line %d: %s", e.Line, e.Msg)
}

// ParseTOML parses a TOML document into a map using only the Go standard library.
// Root-level keys are stored directly (e.g. "mode"); keys under [section] headers
// are stored under "section.key" so root-level lookups ignore nested tables.
func ParseTOML(input string) (map[string]any, error) {
	p := &tomlParser{
		src:  strings.ReplaceAll(input, "\r\n", "\n"),
		line: 1,
		out:  make(map[string]any),
	}
	if err := p.parse(); err != nil {
		return nil, err
	}
	return p.out, nil
}

type tomlParser struct {
	src    string
	pos    int
	line   int
	prefix string
	out    map[string]any
}

func (p *tomlParser) errf(format string, args ...any) error {
	return &DecodeError{Line: p.line, Msg: fmt.Sprintf(format, args...)}
}

func (p *tomlParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *tomlParser) peek() byte {
	if p.eof() {
		return 0
	}
	return p.src[p.pos]
}

func (p *tomlParser) advance(n int) {
	for i := 0; i < n && p.pos < len(p.src); i++ {
		if p.src[p.pos] == '\n' {
			p.line++
		}
		p.pos++
	}
}

func (p *tomlParser) skipSpaces() {
	for !p.eof() {
		c := p.peek()
		if c == ' ' || c == '\t' {
			p.pos++
		} else {
			break
		}
	}
}

func (p *tomlParser) skipCommentAndSpaces() {
	p.skipSpaces()
	if !p.eof() && p.peek() == '#' {
		for !p.eof() && p.peek() != '\n' {
			p.pos++
		}
	}
}

func (p *tomlParser) expectLineEnd() error {
	p.skipCommentAndSpaces()
	if p.eof() {
		return nil
	}
	if p.peek() == '\n' {
		p.advance(1)
		return nil
	}
	return p.errf("unexpected character %q after value", p.peek())
}

func (p *tomlParser) parse() error {
	// Strip UTF-8 BOM if present.
	if strings.HasPrefix(p.src, "\xef\xbb\xbf") {
		p.pos = 3
	}
	for !p.eof() {
		p.skipCommentAndSpaces()
		if p.eof() {
			break
		}
		if p.peek() == '\n' {
			p.advance(1)
			continue
		}
		if p.peek() == '[' {
			if err := p.parseTableHeader(); err != nil {
				return err
			}
			continue
		}
		if err := p.parseKeyValue(); err != nil {
			return err
		}
	}
	return nil
}

func (p *tomlParser) parseTableHeader() error {
	isArrayTable := strings.HasPrefix(p.src[p.pos:], "[[")
	if isArrayTable {
		p.advance(2)
	} else {
		p.advance(1)
	}
	p.skipSpaces()
	key, err := p.parseDottedKey()
	if err != nil {
		return err
	}
	p.skipSpaces()
	if isArrayTable {
		if !strings.HasPrefix(p.src[p.pos:], "]]") {
			return p.errf("unclosed array table header")
		}
		p.advance(2)
	} else {
		if p.eof() || p.peek() != ']' {
			return p.errf("unclosed table header")
		}
		p.advance(1)
	}
	p.prefix = key
	return p.expectLineEnd()
}

func (p *tomlParser) parseDottedKey() (string, error) {
	var parts []string
	for {
		p.skipSpaces()
		part, err := p.parseSimpleKey()
		if err != nil {
			return "", err
		}
		parts = append(parts, part)
		p.skipSpaces()
		if !p.eof() && p.peek() == '.' {
			p.advance(1)
			continue
		}
		break
	}
	return strings.Join(parts, "."), nil
}

func (p *tomlParser) parseSimpleKey() (string, error) {
	if p.eof() {
		return "", p.errf("expected key, got EOF")
	}
	switch p.peek() {
	case '"':
		return p.parseBasicString()
	case '\'':
		return p.parseLiteralString()
	default:
		start := p.pos
		for !p.eof() {
			c := p.peek()
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
				p.pos++
			} else {
				break
			}
		}
		if p.pos == start {
			return "", p.errf("invalid key starting with %q", p.peek())
		}
		return p.src[start:p.pos], nil
	}
}

func (p *tomlParser) parseKeyValue() error {
	key, err := p.parseDottedKey()
	if err != nil {
		return err
	}
	p.skipSpaces()
	if p.eof() || p.peek() != '=' {
		return p.errf("expected '=' after key %q", key)
	}
	p.advance(1)
	p.skipSpaces()
	if p.eof() || p.peek() == '\n' || p.peek() == '#' {
		return p.errf("missing value for key %q", key)
	}
	val, err := p.parseValue()
	if err != nil {
		return err
	}
	fullKey := key
	if p.prefix != "" {
		fullKey = p.prefix + "." + key
	}
	if _, exists := p.out[fullKey]; exists {
		return p.errf("duplicate key %q", fullKey)
	}
	p.out[fullKey] = val
	return p.expectLineEnd()
}

func (p *tomlParser) parseValue() (any, error) {
	if p.eof() {
		return nil, p.errf("unexpected EOF while parsing value")
	}
	if strings.HasPrefix(p.src[p.pos:], `"""`) {
		return p.parseMultilineBasicString()
	}
	if strings.HasPrefix(p.src[p.pos:], `'''`) {
		return p.parseMultilineLiteralString()
	}
	switch p.peek() {
	case '"':
		return p.parseBasicString()
	case '\'':
		return p.parseLiteralString()
	case '[':
		return p.parseArray()
	default:
		return p.parseScalar()
	}
}

func (p *tomlParser) parseBasicString() (string, error) {
	p.advance(1) //opening '"'
	var b strings.Builder
	for !p.eof() {
		c := p.peek()
		if c == '"' {
			p.advance(1)
			return b.String(), nil
		}
		if c == '\n' {
			return "", p.errf("unterminated basic string")
		}
		if c == '\\' {
			p.advance(1)
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
			continue
		}
		r, width := utf8.DecodeRuneInString(p.src[p.pos:])
		b.WriteRune(r)
		p.pos += width
	}
	return "", p.errf("unterminated basic string")
}

func (p *tomlParser) parseMultilineBasicString() (string, error) {
	p.advance(3)
	if !p.eof() && p.peek() == '\n' {
		p.advance(1)
	}
	var b strings.Builder
	for !p.eof() {
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			p.advance(3)
			return b.String(), nil
		}
		if p.peek() == '\\' {
			p.advance(1)
			if !p.eof() && (p.peek() == '\n' || p.peek() == ' ' || p.peek() == '\t') {
				for !p.eof() && (p.peek() == ' ' || p.peek() == '\t' || p.peek() == '\n') {
					p.advance(1)
				}
				continue
			}
			r, err := p.parseEscape()
			if err != nil {
				return "", err
			}
			b.WriteRune(r)
			continue
		}
		r, width := utf8.DecodeRuneInString(p.src[p.pos:])
		if r == '\n' {
			p.line++
		}
		b.WriteRune(r)
		p.pos += width
	}
	return "", p.errf("unterminated multiline basic string")
}

func (p *tomlParser) parseEscape() (rune, error) {
	if p.eof() {
		return 0, p.errf("unterminated escape sequence")
	}
	c := p.peek()
	p.advance(1)
	switch c {
	case 'b':
		return '\b', nil
	case 't':
		return '\t', nil
	case 'n':
		return '\n', nil
	case 'f':
		return '\f', nil
	case 'r':
		return '\r', nil
	case '"':
		return '"', nil
	case '\\':
		return '\\', nil
	case 'u':
		return p.parseHexRune(4)
	case 'U':
		return p.parseHexRune(8)
	default:
		return 0, p.errf("invalid escape sequence \\%c", c)
	}
}

func (p *tomlParser) parseHexRune(digits int) (rune, error) {
	if p.pos+digits > len(p.src) {
		return 0, p.errf("incomplete unicode escape")
	}
	hexStr := p.src[p.pos : p.pos+digits]
	val, err := strconv.ParseUint(hexStr, 16, 32)
	if err != nil || !utf8.ValidRune(rune(val)) {
		return 0, p.errf("invalid unicode escape %q", hexStr)
	}
	p.pos += digits
	return rune(val), nil
}

func (p *tomlParser) parseLiteralString() (string, error) {
	p.advance(1) // opening '\''
	start := p.pos
	for !p.eof() {
		c := p.peek()
		if c == '\'' {
			s := p.src[start:p.pos]
			p.advance(1)
			return s, nil
		}
		if c == '\n' {
			return "", p.errf("unterminated literal string")
		}
		p.pos++
	}
	return "", p.errf("unterminated literal string")
}

func (p *tomlParser) parseMultilineLiteralString() (string, error) {
	p.advance(3)
	if !p.eof() && p.peek() == '\n' {
		p.advance(1)
	}
	start := p.pos
	for !p.eof() {
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			s := p.src[start:p.pos]
			p.advance(3)
			return s, nil
		}
		p.advance(1)
	}
	return "", p.errf("unterminated multiline literal string")
}

func (p *tomlParser) parseArray() ([]any, error) {
	p.advance(1) // '['
	var items []any
	for {
		p.skipWhitespaceAndCommentsMulti()
		if p.eof() {
			return nil, p.errf("unterminated array")
		}
		if p.peek() == ']' {
			p.advance(1)
			return items, nil
		}
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		items = append(items, v)
		p.skipWhitespaceAndCommentsMulti()
		if !p.eof() && p.peek() == ',' {
			p.advance(1)
			continue
		}
		if !p.eof() && p.peek() == ']' {
			p.advance(1)
			return items, nil
		}
		return nil, p.errf("expected ',' or ']' in array")
	}
}

func (p *tomlParser) skipWhitespaceAndCommentsMulti() {
	for !p.eof() {
		c := p.peek()
		if c == ' ' || c == '\t' || c == '\n' {
			p.advance(1)
			continue
		}
		if c == '#' {
			for !p.eof() && p.peek() != '\n' {
				p.pos++
			}
			continue
		}
		break
	}
}

func (p *tomlParser) parseScalar() (any, error) {
	start := p.pos
	for !p.eof() {
		c := p.peek()
		if c == ' ' || c == '\t' || c == '\n' || c == '#' || c == ',' || c == ']' {
			break
		}
		p.pos++
	}
	raw := p.src[start:p.pos]
	if raw == "" {
		return nil, p.errf("expected scalar value")
	}
	if raw == "true" {
		return true, nil
	}
	if raw == "false" {
		return false, nil
	}
	cleaned := strings.ReplaceAll(raw, "_", "")
	if i, err := strconv.ParseInt(cleaned, 0, 64); err == nil {
		return i, nil
	}
	if f, err := strconv.ParseFloat(cleaned, 64); err == nil {
		return f, nil
	}
	return nil, p.errf("invalid TOML value %q", raw)
}
