package desktop

import "strings"

// NormalizeForegroundKey maps a case-insensitive key name or common alias to
// the canonical uppercase name expected by the native foreground injector.
func NormalizeForegroundKey(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	upper := strings.ToUpper(trimmed)
	if len(upper) == 1 && (upper[0] >= 'A' && upper[0] <= 'Z' || upper[0] >= '0' && upper[0] <= '9') {
		return upper, true
	}
	switch upper {
	case "CTRL", "CONTROL", "LCTRL", "RCTRL", "LCONTROL", "RCONTROL":
		return "CTRL", true
	case "ALT", "OPTION", "OPT", "MENU", "LALT", "RALT":
		return "ALT", true
	case "SHIFT", "LSHIFT", "RSHIFT":
		return "SHIFT", true
	case "WIN", "WINDOWS", "META", "SUPER", "CMD", "COMMAND", "LWIN", "RWIN":
		return "WIN", true
	case "ENTER", "RETURN", "CR":
		return "ENTER", true
	case "ESC", "ESCAPE":
		return "ESCAPE", true
	case "TAB":
		return "TAB", true
	case "SPACE", "SPACEBAR":
		return "SPACE", true
	case "BACKSPACE", "BACK", "BKSP":
		return "BACKSPACE", true
	case "DELETE", "DEL":
		return "DELETE", true
	case "INSERT", "INS":
		return "INSERT", true
	case "HOME":
		return "HOME", true
	case "END":
		return "END", true
	case "PAGEUP", "PGUP", "PAGE_UP", "PAGE-UP", "PAGE UP":
		return "PAGEUP", true
	case "PAGEDOWN", "PGDN", "PAGE_DOWN", "PAGE-DOWN", "PAGE DOWN":
		return "PAGEDOWN", true
	case "LEFT", "ARROWLEFT", "ARROW_LEFT", "ARROW-LEFT":
		return "LEFT", true
	case "RIGHT", "ARROWRIGHT", "ARROW_RIGHT", "ARROW-RIGHT":
		return "RIGHT", true
	case "UP", "ARROWUP", "ARROW_UP", "ARROW-UP":
		return "UP", true
	case "DOWN", "ARROWDOWN", "ARROW_DOWN", "ARROW-DOWN":
		return "DOWN", true
	case "F1", "F2", "F3", "F4", "F5", "F6", "F7", "F8", "F9", "F10", "F11", "F12":
		return upper, true
	}
	return "", false
}

func isForegroundModifier(canonical string) bool {
	return canonical == "CTRL" || canonical == "ALT" || canonical == "SHIFT" || canonical == "WIN"
}

func isUnsafeForegroundKeyChord(seen map[string]bool) bool {
	return seen["CTRL"] && seen["ALT"] && seen["DELETE"] ||
		seen["WIN"] && seen["CTRL"] && (seen["F4"] || seen["D"] || seen["LEFT"] || seen["RIGHT"]) ||
		seen["WIN"] && (seen["L"] || seen["U"] || seen["TAB"]) ||
		seen["ALT"] && seen["TAB"]
}

// normalizeForegroundKeys validates and canonicalizes a foreground key chord.
// Alias normalization happens before duplicate and dangerous-chord checks so no
// alias can bypass lock, desktop-switch, task-switch or UAC blocks.
func normalizeForegroundKeys(keys []string) (normalized []string, unsafe bool, ok bool) {
	if len(keys) == 0 || len(keys) > 4 {
		return nil, false, false
	}
	normalized = make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	ordinary := 0
	for _, raw := range keys {
		canonical, allowed := NormalizeForegroundKey(raw)
		if !allowed || seen[canonical] {
			return nil, false, false
		}
		seen[canonical] = true
		normalized = append(normalized, canonical)
		if !isForegroundModifier(canonical) {
			ordinary++
		}
	}
	if ordinary > 1 {
		return nil, false, false
	}
	if isUnsafeForegroundKeyChord(seen) {
		return nil, true, false
	}
	return normalized, false, true
}
