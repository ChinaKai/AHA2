package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// adbTextEscapedBudget bounds one text stream after JSON escaping, so a
// quote- or control-heavy text result stays as small as the base64 form of
// the same 24 KiB raw allowance.
const adbTextEscapedBudget = 32 << 10

// adbBinaryMagic lists headers of common binary payloads that can otherwise
// pass as valid UTF-8 (zip, ELF, sqlite, Android binary XML, ...).
var adbBinaryMagic = [][]byte{
	[]byte("\x89PNG"), []byte("\x1f\x8b"), []byte("PK\x03\x04"), []byte("\x7fELF"),
	[]byte("SQLite format 3\x00"), []byte("%PDF-"), []byte("\xff\xd8\xff"), []byte("GIF8"),
	[]byte("\xfd7zXZ\x00"), []byte("RIFF"), []byte("dex\n"), []byte("ANDROID BACKUP\n"),
}

// adbOutputIsText reports whether bytes read as text: valid UTF-8 (allowing
// one incomplete trailing character cut by truncation), no NUL, no known
// binary header and at most 2% other control bytes. Tab, CR, LF and ESC
// (coloured output) are ordinary.
func adbOutputIsText(data []byte, truncated bool) bool {
	if len(data) == 0 {
		return true
	}
	for _, magic := range adbBinaryMagic {
		if bytes.HasPrefix(data, magic) {
			return false
		}
	}
	if len(data) > 262 && bytes.Equal(data[257:262], []byte("ustar")) {
		return false
	}
	if truncated {
		data = trimIncompleteUTF8(data)
	}
	if !utf8.Valid(data) {
		return false
	}
	controls := 0
	for _, value := range data {
		switch {
		case value == 0:
			return false
		case value == '\t' || value == '\n' || value == '\r' || value == 0x1b:
		case value < 0x20 || value == 0x7f:
			controls++
		}
	}
	return controls == 0 || controls*50 <= len(data)
}

// trimIncompleteUTF8 drops a partial character at the end of a cut buffer.
func trimIncompleteUTF8(data []byte) []byte {
	for back := 1; back <= utf8.UTFMax-1 && back <= len(data); back++ {
		if utf8.RuneStart(data[len(data)-back]) {
			if !utf8.FullRune(data[len(data)-back:]) {
				return data[:len(data)-back]
			}
			break
		}
	}
	return data
}

// addADBOutput writes one stream as <name> text or <name>_base64 plus
// <name>_encoding and returns whether the stream is (now) truncated. base64
// keeps the original exact bytes. text replaces invalid bytes with U+FFFD and
// says so in <name>_invalid_utf8. Only one representation is returned.
func addADBOutput(response map[string]any, name string, data []byte, encoding string, truncated, bounded bool) bool {
	if encoding == "auto" {
		encoding = "base64"
		if adbOutputIsText(data, truncated) {
			encoding = "text"
		}
	}
	response[name+"_encoding"] = encoding
	if encoding == "base64" {
		response[name+"_base64"] = base64.StdEncoding.EncodeToString(data)
		return truncated
	}
	if truncated {
		data = trimIncompleteUTF8(data)
	}
	text := string(data)
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "\uFFFD")
		response[name+"_invalid_utf8"] = true
	}
	if bounded {
		var cut bool
		text, cut = fitEscapedText(text, adbTextEscapedBudget)
		truncated = truncated || cut
	}
	response[name] = text
	return truncated
}

// fitEscapedText keeps the longest prefix whose JSON string encoding fits.
func fitEscapedText(text string, budget int) (string, bool) {
	size := func(value string) int {
		encoded, _ := json.Marshal(value)
		return len(encoded)
	}
	if size(text) <= budget {
		return text, false
	}
	low, high := 0, len(text)
	for low < high {
		middle := low + (high-low+1)/2
		if size(truncateUTF8(text, middle)) <= budget {
			low = middle
		} else {
			high = middle - 1
		}
	}
	return truncateUTF8(text, low), true
}
