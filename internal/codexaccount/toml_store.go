package codexaccount

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

var errInvalidTOML = errors.New("invalid TOML document")

type tomlNodeKind int

const (
	tomlScalar tomlNodeKind = iota
	tomlTable               // explicitly defined via [table] or document root
	tomlImplicitTable       // created as a super-table by [a.b] (may be explicitly opened later via [a])
	tomlDottedTable         // created implicitly by a dotted key a.b = 1 (may NOT be opened via [a])
	tomlInlineTable         // immutable inline table { ... }
	tomlArrayOfTables       // array of tables defined via [[table]]
)

type tomlNode struct {
	kind     tomlNodeKind
	scalar   any
	children map[string]*tomlNode
	items    []*tomlNode
}

func newTOMLTable(kind tomlNodeKind) *tomlNode {
	return &tomlNode{
		kind:     kind,
		children: map[string]*tomlNode{},
	}
}

// parseTOMLTopLevelKey validates the full TOML v1.0 document structure and
// extracts the top-level root value for targetKey (if present). Any syntax
// error, duplicate key/table, inline-table mutation, malformed number/datetime,
// or unsupported construct fails closed with an error so AHA never silently
// bypasses a non-file cli_auth_credentials_store setting.
func parseTOMLTopLevelKey(content, targetKey string) (val any, found bool, err error) {
	if !utf8.ValidString(content) {
		return nil, false, errInvalidTOML
	}
	content = strings.TrimPrefix(content, "\uFEFF")
	root := newTOMLTable(tomlTable)
	p := &tomlParser{
		src:     content,
		root:    root,
		current: root,
	}
	if err := p.parseDocument(); err != nil {
		return nil, false, err
	}
	node, ok := p.root.children[targetKey]
	if !ok {
		return nil, false, nil
	}
	if node.kind == tomlScalar {
		return node.scalar, true, nil
	}
	// Non-scalar top-level entry (table, array-of-tables, inline table, etc.)
	// is returned as a non-string marker so callers know the key was declared.
	return node, true, nil
}

type tomlParser struct {
	src     string
	pos     int
	root    *tomlNode
	current *tomlNode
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
			if err := p.parseKeyValue(p.current); err != nil {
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

	cur := p.root
	for i := 0; i < len(keys)-1; i++ {
		k := keys[i]
		existing, exists := cur.children[k]
		if !exists {
			sub := newTOMLTable(tomlImplicitTable)
			cur.children[k] = sub
			cur = sub
			continue
		}
		switch existing.kind {
		case tomlTable, tomlImplicitTable, tomlDottedTable:
			cur = existing
		case tomlArrayOfTables:
			if len(existing.items) == 0 {
				return errInvalidTOML
			}
			cur = existing.items[len(existing.items)-1]
		default:
			// Cannot traverse through a scalar or immutable inline table.
			return errInvalidTOML
		}
	}

	last := keys[len(keys)-1]
	existing, exists := cur.children[last]
	if isArray {
		if !exists {
			arr := &tomlNode{kind: tomlArrayOfTables}
			elem := newTOMLTable(tomlTable)
			arr.items = append(arr.items, elem)
			cur.children[last] = arr
			p.current = elem
			return nil
		}
		if existing.kind != tomlArrayOfTables {
			return errInvalidTOML
		}
		elem := newTOMLTable(tomlTable)
		existing.items = append(existing.items, elem)
		p.current = elem
		return nil
	}

	if !exists {
		tbl := newTOMLTable(tomlTable)
		cur.children[last] = tbl
		p.current = tbl
		return nil
	}
	// Only an implicitly created super-table (from [a.b]) may later be opened
	// explicitly via [a]. Duplicate [a], dotted-key tables, inline tables,
	// array-of-tables, and scalars are all rejected per TOML v1.0.
	if existing.kind != tomlImplicitTable {
		return errInvalidTOML
	}
	existing.kind = tomlTable
	p.current = existing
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

func (p *tomlParser) parseKeyValue(target *tomlNode) error {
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
		existing, exists := cur.children[k]
		if !exists {
			sub := newTOMLTable(tomlDottedTable)
			cur.children[k] = sub
			cur = sub
			continue
		}
		// Per TOML v1.0, dotted keys may only extend dotted tables (never
		// inline tables, already-defined [table] headers, array-of-tables, or
		// scalars).
		if existing.kind != tomlDottedTable {
			return errInvalidTOML
		}
		cur = existing
	}
	last := keys[len(keys)-1]
	if _, exists := cur.children[last]; exists {
		return errInvalidTOML
	}
	cur.children[last] = val
	return nil
}

func (p *tomlParser) parseValue() (*tomlNode, error) {
	if p.eof() {
		return nil, errInvalidTOML
	}
	switch p.peek() {
	case '"':
		if strings.HasPrefix(p.src[p.pos:], `"""`) {
			s, err := p.parseMultilineBasicString()
			if err != nil {
				return nil, err
			}
			return &tomlNode{kind: tomlScalar, scalar: s}, nil
		}
		s, err := p.parseBasicString()
		if err != nil {
			return nil, err
		}
		return &tomlNode{kind: tomlScalar, scalar: s}, nil
	case '\'':
		if strings.HasPrefix(p.src[p.pos:], `'''`) {
			s, err := p.parseMultilineLiteralString()
			if err != nil {
				return nil, err
			}
			return &tomlNode{kind: tomlScalar, scalar: s}, nil
		}
		s, err := p.parseLiteralString()
		if err != nil {
			return nil, err
		}
		return &tomlNode{kind: tomlScalar, scalar: s}, nil
	case '[':
		arr, err := p.parseArray()
		if err != nil {
			return nil, err
		}
		return &tomlNode{kind: tomlScalar, scalar: arr}, nil
	case '{':
		return p.parseInlineTable()
	default:
		v, err := p.parseBareValue()
		if err != nil {
			return nil, err
		}
		return &tomlNode{kind: tomlScalar, scalar: v}, nil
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
			// Up to two extra quotes may precede the closing delimiter (max 5 total).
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

func (p *tomlParser) parseArray() ([]*tomlNode, error) {
	p.pos++ // consume '['
	var items []*tomlNode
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

func (p *tomlParser) parseInlineTable() (*tomlNode, error) {
	p.pos++ // consume '{'
	tbl := newTOMLTable(tomlInlineTable)
	p.skipWS()
	if !p.eof() && p.peek() == '}' {
		p.pos++
		return tbl, nil
	}
	for {
		p.skipWS()
		if err := p.parseKeyValue(tbl); err != nil {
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
			// Freeze any nested dotted tables created inside the inline table so
			// nothing outside can ever extend them.
			freezeInlineTables(tbl)
			return tbl, nil
		}
		return nil, errInvalidTOML
	}
}

func freezeInlineTables(node *tomlNode) {
	for _, child := range node.children {
		if child.kind == tomlDottedTable {
			child.kind = tomlInlineTable
		}
		if len(child.children) > 0 {
			freezeInlineTables(child)
		}
	}
}

func (p *tomlParser) parseBareValue() (any, error) {
	start := p.pos
	for !p.eof() {
		c := p.src[p.pos]
		if c == '#' || c == ',' || c == ']' || c == '}' || c == '\n' || c == '\r' {
			break
		}
		if c == ' ' {
			// Allow a single space separating YYYY-MM-DD and HH:MM:SS in TOML
			// datetimes (e.g. `1979-05-27 07:32:00Z`), otherwise stop.
			prefix := p.src[start:p.pos]
			if len(prefix) == 10 && isValidTOMLDate(prefix) && p.pos+1 < len(p.src) && p.src[p.pos+1] >= '0' && p.src[p.pos+1] <= '9' {
				p.pos++
				continue
			}
			break
		}
		if c == '\t' {
			break
		}
		p.pos++
	}
	token := p.src[start:p.pos]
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
	if isValidTOMLInteger(token) || isValidTOMLFloat(token) || isValidTOMLDateTime(token) {
		return token, nil
	}
	return nil, errInvalidTOML
}

func isDigit(c byte) bool    { return c >= '0' && c <= '9' }
func isHexDigit(c byte) bool { return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') }
func isOctDigit(c byte) bool { return c >= '0' && c <= '7' }
func isBinDigit(c byte) bool { return c == '0' || c == '1' }

// stripValidUnderscores verifies TOML v1.0 underscore rules (no leading/trailing
// underscore, no consecutive underscores, every character matches validDigit)
// and returns the digit string with underscores removed.
func stripValidUnderscores(s string, validDigit func(byte) bool) (string, bool) {
	if s == "" || s[0] == '_' || s[len(s)-1] == '_' {
		return "", false
	}
	var b strings.Builder
	b.Grow(len(s))
	prevUnderscore := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' {
			if prevUnderscore {
				return "", false
			}
			prevUnderscore = true
			continue
		}
		if !validDigit(c) {
			return "", false
		}
		prevUnderscore = false
		b.WriteByte(c)
	}
	if b.Len() == 0 {
		return "", false
	}
	return b.String(), true
}

func isValidTOMLInteger(tok string) bool {
	if tok == "" {
		return false
	}
	// Prefixed integers (hex/octal/binary) do NOT allow a leading sign.
	if strings.HasPrefix(tok, "0x") || strings.HasPrefix(tok, "0o") || strings.HasPrefix(tok, "0b") {
		var check func(byte) bool
		var base int
		switch tok[1] {
		case 'x':
			check, base = isHexDigit, 16
		case 'o':
			check, base = isOctDigit, 8
		case 'b':
			check, base = isBinDigit, 2
		}
		clean, ok := stripValidUnderscores(tok[2:], check)
		if !ok {
			return false
		}
		_, err := strconv.ParseUint(clean, base, 64)
		return err == nil
	}
	sign := ""
	body := tok
	if body[0] == '+' || body[0] == '-' {
		sign = body[:1]
		body = body[1:]
	}
	clean, ok := stripValidUnderscores(body, isDigit)
	if !ok {
		return false
	}
	// Leading zeros are forbidden in TOML decimal integers (01, 00, 0_1).
	if len(body) > 1 && body[0] == '0' {
		return false
	}
	_, err := strconv.ParseInt(sign+clean, 10, 64)
	return err == nil
}

func isValidTOMLFloat(tok string) bool {
	if tok == "" {
		return false
	}
	body := tok
	if body[0] == '+' || body[0] == '-' {
		body = body[1:]
	}
	if body == "" {
		return false
	}
	dotIdx := strings.IndexByte(body, '.')
	expIdx := strings.IndexAny(body, "eE")
	if dotIdx == -1 && expIdx == -1 {
		return false
	}
	if dotIdx != -1 && expIdx != -1 && dotIdx > expIdx {
		return false
	}

	var intPart, fracPart, expPart string
	if dotIdx != -1 {
		intPart = body[:dotIdx]
		if expIdx != -1 {
			fracPart = body[dotIdx+1 : expIdx]
			expPart = body[expIdx+1:]
		} else {
			fracPart = body[dotIdx+1:]
		}
	} else {
		intPart = body[:expIdx]
		expPart = body[expIdx+1:]
	}

	// Integer part follows decimal integer rules (non-empty, no leading zeros, valid underscores).
	if _, ok := stripValidUnderscores(intPart, isDigit); !ok {
		return false
	}
	if len(intPart) > 1 && intPart[0] == '0' {
		return false
	}
	// Fractional part (if present) must be non-empty digits with valid underscores.
	if dotIdx != -1 {
		if _, ok := stripValidUnderscores(fracPart, isDigit); !ok {
			return false
		}
	}
	// Exponent part (if present) has optional sign + non-empty digits with valid underscores.
	if expIdx != -1 {
		if expPart == "" {
			return false
		}
		if expPart[0] == '+' || expPart[0] == '-' {
			expPart = expPart[1:]
		}
		if _, ok := stripValidUnderscores(expPart, isDigit); !ok {
			return false
		}
	}
	clean := strings.ReplaceAll(tok, "_", "")
	_, err := strconv.ParseFloat(clean, 64)
	return err == nil
}

func parseFixedDigits(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return 0, false
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, true
}

func daysInMonth(year, month int) int {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if (year%4 == 0 && year%100 != 0) || year%400 == 0 {
			return 29
		}
		return 28
	default:
		return 0
	}
}

func isValidTOMLDate(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	year, okY := parseFixedDigits(s[0:4])
	month, okM := parseFixedDigits(s[5:7])
	day, okD := parseFixedDigits(s[8:10])
	if !okY || !okM || !okD || month < 1 || month > 12 {
		return false
	}
	return day >= 1 && day <= daysInMonth(year, month)
}

func isValidTOMLTime(s string) bool {
	if len(s) < 8 || s[2] != ':' || s[5] != ':' {
		return false
	}
	hour, okH := parseFixedDigits(s[0:2])
	min, okM := parseFixedDigits(s[3:5])
	sec, okS := parseFixedDigits(s[6:8])
	if !okH || !okM || !okS || hour > 23 || min > 59 || sec > 59 {
		return false
	}
	if len(s) == 8 {
		return true
	}
	if s[8] != '.' || len(s) == 9 {
		return false
	}
	for i := 9; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

func isValidTOMLDateTime(tok string) bool {
	// Local Date: YYYY-MM-DD
	if len(tok) == 10 {
		return isValidTOMLDate(tok)
	}
	// Local Time: HH:MM:SS(.frac)?
	if len(tok) >= 8 && tok[2] == ':' {
		return isValidTOMLTime(tok)
	}
	// Date-Time: YYYY-MM-DD(T|t| )HH:MM:SS(.frac)?(Z|z|(+|-)HH:MM)?
	if len(tok) < 19 || !isValidTOMLDate(tok[:10]) {
		return false
	}
	sep := tok[10]
	if sep != 'T' && sep != 't' && sep != ' ' {
		return false
	}
	rest := tok[11:]
	// Check for optional timezone suffix.
	last := rest[len(rest)-1]
	if last == 'Z' || last == 'z' {
		return isValidTOMLTime(rest[:len(rest)-1])
	}
	if len(rest) >= 14 {
		offIdx := len(rest) - 6
		if offIdx >= 8 && (rest[offIdx] == '+' || rest[offIdx] == '-') && rest[offIdx+3] == ':' {
			oh, okH := parseFixedDigits(rest[offIdx+1 : offIdx+3])
			om, okM := parseFixedDigits(rest[offIdx+4 : offIdx+6])
			if !okH || !okM || oh > 23 || om > 59 {
				return false
			}
			return isValidTOMLTime(rest[:offIdx])
		}
	}
	return isValidTOMLTime(rest)
}
