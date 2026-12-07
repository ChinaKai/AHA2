package selfupdate

import (
	"regexp"
	"strings"
)

// A numeric identifier has no leading zero. Build metadata does not affect
// precedence, and numeric components can be larger than a machine integer.
var versionPattern = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

func versionParts(version string) []string {
	parts := versionPattern.FindStringSubmatch(version)
	if parts != nil {
		for _, identifier := range strings.Split(parts[4], ".") {
			if digits(identifier) && len(identifier) > 1 && identifier[0] == '0' {
				return nil
			}
		}
	}
	return parts
}

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func compareNumber(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

func compareVersions(a, b string) (int, bool) {
	left, right := versionParts(a), versionParts(b)
	if left == nil || right == nil {
		return 0, false
	}
	for i := 1; i <= 3; i++ {
		if order := compareNumber(left[i], right[i]); order != 0 {
			return order, true
		}
	}
	if left[4] == "" || right[4] == "" {
		return len(right[4]) - len(left[4]), true
	}
	x, y := strings.Split(left[4], "."), strings.Split(right[4], ".")
	for i := 0; i < min(len(x), len(y)); i++ {
		switch {
		case x[i] == y[i]:
		case digits(x[i]) && digits(y[i]):
			return compareNumber(x[i], y[i]), true
		case digits(x[i]):
			return -1, true
		case digits(y[i]):
			return 1, true
		default:
			return strings.Compare(x[i], y[i]), true
		}
	}
	return len(x) - len(y), true
}
