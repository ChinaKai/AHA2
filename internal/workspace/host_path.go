package workspace

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// The AHA host keeps running for days. An owner who installs Node, claude,
// codex or agy after AHA started expects the next detection and the next Turn
// to find it. The process environment is a snapshot taken at launch, so every
// lookup here recomputes the search path from live sources instead:
//
//   - Windows installers write the machine and user PATH to the registry and
//     only broadcast WM_SETTINGCHANGE; a running service never sees it.
//   - Linux and macOS service managers start AHA with a minimal PATH that
//     lacks the user-level and package-manager directories a login shell adds.
//
// Nothing is cached: a CLI that was missing a second ago is found as soon as it
// exists on disk.

// hostPathSources is the injectable view of the host used to build the search
// path. Tests replace it so the Windows registry merge also runs on Linux.
type hostPathSources struct {
	goos   string
	getenv func(string) string
	home   func() (string, error)
	// registry returns the persisted machine and user environments (Windows
	// only). Missing keys or denied access return empty maps, never an error.
	registry func() registryEnvironment
	isDir    func(string) bool
	glob     func(string) ([]string, error)
}

type registryEnvironment struct {
	Machine map[string]string
	User    map[string]string
}

var currentHostPathSources = defaultHostPathSources

func defaultHostPathSources() hostPathSources {
	return hostPathSources{
		goos: runtime.GOOS, getenv: os.Getenv, home: os.UserHomeDir,
		registry: readRegistryEnvironment,
		isDir: func(path string) bool {
			info, err := os.Stat(path)
			return err == nil && info.IsDir()
		},
		glob: filepath.Glob,
	}
}

func (sources hostPathSources) separator() string {
	if sources.goos == "windows" {
		return ";"
	}
	return ":"
}

func (sources hostPathSources) join(base string, parts ...string) string {
	if sources.goos != "windows" {
		return filepath.Join(append([]string{base}, parts...)...)
	}
	return strings.TrimRight(base, `\/`) + `\` + strings.Join(parts, `\`)
}

func (sources hostPathSources) existing(dirs ...string) []string {
	result := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		if strings.TrimSpace(dir) != "" && sources.isDir(dir) {
			result = append(result, dir)
		}
	}
	return result
}

// userDirectories are put in front of the inherited PATH. ~/.local/bin and
// ~/bin are always listed (they were before this lookup became live); the
// other package-manager locations only when they exist right now.
func (sources hostPathSources) userDirectories() []string {
	home, err := sources.home()
	home = strings.TrimSpace(home)
	if err != nil {
		home = ""
	}
	if sources.goos == "windows" {
		dirs := []string{}
		if home != "" {
			dirs = append(dirs, sources.join(home, ".local", "bin"))
		}
		if appData := strings.TrimSpace(sources.getenv("APPDATA")); appData != "" {
			dirs = append(dirs, sources.join(appData, "npm"))
		}
		var optional []string
		if localAppData := strings.TrimSpace(sources.getenv("LOCALAPPDATA")); localAppData != "" {
			optional = append(optional,
				sources.join(localAppData, "Volta", "bin"),
				sources.join(localAppData, "pnpm"),
				sources.join(localAppData, "Microsoft", "WinGet", "Links"),
			)
		}
		if home != "" {
			optional = append(optional, sources.join(home, ".bun", "bin"), sources.join(home, "scoop", "shims"))
		}
		return append(dirs, sources.existing(optional...)...)
	}
	if home == "" {
		return nil
	}
	dirs := []string{sources.join(home, ".local", "bin"), sources.join(home, "bin")}
	fnmDir := strings.TrimSpace(sources.getenv("FNM_DIR"))
	if fnmDir == "" {
		dataHome := strings.TrimSpace(sources.getenv("XDG_DATA_HOME"))
		if dataHome == "" {
			dataHome = sources.join(home, ".local", "share")
		}
		fnmDir = sources.join(dataHome, "fnm")
	}
	optional := []string{
		sources.join(home, ".npm-global", "bin"),
		sources.join(home, ".volta", "bin"),
		sources.join(home, ".bun", "bin"),
		sources.join(home, ".local", "share", "pnpm"),
		sources.join(home, ".yarn", "bin"),
		sources.join(fnmDir, "aliases", "default", "bin"),
		sources.join(home, ".fnm", "aliases", "default", "bin"),
	}
	if sources.goos == "darwin" {
		optional = append(optional, sources.join(home, "Library", "Application Support", "fnm", "aliases", "default", "bin"))
	}
	dirs = append(dirs, sources.existing(optional...)...)
	if matches, err := sources.glob(sources.join(home, ".nvm", "versions", "node", "*", "bin")); err == nil {
		sort.Strings(matches)
		dirs = append(dirs, matches...)
	}
	return dirs
}

// systemDirectories are appended after the inherited PATH so they never
// shadow an entry the service was started with.
func (sources hostPathSources) systemDirectories() []string {
	if sources.goos == "windows" {
		var dirs []string
		for _, key := range []string{"ProgramFiles", "ProgramW6432"} {
			if root := strings.TrimSpace(sources.getenv(key)); root != "" {
				dirs = append(dirs, sources.join(root, "nodejs"), sources.join(root, "Volta"))
			}
		}
		return sources.existing(dirs...)
	}
	return sources.existing("/opt/homebrew/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin", "/snap/bin")
}

// registryPathDirectories expands the persisted machine PATH followed by the
// user PATH, the order Windows itself uses when it builds a new logon
// environment. Entries that still reference an unknown variable are dropped
// instead of being searched literally.
func (sources hostPathSources) registryPathDirectories() []string {
	if sources.goos != "windows" || sources.registry == nil {
		return nil
	}
	environment := sources.registry()
	lookup := func(name string) (string, bool) {
		for _, scope := range []map[string]string{environment.User, environment.Machine} {
			if value, ok := lookupFold(scope, name); ok {
				return value, true
			}
		}
		if value := sources.getenv(name); value != "" {
			return value, true
		}
		return "", false
	}
	var dirs []string
	for _, scope := range []map[string]string{environment.Machine, environment.User} {
		raw, _ := lookupFold(scope, "Path")
		for _, entry := range strings.Split(raw, ";") {
			expanded, ok := expandWindowsEnvironment(entry, lookup, 0)
			if expanded = strings.TrimSpace(expanded); ok && expanded != "" {
				dirs = append(dirs, expanded)
			}
		}
	}
	return dirs
}

func lookupFold(values map[string]string, name string) (string, bool) {
	if value, ok := values[name]; ok {
		return value, true
	}
	for key, value := range values {
		if strings.EqualFold(key, name) {
			return value, true
		}
	}
	return "", false
}

// expandWindowsEnvironment expands %NAME% references. ok is false when a
// reference cannot be resolved or nests too deep, so the caller can skip it.
func expandWindowsEnvironment(value string, lookup func(string) (string, bool), depth int) (string, bool) {
	if depth > 4 {
		return "", false
	}
	var builder strings.Builder
	for {
		start := strings.IndexByte(value, '%')
		if start < 0 {
			builder.WriteString(value)
			return builder.String(), true
		}
		end := strings.IndexByte(value[start+1:], '%')
		if end < 0 {
			builder.WriteString(value)
			return builder.String(), true
		}
		name := value[start+1 : start+1+end]
		builder.WriteString(value[:start])
		if name == "" {
			return "", false
		}
		resolved, found := lookup(name)
		if !found {
			return "", false
		}
		resolved, found = expandWindowsEnvironment(resolved, lookup, depth+1)
		if !found {
			return "", false
		}
		builder.WriteString(resolved)
		value = value[start+end+2:]
	}
}

// searchPath merges, in order: user-level directories, the inherited PATH,
// the live registry PATH (Windows), then system package-manager directories.
// Duplicates keep their first position; Windows compares case-insensitively.
func (sources hostPathSources) searchPath(inherited string) string {
	separator := sources.separator()
	seen := map[string]bool{}
	var ordered []string
	add := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		key := dir
		if sources.goos == "windows" {
			key = strings.ToLower(strings.TrimRight(strings.ReplaceAll(dir, "/", `\`), `\`))
		} else if len(key) > 1 {
			key = strings.TrimRight(key, "/")
		}
		if seen[key] {
			return
		}
		seen[key] = true
		ordered = append(ordered, dir)
	}
	for _, dir := range sources.userDirectories() {
		add(dir)
	}
	for _, dir := range strings.Split(inherited, separator) {
		add(dir)
	}
	for _, dir := range sources.registryPathDirectories() {
		add(dir)
	}
	for _, dir := range sources.systemDirectories() {
		add(dir)
	}
	return strings.Join(ordered, separator)
}

// LocalSearchPath returns the PATH a command started on the AHA host right now
// should see. It is recomputed on every call.
func LocalSearchPath() string {
	return currentHostPathSources().searchPath(os.Getenv("PATH"))
}

// ErrExecutableNotFound reports that LookPathLive found no executable.
var ErrExecutableNotFound = errors.New("executable not found on the AHA host")

// LookPathLive resolves a command on the AHA host with the live search path.
// A name with a path separator is checked as is. A missing executable is never
// remembered, so a CLI installed while AHA runs is found on the next call.
func LookPathLive(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", ErrExecutableNotFound
	}
	if hasPathSeparator(name) {
		resolved, err := exec.LookPath(name)
		if err != nil {
			return "", ErrExecutableNotFound
		}
		return resolved, nil
	}
	resolved := resolveExecutable(name, localEnvironment(os.Environ(), nil))
	if !hasPathSeparator(resolved) {
		return "", ErrExecutableNotFound
	}
	return resolved, nil
}

func hasPathSeparator(name string) bool {
	return strings.ContainsRune(name, '/') || (runtime.GOOS == "windows" && strings.ContainsRune(name, '\\'))
}
