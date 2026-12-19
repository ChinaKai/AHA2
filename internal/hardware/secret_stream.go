package hardware

import (
	"errors"
	"strings"
)

const secretMask = "••••"

// secretStream holds only a possible credential prefix. Nothing in that
// pending prefix may be recorded or broadcast before the next read resolves
// it. KMP fallback makes adversarial overlapping input linear in stream size.
type secretStream struct {
	secret   []byte
	fallback []int
	pending  []byte
	mask     []byte
	// forced counts leading input bytes whose preceding context is unknown
	// (a retained-history page boundary). They may continue a credential that
	// started before the page, so they are released only as a mask.
	forced int

	// promptAllowed enables the single shell-prompt exemption. It is set only
	// on the live receive stream of a session whose username equals its
	// password, and it is consulted when a full match completes. It returns
	// true only for an authenticated session with no login attempt armed.
	promptAllowed func() bool
	// pendingBoundary[i] records whether pending[i] began at a prompt
	// boundary (line start, optionally after "[" or terminal controls).
	pendingBoundary []bool
	scan            ansiState
	lineStart       bool
	// deferring holds a completed match until the following bytes show
	// whether it is the user part of a "user@host" prompt. held keeps those
	// bytes (and their boundary flags) until the decision is made.
	deferring    bool
	held         []byte
	heldBoundary []bool
	// exempted reports that the last Feed released a prompt occurrence.
	exempted bool

	output       []byte
	forcedMasked bool
}

// promptHostLimit bounds how many host bytes a deferred prompt match may
// hold before it is masked.
const promptHostLimit = 64

func newSecretStream(secret string) *secretStream {
	filter := &secretStream{secret: []byte(secret), fallback: make([]int, len(secret)), mask: []byte(secretMaskFor(secret)), lineStart: true}
	for i, j := 1, 0; i < len(filter.secret); i++ {
		for j > 0 && filter.secret[i] != filter.secret[j] {
			j = filter.fallback[j-1]
		}
		if filter.secret[i] == filter.secret[j] {
			j++
		}
		filter.fallback[i] = j
	}
	return filter
}

func (filter *secretStream) Feed(input []byte) []byte {
	if len(filter.secret) == 0 {
		return append([]byte(nil), input...)
	}
	filter.output = make([]byte, 0, len(input))
	filter.forcedMasked = false
	for _, value := range input {
		boundary := filter.scan == ansiGround && filter.lineStart
		filter.scanByte(value)
		filter.step(value, boundary)
	}
	output := filter.output
	filter.output = nil
	return output
}

// scanByte tracks whether the next byte starts at a prompt boundary: the
// stream start or a line break, optionally followed by "[" and terminal
// control sequences (colour, bracketed paste, window titles). Any other text
// clears it. Bytes inside a control sequence are never a boundary.
func (filter *secretStream) scanByte(value byte) {
	switch filter.scan {
	case ansiGround:
		switch {
		case value == 0x1b:
			filter.scan = ansiEscape
		case value == '\n' || value == '\r':
			filter.lineStart = true
		case value == '[':
			// "[user@host dir]# " keeps the boundary of the line start.
		default:
			filter.lineStart = false
		}
	case ansiEscape:
		switch {
		case value == '[':
			filter.scan = ansiCSI
		case value == ']' || value == 'P' || value == 'X' || value == '^' || value == '_':
			filter.scan = ansiOSC
		case value >= 0x20 && value <= 0x2f:
			filter.scan = ansiEscapeIntermediate
		default:
			filter.scan = ansiGround
		}
	case ansiEscapeIntermediate:
		if value < 0x20 || value > 0x2f {
			filter.scan = ansiGround
		}
	case ansiCSI:
		if value >= 0x40 && value <= 0x7e {
			filter.scan = ansiGround
		} else if value == 0x1b {
			filter.scan = ansiEscape
		}
	case ansiOSC:
		if value == 0x07 {
			filter.scan = ansiGround
		} else if value == 0x1b {
			filter.scan = ansiOSCEscape
		}
	case ansiOSCEscape:
		if value == '\\' {
			filter.scan = ansiGround
		} else if value != 0x1b {
			filter.scan = ansiOSC
		}
	}
}

// release emits ordinary bytes. Every input byte leaves the filter exactly
// once, in input order: either released here or consumed by a full match.
// Forced bytes are a leading run of that order, so the counter stays aligned.
func (filter *secretStream) release(values []byte) {
	for _, value := range values {
		if filter.forced > 0 {
			filter.forced--
			if !filter.forcedMasked {
				filter.output = append(filter.output, filter.mask...)
				filter.forcedMasked = true
			}
			continue
		}
		filter.output = append(filter.output, value)
	}
}

func (filter *secretStream) step(value byte, boundary bool) {
	if filter.deferring {
		filter.held = append(filter.held, value)
		filter.heldBoundary = append(filter.heldBoundary, boundary)
		filter.resolvePrompt()
		return
	}
	for len(filter.pending) > 0 && filter.secret[len(filter.pending)] != value {
		keep := filter.fallback[len(filter.pending)-1]
		emit := len(filter.pending) - keep
		filter.release(filter.pending[:emit])
		filter.pending = append(filter.pending[:0], filter.pending[emit:]...)
		filter.pendingBoundary = append(filter.pendingBoundary[:0], filter.pendingBoundary[emit:]...)
	}
	if filter.secret[len(filter.pending)] != value {
		filter.release([]byte{value})
		return
	}
	filter.pending = append(filter.pending, value)
	filter.pendingBoundary = append(filter.pendingBoundary, boundary)
	if len(filter.pending) < len(filter.secret) {
		return
	}
	startsAtBoundary := filter.pendingBoundary[0]
	filter.forced -= min(filter.forced, len(filter.pending))
	filter.pending = filter.pending[:0]
	filter.pendingBoundary = filter.pendingBoundary[:0]
	if startsAtBoundary && filter.forced == 0 && filter.promptAllowed != nil && filter.promptAllowed() {
		filter.deferring = true
		return
	}
	filter.output = append(filter.output, filter.mask...)
}

// resolvePrompt decides a deferred match once the following bytes show its
// shape. Only "<match>@<host>" ending in ':', ' ', ']' or a control sequence
// (coloured prompts) is released; anything else masks the match and replays
// the held bytes through the normal filter, so a credential inside the host
// part is still masked.
func (filter *secretStream) resolvePrompt() {
	held := filter.held
	if held[0] != '@' {
		filter.finishPrompt(false)
		return
	}
	if len(held) == 1 {
		return
	}
	last := held[len(held)-1]
	if promptHostByte(last) {
		if len(held)-1 > promptHostLimit {
			filter.finishPrompt(false)
		}
		return
	}
	if len(held) >= 3 && (last == ':' || last == ' ' || last == ']' || last == 0x1b) {
		filter.finishPrompt(true)
		return
	}
	filter.finishPrompt(false)
}

func (filter *secretStream) finishPrompt(release bool) {
	held, boundaries := filter.held, filter.heldBoundary
	filter.deferring = false
	filter.held, filter.heldBoundary = nil, nil
	if release {
		filter.exempted = true
		filter.output = append(filter.output, filter.secret...)
		filter.output = append(filter.output, '@')
		held, boundaries = held[1:], boundaries[1:]
	} else {
		filter.output = append(filter.output, filter.mask...)
	}
	for index, value := range held {
		filter.step(value, boundaries[index])
	}
}

func promptHostByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9' ||
		value == '-' || value == '.' || value == '_'
}

// takeExempted reports and clears whether a prompt occurrence was released
// since the previous call.
func (filter *secretStream) takeExempted() bool {
	exempted := filter.exempted
	filter.exempted = false
	return exempted
}

// possibleContinuation returns how many leading bytes of a stream fragment
// could finish a credential occurrence that began before the fragment: the
// longest head that equals secret[k:] for some k>0 and either completes the
// credential or runs to the end of the fragment (total bytes). Masking them
// can hide a few ordinary bytes at a page start; it never reveals a tail.
func possibleContinuation(secret []byte, head []byte, total int) int {
	best := 0
	for start := 1; start < len(secret); start++ {
		rest := secret[start:]
		count := 0
		for count < len(rest) && count < len(head) && rest[count] == head[count] {
			count++
		}
		if count > best && (count == len(rest) || count == total) {
			best = count
		}
	}
	return best
}

func (filter *secretStream) Finish() []byte {
	filter.output = nil
	filter.forcedMasked = false
	for filter.deferring {
		// An undecided prompt match at EOF is masked; the held bytes still
		// pass through the filter.
		filter.finishPrompt(false)
	}
	if len(filter.pending) > 0 {
		// Even a final partial echo is not released on EOF/disconnect.
		clear(filter.pending)
		filter.pending = nil
		filter.pendingBoundary = nil
		filter.output = append(filter.output, filter.mask...)
	}
	output := filter.output
	filter.output = nil
	return output
}

func secretMaskFor(secret string) string {
	// The marker cannot itself contain a credential, even for short or unusual
	// configured secrets. A rune absent from the secret also separates output
	// fragments so replacing a match cannot join them into another match.
	marker := rune('•')
	for strings.ContainsRune(secret, marker) {
		marker++
		if marker > 0x10ffff {
			marker = 0xe000
		}
	}
	return strings.Repeat(string(marker), 4)
}

func redactSecretText(value, secret string) string {
	if secret == "" {
		return value
	}
	return strings.ReplaceAll(value, secret, secretMaskFor(secret))
}

type redactedHardwareError struct {
	cause error
	text  string
}

func (err *redactedHardwareError) Error() string { return err.text }
func (err *redactedHardwareError) Unwrap() error { return err.cause }
func redactHardwareError(err error, secret string) error {
	if err == nil {
		return nil
	}
	if secret == "" || !strings.Contains(err.Error(), secret) {
		return err
	}
	return &redactedHardwareError{cause: err, text: redactSecretText(err.Error(), secret)}
}

var (
	ErrLoginCredentialsNotConfigured = errors.New("hardware login credentials are not configured")
	ErrLoginOptionsInvalid           = errors.New("hardware login options are invalid")
	ErrLoginRetryLimit               = errors.New("hardware login retry limit reached; reconnect or explicitly raise retries within the allowed limit")
	ErrHardwareEncodingInvalid       = errors.New("hardware input encoding is invalid")
)
