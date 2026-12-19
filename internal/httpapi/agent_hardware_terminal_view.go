package httpapi

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/ChinaKai/AHA2/internal/domain"
	"github.com/ChinaKai/AHA2/internal/hardware"
)

const (
	// hardwareMCPCoalesceBytes bounds one merged text row. It equals the
	// retained record size, so a merged row is never larger than a raw one
	// and the response fit never has to cut inside a merged row.
	hardwareMCPCoalesceBytes         = 4096
	hardwareMCPMaxGrepBytes          = 256
	hardwareMCPMaxTailLines          = 2000
	hardwareMCPMaxLineBytes          = 2048
	hardwareMCPMaxWaitForBytes       = 256
	hardwareMCPDefaultWaitTimeoutSec = 10
	hardwareMCPMaxWaitTimeoutSec     = 60
)

// hardwareTerminalReadOptions are the text-mode reading aids. In base64/hex
// mode only Direction may be set; the exact bytes and row split are kept.
type hardwareTerminalReadOptions struct {
	Direction      string
	Coalesce       bool
	StripANSI      bool
	Grep           string
	GrepRegex      *regexp.Regexp
	TailLines      int
	WaitFor        string
	WaitRegex      *regexp.Regexp
	TimeoutSeconds int
}

func (options hardwareTerminalReadOptions) lineMode() bool {
	return options.Grep != "" || options.GrepRegex != nil || options.TailLines > 0
}

func (options hardwareTerminalReadOptions) waitMode() bool {
	return options.WaitFor != "" || options.WaitRegex != nil
}

func (options hardwareTerminalReadOptions) matchesWait(line string) bool {
	switch {
	case options.WaitRegex != nil:
		return options.WaitRegex.MatchString(line)
	case options.WaitFor != "":
		return strings.Contains(line, options.WaitFor)
	default:
		return false
	}
}

func (options hardwareTerminalReadOptions) matches(line string) bool {
	switch {
	case options.GrepRegex != nil:
		return options.GrepRegex.MatchString(line)
	case options.Grep != "":
		return strings.Contains(line, options.Grep)
	default:
		return true
	}
}

// hardwareTerminalReadArguments is the MCP argument shape of
// hardware_terminal_read.
type hardwareTerminalReadArguments struct {
	HardwareID     string `json:"hardware_id"`
	Transport      string `json:"transport"`
	Encoding       string `json:"encoding"`
	After          int64  `json:"after"`
	Limit          int    `json:"limit"`
	Direction      string `json:"direction"`
	Coalesce       *bool  `json:"coalesce"`
	StripANSI      *bool  `json:"strip_ansi"`
	Grep           string `json:"grep"`
	GrepRegex      bool   `json:"grep_regex"`
	TailLines      int    `json:"tail_lines"`
	WaitFor        string `json:"wait_for"`
	WaitRegex      bool   `json:"wait_regex"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// terminalReadOptions validates the reading aids. text defaults coalesce and
// strip_ansi to true; base64/hex reject every text-only aid instead of
// silently changing the exact byte rows.
func (args hardwareTerminalReadArguments) terminalReadOptions(encoding string) (hardwareTerminalReadOptions, string) {
	options := hardwareTerminalReadOptions{Direction: args.Direction}
	switch options.Direction {
	case "":
		options.Direction = "all"
	case "all", "rx", "tx":
	default:
		return options, "direction must be all, rx or tx"
	}
	if encoding != "text" {
		if (args.Coalesce != nil && *args.Coalesce) || (args.StripANSI != nil && *args.StripANSI) ||
			args.Grep != "" || args.GrepRegex || args.TailLines != 0 ||
			args.WaitFor != "" || args.WaitRegex || args.TimeoutSeconds != 0 {
			return options, "coalesce, strip_ansi, grep, tail_lines and wait_for need encoding text; base64 and hex keep exact rows"
		}
		return options, ""
	}
	options.Coalesce = args.Coalesce == nil || *args.Coalesce
	options.StripANSI = args.StripANSI == nil || *args.StripANSI
	if len(args.Grep) > hardwareMCPMaxGrepBytes || strings.ContainsAny(args.Grep, "\x00\r\n") {
		return options, "grep must be at most 256 bytes on one line"
	}
	if args.GrepRegex {
		if args.Grep == "" {
			return options, "grep_regex needs grep"
		}
		pattern, err := regexp.Compile(args.Grep)
		if err != nil {
			return options, "grep is not a valid RE2 regular expression"
		}
		options.GrepRegex = pattern
	} else {
		options.Grep = args.Grep
	}
	if args.TailLines < 0 || args.TailLines > hardwareMCPMaxTailLines {
		return options, "tail_lines must be between 1 and 2000"
	}
	options.TailLines = args.TailLines
	if len(args.WaitFor) > hardwareMCPMaxWaitForBytes || strings.ContainsAny(args.WaitFor, "\x00\r\n") {
		return options, "wait_for must be at most 256 bytes on one line"
	}
	if args.WaitRegex {
		if args.WaitFor == "" {
			return options, "wait_regex needs wait_for"
		}
		pattern, err := regexp.Compile(args.WaitFor)
		if err != nil {
			return options, "wait_for is not a valid RE2 regular expression"
		}
		options.WaitRegex = pattern
	} else {
		options.WaitFor = args.WaitFor
	}
	if args.TimeoutSeconds < 0 || args.TimeoutSeconds > hardwareMCPMaxWaitTimeoutSec {
		return options, "timeout_seconds must be between 1 and 60"
	}
	if args.TimeoutSeconds > 0 && !options.waitMode() {
		return options, "timeout_seconds needs wait_for"
	}
	if options.waitMode() {
		if args.TimeoutSeconds == 0 {
			options.TimeoutSeconds = hardwareMCPDefaultWaitTimeoutSec
		} else {
			options.TimeoutSeconds = args.TimeoutSeconds
		}
	}
	return options, ""
}

// hardwareTerminalTextItems applies the direction filter, ANSI stripping and
// coalescing to decoded rows. Rows emptied by stripping are dropped. The
// caller keeps the cursor from the unfiltered page.
func hardwareTerminalTextItems(items []domain.HardwareIOEvent, options hardwareTerminalReadOptions) []agentHardwareMCPEvent {
	var stripper hardware.ANSIStripper
	result := make([]agentHardwareMCPEvent, 0, len(items))
	for _, item := range items {
		if options.Direction != "all" && item.Direction != options.Direction {
			continue
		}
		data := item.Data
		if options.StripANSI && item.Direction == "rx" {
			data = stripper.Feed(data)
			if data == "" {
				continue
			}
		}
		source := hardware.PublicIOSource(item.Source)
		if options.Coalesce && len(result) > 0 {
			last := &result[len(result)-1]
			if last.Direction == item.Direction && last.Source == source && last.Encoding == item.Encoding &&
				len(last.Data)+len(data) <= hardwareMCPCoalesceBytes {
				if last.FirstSequence == 0 {
					last.FirstSequence = last.Sequence
				}
				last.Data += data
				last.Sequence = item.Sequence
				last.CreatedAt = item.CreatedAt
				continue
			}
		}
		result = append(result, agentHardwareMCPEvent{
			Sequence: item.Sequence, Direction: item.Direction, Data: data,
			Encoding: item.Encoding, Source: source, CreatedAt: item.CreatedAt,
		})
	}
	return result
}

// hardwareTerminalLine is one output line with the sequence of the row where
// it started, so a truncated line page can resume without losing a line.
type hardwareTerminalLine struct {
	text  string
	start int64
}

// hardwareTerminalLines splits filtered rows into lines. CRLF and LF end a
// line; a carriage return inside a line keeps the text after it, as a
// terminal would show it. The unterminated tail counts as a line.
func hardwareTerminalLines(items []agentHardwareMCPEvent) []hardwareTerminalLine {
	var lines []hardwareTerminalLine
	var current strings.Builder
	start := int64(0)
	open := false
	finish := func() {
		text := strings.TrimRight(current.String(), "\r")
		if index := strings.LastIndexByte(text, '\r'); index >= 0 {
			text = text[index+1:]
		}
		if len(text) > hardwareMCPMaxLineBytes {
			text = truncateUTF8(text, hardwareMCPMaxLineBytes) + "…"
		}
		lines = append(lines, hardwareTerminalLine{text: text, start: start})
		current.Reset()
		open = false
	}
	for _, item := range items {
		data := item.Data
		for data != "" {
			if !open {
				// A merged row may hold the line start in any of its
				// records; resuming from its first record never skips it.
				start = item.Sequence
				if item.FirstSequence > 0 {
					start = item.FirstSequence
				}
				open = true
			}
			index := strings.IndexByte(data, '\n')
			if index < 0 {
				if current.Len() < hardwareMCPMaxLineBytes*2 {
					current.WriteString(data)
				}
				break
			}
			if current.Len() < hardwareMCPMaxLineBytes*2 {
				current.WriteString(data[:index])
			}
			finish()
			data = data[index+1:]
		}
	}
	if open {
		finish()
	}
	return lines
}

func truncateUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	value = value[:limit]
	for len(value) > 0 && !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}

// agentHardwareMCPTerminalTextView builds a text page with reading aids.
// next_after always advances to the newest row scanned in this window, even
// when filtering leaves no rows or lines, so the next incremental read never
// rescans the same flood.
func agentHardwareMCPTerminalTextView(hardwareID, transport string, after int64, page domain.HardwareIOPage, options hardwareTerminalReadOptions) agentHardwareMCPTerminal {
	if after < 0 {
		after = 0
	}
	page = hardware.TextHistory(page)
	result := agentHardwareMCPTerminal{HardwareID: hardwareID, Transport: transport, Items: []agentHardwareMCPEvent{}, NextAfter: after, Truncated: page.HasMore}
	for _, item := range page.Items {
		if item.Sequence > result.NextAfter {
			result.NextAfter = item.Sequence
		}
	}
	items := hardwareTerminalTextItems(page.Items, options)
	if !options.lineMode() {
		result.Items = items
		return result
	}
	total := len(page.Items)
	result.TotalItems = &total
	lines := hardwareTerminalLines(items)
	matched := make([]hardwareTerminalLine, 0, len(lines))
	for _, line := range lines {
		if options.matches(line.text) {
			matched = append(matched, line)
		}
	}
	count := len(matched)
	result.MatchedLines = &count
	if options.TailLines > 0 && len(matched) > options.TailLines {
		matched = matched[len(matched)-options.TailLines:]
		result.LinesTruncated = true
	}
	result.Lines = make([]string, 0, len(matched))
	result.lineStarts = make([]int64, 0, len(matched))
	for _, line := range matched {
		result.Lines = append(result.Lines, line.text)
		result.lineStarts = append(result.lineStarts, line.start)
	}
	return result
}

// fitHardwareMCPTerminalLines keeps a line page within the response budget.
// With tail_lines the newest lines are kept and the cursor stays at the end
// of the scanned window. Without it the oldest lines are kept and the cursor
// stops just before the first dropped line, so nothing is skipped (the row
// holding that line may be re-read).
func fitHardwareMCPTerminalLines(requestID json.RawMessage, result agentHardwareMCPTerminal, floor int64, tail bool) (agentHardwareMCPTerminal, error) {
	if floor < 0 {
		floor = 0
	}
	fits := func(candidate agentHardwareMCPTerminal) bool {
		inner, err := json.Marshal(candidate)
		return err == nil && hardwareMCPResponseSize(requestID, inner) <= agentHardwareMCPMaxResponseBytes
	}
	if fits(result) {
		return result, nil
	}
	lines, starts := result.Lines, result.lineStarts
	candidate := result
	candidate.LinesTruncated = true
	if tail {
		low, high := 0, len(lines)
		for low < high {
			middle := low + (high-low)/2
			candidate.Lines = lines[middle:]
			if fits(candidate) {
				high = middle
			} else {
				low = middle + 1
			}
		}
		candidate.Lines = lines[low:]
		candidate.lineStarts = starts[low:]
	} else {
		low, high := 0, len(lines)
		for low < high {
			middle := low + (high-low+1)/2
			candidate.Lines = lines[:middle]
			if fits(candidate) {
				low = middle
			} else {
				high = middle - 1
			}
		}
		candidate.Lines = lines[:low]
		candidate.lineStarts = starts[:low]
		if low < len(lines) {
			candidate.Truncated = true
			candidate.NextAfter = max(floor, starts[low]-1)
		}
	}
	if !fits(candidate) {
		return agentHardwareMCPTerminal{}, errHardwareMCPResponseTooLarge
	}
	return candidate, nil
}
