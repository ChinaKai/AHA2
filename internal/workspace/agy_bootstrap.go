package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	ErrAgyBootstrapUnavailable = errors.New("agy is unavailable on the AHA host")
	ErrAgyBootstrapFailed      = errors.New("agy could not refresh the credential")
	ErrAgyBootstrapProfile     = errors.New("could not use a private agy import profile")
)

// BootstrapAgyCredential runs only ACP initialize and session/new, using a
// fresh file profile and a minimal environment. The caller verifies the
// identity written by agy before saving the resulting credential.
func BootstrapAgyCredential(ctx context.Context, binary, seed string, limit int) (credential string, err error) {
	return withAgyFileProfile(binary, seed, "profile", limit, func(binary, dir, profileDir string) error {
		input := make(chan string, 2)
		input <- `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{},"clientInfo":{"name":"aha2","version":"1"}}}` + "\n"
		params, _ := json.Marshal(map[string]any{"cwd": dir, "mcpServers": []any{}})
		command := Command{
			Executable: binary, Dir: dir, Input: input, Timeout: 20 * time.Second,
			Args: append(AgyACPArgs(IsWindowsRunner(LocalRunner{})), "--gemini-dir", profileDir,
				"--disable-telemetry", "--include-default-customizations=false"),
			KillTree: true, OutputLimit: 1024, StdoutLineLimit: 256 * 1024,
		}
		nextID, accepted := "1", false
		result, runErr := runProcess(ctx, command, agyBootstrapEnvironment(dir), func(line string) {
			if nextID == "" {
				return
			}
			var response agyProbeResponse
			if json.Unmarshal([]byte(line), &response) != nil || response.JSONRPC != "2.0" || string(response.ID) != nextID {
				return
			}
			if nextID == "1" && response.Error == nil {
				var initialize struct {
					Version int `json:"protocolVersion"`
				}
				if json.Unmarshal(response.Result, &initialize) == nil && initialize.Version == 1 {
					nextID = "2"
					input <- `{"jsonrpc":"2.0","id":2,"method":"session/new","params":` + string(params) + "}\n"
					return
				}
			}
			accepted = nextID == "2" && response.Error == nil && len(response.Result) > 0
			nextID = ""
			close(input)
		})
		if runErr != nil || result.ExitCode != 0 || !accepted {
			// CLI errors may contain provider payloads and cannot be returned.
			return ErrAgyBootstrapFailed
		}
		return nil
	})
}

// RunManagedAgyUsage never falls back to the host login. The caller checks
// the identity of both the usage output and the possibly rotated credential.
func RunManagedAgyUsage(ctx context.Context, seed string, limit int, command Command) (Result, string, error) {
	var result Result
	credential, err := withAgyFileProfile(command.Executable, seed, ".gemini", limit, func(binary, dir, _ string) error {
		command.Executable, command.Dir = binary, dir
		// usage accepts no --gemini-dir. Its default .gemini lives under the
		// private HOME/USERPROFILE, with OS credential storage disabled.
		var runErr error
		result, runErr = runProcess(ctx, command, agyBootstrapEnvironment(dir), nil)
		return runErr
	})
	return result, credential, err
}

func withAgyFileProfile(binary, seed, profileName string, limit int, run func(binary, dir, profileDir string) error) (credential string, err error) {
	if strings.TrimSpace(binary) == "" {
		binary = "agy"
	}
	binary, err = LookPathLive(binary)
	if err != nil {
		return "", ErrAgyBootstrapUnavailable
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return "", ErrAgyBootstrapUnavailable
	}

	dir, err := os.MkdirTemp("", "aha-agy-import-")
	if err != nil {
		return "", ErrAgyBootstrapProfile
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			credential, err = "", ErrAgyBootstrapProfile
		}
	}()
	if err := protectAgyBootstrapDir(dir); err != nil {
		return "", ErrAgyBootstrapProfile
	}
	profileDir := filepath.Join(dir, profileName)
	if err := os.Mkdir(profileDir, 0o700); err != nil {
		return "", ErrAgyBootstrapProfile
	}
	dataDir := filepath.Join(profileDir, "antigravity-cli")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		return "", ErrAgyBootstrapProfile
	}
	tokenPath := filepath.Join(dataDir, agyTokenName)
	if err := os.WriteFile(tokenPath, []byte(seed), 0o600); err != nil {
		return "", ErrAgyBootstrapProfile
	}

	if err := run(binary, dir, profileDir); err != nil {
		return "", err
	}
	info, err := os.Lstat(tokenPath)
	if err != nil || !info.Mode().IsRegular() {
		return "", ErrAgyBootstrapProfile
	}
	file, err := os.Open(tokenPath)
	if err != nil {
		return "", ErrAgyBootstrapProfile
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil || len(data) > limit {
		return "", ErrAgyBootstrapProfile
	}
	return string(data), nil
}

func agyBootstrapEnvironment(dir string) []string {
	// agy is often an npm shim that needs node; use the live host search path
	// so a Node installed after AHA started is found too.
	env := []string{"AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1", "PATH=" + LocalSearchPath()}
	for _, key := range []string{
		"SystemRoot", "WINDIR", "PATHEXT", "HTTPS_PROXY", "https_proxy",
		"HTTP_PROXY", "http_proxy", "NO_PROXY", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR",
	} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	for _, key := range []string{
		"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME",
		"XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "TMPDIR", "TEMP", "TMP",
	} {
		env = append(env, key+"="+dir)
	}
	return env
}
