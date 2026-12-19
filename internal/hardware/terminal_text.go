package hardware

import "strings"

// ANSIStripper removes terminal control sequences from decoded text: CSI
// (ESC [ ... final), OSC (ESC ] ... BEL or ESC \), two-byte ESC controls,
// charset selections (ESC ( B) and stray BEL. Ordinary text, tabs and line
// breaks are kept. The state survives between Feed calls so a sequence split
// across two terminal records is still removed as a whole.
type ANSIStripper struct {
	state ansiState
}

type ansiState uint8

const (
	ansiGround ansiState = iota
	ansiEscape
	ansiEscapeIntermediate
	ansiCSI
	ansiOSC
	ansiOSCEscape
)

// Feed returns text with every complete or still-open control sequence
// removed. Bytes of an unterminated sequence at the end are held as state,
// not emitted.
func (stripper *ANSIStripper) Feed(text string) string {
	if stripper.state == ansiGround && !strings.ContainsAny(text, "\x1b\x07") {
		return text
	}
	var output strings.Builder
	output.Grow(len(text))
	for index := 0; index < len(text); index++ {
		value := text[index]
		switch stripper.state {
		case ansiGround:
			switch value {
			case 0x1b:
				stripper.state = ansiEscape
			case 0x07:
				// A stray bell carries no text.
			default:
				output.WriteByte(value)
			}
		case ansiEscape:
			switch {
			case value == '[':
				stripper.state = ansiCSI
			case value == ']' || value == 'P' || value == 'X' || value == '^' || value == '_':
				// OSC, DCS, SOS, PM and APC all run until BEL or ST.
				stripper.state = ansiOSC
			case value >= 0x20 && value <= 0x2f:
				stripper.state = ansiEscapeIntermediate
			default:
				stripper.state = ansiGround
			}
		case ansiEscapeIntermediate:
			if value < 0x20 || value > 0x2f {
				stripper.state = ansiGround
			}
		case ansiCSI:
			if value >= 0x40 && value <= 0x7e {
				stripper.state = ansiGround
			} else if value < 0x20 && value != 0x1b {
				// C0 controls inside CSI execute immediately; keep line breaks.
				if value == '\n' || value == '\r' || value == '\t' {
					output.WriteByte(value)
				}
			} else if value == 0x1b {
				stripper.state = ansiEscape
			}
		case ansiOSC:
			switch value {
			case 0x07:
				stripper.state = ansiGround
			case 0x1b:
				stripper.state = ansiOSCEscape
			}
		case ansiOSCEscape:
			if value == '\\' {
				stripper.state = ansiGround
			} else if value == 0x1b {
				stripper.state = ansiOSCEscape
			} else {
				stripper.state = ansiOSC
			}
		}
	}
	return output.String()
}

// StripANSI removes control sequences from one complete text value.
func StripANSI(text string) string {
	var stripper ANSIStripper
	return stripper.Feed(text)
}

// PublicIOSource maps internal record source markers to the public source a
// client sees. Rows whose shell prompt was released by the ingest redactor are
// ordinary runtime output for every reader.
func PublicIOSource(source string) string {
	if source == sourcePromptReleased {
		return "runtime"
	}
	return source
}
