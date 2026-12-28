package codexaccount

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

var errInvalidTOML = errors.New("invalid TOML document")

// parseTOMLTopLevelKey validates the full TOML v1.0 document structure and
// extracts the top-level root value for targetKey (if present). Any syntax
// error, duplicate key, or unsupported construct fails closed with an error so
// AHA never silently bypasses a non-file cli_auth_credentials_store setting.
func parseTOMLTopLevelKey(content, targetKey string) (val any, found bool, err error) {
	if !utf8.ValidString(content) {
		return nil, false, errInvalidTOML
	}
	content = strings.TrimPrefix(content, "\uFEFF")
	p := &tomlParser{
		src:          content,
		root:         map[string]any{},
		explicitRoot: map[string]bool{},
		tables:       map[string]bool{},
	}
	p.current = p.root
	p.inRoot = true
	if err := p.parseDocument(); err != nil {
		return nil, false, err
	}
	v, ok := p.root[targetKey]
	return v, ok, nil
}

type tomlParser struct {
	src          string
	pos          int
	root         map[string]any
	current      map[string]any
	inRoot       bool
	explicitRoot map[string]bool
	tables       map[string]bool
}

func (p *tomlParser) eof() bool { return p.pos >= len(p.src) }

func (p *tomlParser) peek() byte {
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *tomlParser) skipWS() {
	for !p.eof() && (p.src[p.pos] == ' ' || p.src[p.pos] == '\t') {
		p.pos++
	}
}

func (p *tomlParser) skipWSAndNewlines() error {
	for !p.eof() {
		c := p.src[p.pos]
		switch c {
		case ' ', '\t', '\n':
			p.pos++
		case '\r':
			if p.pos+1 >= len(p.src) || p.src[p.pos+1] != '\n' {
				return errInvalidTOML
			}
			p.pos += 2
		case '#':
			if err := p.skipComment(); err != nil {
				return err
			}
		default:
			return nil
		}
	}
	return nil
}

func (p *tomlParser) skipComment() error {
	if p.peek() != '#' {
		return nil
	}
	p.pos++
	for !p.eof() {
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		if r == '\n' {
			return nil
		}
		if r == '\r' {
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
				return nil
			}
			return errInvalidTOML
		}
		if (r >= 0x00 && r <= 0x08) || (r >= 0x0A && r <= 0x1F) || r == 0x7F {
			return errInvalidTOML
		}
		p.pos += size
	}
	return nil
}

func (p *tomlParser) expectLineEnd() error {
	p.skipWS()
	if p.eof() {
		return nil
	}
	if p.peek() == '#' {
		if err := p.skipComment(); err != nil {
			return err
		}
	}
	if p.eof() {
		return nil
	}
	if p.peek() == '\n' {
		p.pos++
		return nil
	}
	if p.peek() == '\r' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
		p.pos += 2
		return nil
	}
	return errInvalidTOML
}

func (p *tomlParser) parseDocument() error {
	for {
		if err := p.skipWSAndNewlines(); err != nil {
			return err
		}
		if p.eof() {
			return nil
		}
		if p.peek() == '[' {
			if err := p.parseTableHeader(); err != nil {
				return err
			}
		} else {
			if err := p.parseKeyValue(p.current, p.inRoot); err != nil {
				return err
			}
		}
		if err := p.expectLineEnd(); err != nil {
			return err
		}
	}
}

func (p *tomlParser) parseTableHeader() error {
	p.pos++ // consume '['
	isArray := false
	if !p.eof() && p.peek() == '[' {
		isArray = true
		p.pos++
	}
	keys, err := p.parseDottedKey()
	if err != nil {
		return err
	}
	p.skipWS()
	if isArray {
		if p.pos+1 >= len(p.src) || p.src[p.pos] != ']' || p.src[p.pos+1] != ']' {
			return errInvalidTOML
		}
		p.pos += 2
	} else {
		if p.eof() || p.peek() != ']' {
			return errInvalidTOML
		}
		p.pos++
	}
	// If a top-level table redefines a root key that already holds a non-table
	// scalar value (e.g., [cli_auth_credentials_store]), reject as invalid TOML.
	if len(keys) > 0 {
		if existing, exists := p.root[keys[0]]; exists {
			if _, isMap := existing.(map[string]any); !isMap {
				return errInvalidTOML
			}
		}
	}
	p.inRoot = false
	p.current = map[string]any{}
	return nil
}

func (p *tomlParser) parseDottedKey() ([]string, error) {
	var keys []string
	for {
		p.skipWS()
		k, err := p.parseSimpleKey()
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
		p.skipWS()
		if !p.eof() && p.peek() == '.' {
			p.pos++
			continue
		}
		return keys, nil
	}
}

func (p *tomlParser) parseSimpleKey() (string, error) {
	if p.eof() {
		return "", errInvalidTOML
	}
	switch p.peek() {
	case '"':
		// Multi-line strings are NOT valid TOML keys.
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			return "", errInvalidTOML
		}
		return p.parseBasicString()
	case '\'':
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			return "", errInvalidTOML
		}
		return p.parseLiteralString()
	default:
		start := p.pos
		for !p.eof() && isTOMLBareKeyChar(p.src[p.pos]) {
			p.pos++
		}
		if p.pos == start {
			return "", errInvalidTOML
		}
		return p.src[start:p.pos], nil
	}
}

func isTOMLBareKeyChar(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

func (p *tomlParser) parseKeyValue(target map[string]any, isRoot bool) error {
	keys, err := p.parseDottedKey()
	if err != nil {
		return err
	}
	p.skipWS()
	if p.eof() || p.peek() != '=' {
		return errInvalidTOML
	}
	p.pos++
	p.skipWS()
	val, err := p.parseValue()
	if err != nil {
		return err
	}
	cur := target
	for i := 0; i < len(keys)-1; i++ {
		k := keys[i]
		next, exists := cur[k]
		if !exists {
			sub := map[string]any{}
			cur[k] = sub
			cur = sub
			continue
		}
		sub, ok := next.(map[string]any)
		if !ok {
			return errInvalidTOML
		}
		cur = sub
	}
	last := keys[len(keys)-1]
	if _, exists := cur[last]; exists {
		return errInvalidTOML
	}
	cur[last] = val
	if isRoot && len(keys) == 1 {
		p.explicitRoot[last] = true
	}
	return nil
}

func (p *tomlParser) parseValue() (any, error) {
	if p.eof() {
		return nil, errInvalidTOML
	}
	switch p.peek() {
	case '"':
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			return p.parseMultilineBasicString()
		}
		return p.parseBasicString()
	case '\'':
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			return p.parseMultilineLiteralString()
		}
		return p.parseLiteralString()
	case '[':
		return p.parseArray()
	case '{':
		return p.parseInlineTable()
	default:
		return p.parseBareValue()
	}
}

func (p *tomlParser) parseBasicString() (string, error) {
	if p.eof() || p.peek() != '"' {
		return "", errInvalidTOML
	}
	p.pos++
	var b strings.Builder
	for !p.eof() {
		c := p.src[p.pos]
		if c == '"' {
			p.pos++
			return b.String(), nil
		}
		if c == '\\' {
			p.pos++
			if err := p.parseEscape(&b, false); err != nil {
				return "", err
			}
			continue
		}
		if c == '\n' || c == '\r' || (c <= 0x08) || (c >= 0x0A && c <= 0x1F) || c == 0x7F {
			return "", errInvalidTOML
		}
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		b.WriteRune(r)
		p.pos += size
	}
	return "", errInvalidTOML
}

func (p *tomlParser) parseMultilineBasicString() (string, error) {
	if !strings.HasPrefix(p.src[p.pos:], `"""`) {
		return "", errInvalidTOML
	}
	p.pos += 3
	// Trim immediate newline after opening delimiter per TOML 1.0 spec.
	if !p.eof() && p.src[p.pos] == '\n' {
		p.pos++
	} else if p.pos+1 < len(p.src) && p.src[p.pos] == '\r' && p.src[p.pos+1] == '\n' {
		p.pos += 2
	}
	var b strings.Builder
	for !p.eof() {
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			// Up to two extra quotes may precede the closing delimiter (e.g. `""""""` -> `""` + close, max 5 total).
			quotes := 0
			for p.pos+quotes < len(p.src) && p.src[p.pos+quotes] == '"' {
				quotes++
			}
			if quotes > 5 {
				return "", errInvalidTOML
			}
			for i := 0; i < quotes-3; i++ {
				b.WriteByte('"')
			}
			p.pos += quotes
			return b.String(), nil
		}
		c := p.src[p.pos]
		if c == '\\' {
			p.pos++
			if err := p.parseEscape(&b, true); err != nil {
				return "", err
			}
			continue
		}
		if c == '\r' {
			if p.pos+1 >= len(p.src) || p.src[p.pos+1] != '\n' {
				return "", errInvalidTOML
			}
			b.WriteByte('\n')
			p.pos += 2
			continue
		}
		if c == '\n' || c == '\t' {
			b.WriteByte(c)
			p.pos++
			continue
		}
		if c <= 0x08 || (c >= 0x0B && c <= 0x1F) || c == 0x7F {
			return "", errInvalidTOML
		}
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		b.WriteRune(r)
		p.pos += size
	}
	return "", errInvalidTOML
}

func (p *tomlParser) parseEscape(b *strings.Builder, multiline bool) error {
	if p.eof() {
		return errInvalidTOML
	}
	c := p.src[p.pos]
	// Line-ending backslash in multi-line basic strings trims whitespace and newlines.
	if multiline && (c == ' ' || c == '\t' || c == '\n' || c == '\r') {
		seenNewline := false
		for !p.eof() {
			ch := p.src[p.pos]
			if ch == ' ' || ch == '\t' {
				p.pos++
			} else if ch == '\n' {
				seenNewline = true
				p.pos++
			} else if ch == '\r' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n' {
				seenNewline = true
				p.pos += 2
			} else {
				break
			}
		}
		if !seenNewline {
			return errInvalidTOML
		}
		return nil
	}
	p.pos++
	switch c {
	case 'b':
		b.WriteByte('\b')
	case 't':
		b.WriteByte('\t')
	case 'n':
		b.WriteByte('\n')
	case 'f':
		b.WriteByte('\f')
	case 'r':
		b.WriteByte('\r')
	case '"':
		b.WriteByte('"')
	case '\\':
		b.WriteByte('\\')
	case 'u', 'U':
		width := 4
		if c == 'U' {
			width = 8
		}
		if p.pos+width > len(p.src) {
			return errInvalidTOML
		}
		hexStr := p.src[p.pos : p.pos+width]
		p.pos += width
		code, err := strconv.ParseUint(hexStr, 16, 32)
		if err != nil || !utf8.ValidRune(rune(code)) {
			return errInvalidTOML
		}
		b.WriteRune(rune(code))
	default:
		return errInvalidTOML
	}
	return nil
}

func (p *tomlParser) parseLiteralString() (string, error) {
	if p.eof() || p.peek() != '\'' {
		return "", errInvalidTOML
	}
	p.pos++
	start := p.pos
	for !p.eof() {
		c := p.src[p.pos]
		if c == '\'' {
			out := p.src[start:p.pos]
			p.pos++
			return out, nil
		}
		if c == '\n' || c == '\r' || c <= 0x08 || (c >= 0x0A && c <= 0x1F) || c == 0x7F {
			return "", errInvalidTOML
		}
		p.pos++
	}
	return "", errInvalidTOML
}

func (p *tomlParser) parseMultilineLiteralString() (string, error) {
	if !strings.HasPrefix(p.src[p.pos:], `'''`) {
		return "", errInvalidTOML
	}
	p.pos += 3
	if !p.eof() && p.src[p.pos] == '\n' {
		p.pos++
	} else if p.pos+1 < len(p.src) && p.src[p.pos] == '\r' && p.src[p.pos+1] == '\n' {
		p.pos += 2
	}
	var b strings.Builder
	for !p.eof() {
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			quotes := 0
			for p.pos+quotes < len(p.src) && p.src[p.pos+quotes] == '\'' {
				quotes++
			}
			if quotes > 5 {
				return "", errInvalidTOML
			}
			for i := 0; i < quotes-3; i++ {
				b.WriteByte('\'')
			}
			p.pos += quotes
			return b.String(), nil
		}
		c := p.src[p.pos]
		if c == '\r' {
			if p.pos+1 >= len(p.src) || p.src[p.pos+1] != '\n' {
				return "", errInvalidTOML
			}
			b.WriteByte('\n')
			p.pos += 2
			continue
		}
		if c == '\n' || c == '\t' {
			b.WriteByte(c)
			p.pos++
			continue
		}
		if c <= 0x08 || (c >= 0x0B && c <= 0x1F) || c == 0x7F {
			return "", errInvalidTOML
		}
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		b.WriteRune(r)
		p.pos += size
	}
	return "", errInvalidTOML
}

func (p *tomlParser) parseArray() ([]any, error) {
	p.pos++ // consume '['
	var items []any
	for {
		if err := p.skipWSAndNewlines(); err != nil {
			return nil, err
		}
		if p.eof() {
			return nil, errInvalidTOML
		}
		if p.peek() == ']' {
			p.pos++
			return items, nil
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		items = append(items, val)
		if err := p.skipWSAndNewlines(); err != nil {
			return nil, err
		}
		if p.eof() {
			return nil, errInvalidTOML
		}
		if p.peek() == ',' {
			p.pos++
			continue
		}
		if p.peek() == ']' {
			p.pos++
			return items, nil
		}
		return nil, errInvalidTOML
	}
}

func (p *tomlParser) parseInlineTable() (map[string]any, error) {
	p.pos++ // consume '{'
	tbl := map[string]any{}
	p.skipWS()
	if !p.eof() && p.peek() == '}' {
		p.pos++
		return tbl, nil
	}
	for {
		p.skipWS()
		if err := p.parseKeyValue(tbl, false); err != nil {
			return nil, err
		}
		p.skipWS()
		if p.eof() {
			return nil, errInvalidTOML
		}
		if p.peek() == ',' {
			p.pos++
			continue
		}
		if p.peek() == '}' {
			p.pos++
			return tbl, nil
		}
		return nil, errInvalidTOML
	}
}

func (p *tomlParser) parseBareValue() (any, error) {
	start := p.pos
	for !p.eof() {
		c := p.src[p.pos]
		if c == '#' || c == ',' || c == ']' || c == '}' || c == '\n' || c == '\r' {
			break
		}
		if c == ' ' || c == '\t' {
			// Allow a single space separating date and time in TOML datetimes
			// (e.g. `1979-05-27 07:32:00Z`), otherwise stop.
			if p.pos+1 < len(p.src) && p.src[p.pos+1] >= '0' && p.src[p.pos+1] <= '9' && strings.Contains(p.src[start:p.pos], "-") {
				p.pos++
				continue
			}
			break
		}
		p.pos++
	}
	token := strings.TrimSpace(p.src[start:p.pos])
	if token == "" {
		return nil, errInvalidTOML
	}
	switch token {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "inf", "+inf", "-inf", "nan", "+nan", "-nan":
		return token, nil
	}
	if isValidTOMLNumberOrDatetime(token) {
		return token, nil
	}
	return nil, errInvalidTOML
}

func isValidTOMLNumberOrDatetime(tok string) bool {
	// Hex / Octal / Binary integers.
	if strings.HasPrefix(tok, "0x") || strings.HasPrefix(tok, "0o") || strings.HasPrefix(tok, "0b") {
		digits := strings.ReplaceAll(tok[2:], "_", "")
		if digits == "" {
			return false
		}
		base := 16
		if tok[1] == 'o' {
			base = 8
		} else if tok[1] == 'b' {
			base = 2
		}
		_, err := strconv.ParseUint(digits, base, 64)
		return err == nil
	}
	clean := strings.ReplaceAll(tok, "_", "")
	if _, err := strconv.ParseInt(clean, 10, 64); err == nil {
		return true
	}
	if _, err := strconv.ParseFloat(clean, 64); err == nil {
		return true
	}
	// Accept ISO 8601 / RFC 3339 date/time tokens (e.g. 2026-12-28, 12:00:00, 2026-12-28T12:00:00Z).
	if len(tok) >= 8 && (strings.Contains(tok, "-") || strings.Contains(tok, ":")) {
		for i := 0; i < len(tok); i++ {
			c := tok[i]
			if !((c >= '0' && c <= '9') || c == '-' || c == ':' || c == '.' || c == 'T' || c == 't' || c == 'Z' || c == 'z' || c == '+' || c == ' ') {
				return false
			}
		}
		return true
	}
	return false
}
