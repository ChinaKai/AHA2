package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const fakeAuthURL = "https://accounts.google.com/o/oauth2/v2/auth?access_type=offline&client_id=fixture&redirect_uri=https%3A%2F%2Fantigravity.google%2Foauth-callback&response_type=code&state=s"

func TestExtractAgyAuthURLToleratesANSIAndPromptText(t *testing.T) {
	for _, test := range []struct {
		name string
		line string
		want string
		ok   bool
	}{
		{"ansi and prompt", "\x1b[32mOpen this URL:\x1b[0m " + fakeAuthURL, fakeAuthURL, true},
		{"real google path", "visit https://accounts.google.com/o/oauth2/auth?client_id=fixture&response_type=code", "https://accounts.google.com/o/oauth2/auth?client_id=fixture&response_type=code", true},
		{"trailing punctuation", "Visit https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&redirect_uri=x).", "https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&redirect_uri=x", true},
		{"google docs link", "docs: https://docs.google.com/document/d/1?utm=oauth", "", false},
		{"attacker host with google suffix text", "https://notgoogle.com/?next=https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture", "", false},
		{"attacker subdomain", "https://accounts.google.com.evil.example/o/oauth2/v2/auth?client_id=fixture&response_type=code", "", false},
		{"userinfo spoof", "https://accounts.google.com@evil.example/o/oauth2/v2/auth?client_id=fixture&response_type=code", "", false},
		{"attacker path", "https://evil.example/o/oauth2/v2/auth?client_id=fixture&response_type=code", "", false},
		{"attacker authorize", "https://evil.example/authorize?client_id=fixture", "", false},
		{"missing oauth path", "https://accounts.google.com/anything?client_id=fixture&response_type=code", "", false},
		{"missing oauth query", "https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture", "", false},
		{"plain http", "http://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&response_type=code", "", false},
		{"callback without code", "redirect_uri=https://antigravity.google/oauth-callback", "", false},
		{"prompt only", "paste the code: ", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := extractAgyAuthURL(test.line)
			if ok != test.ok || (test.ok && got != test.want) {
				t.Fatalf("extractAgyAuthURL(%q) = %q, %v; want %q, %v", test.line, got, ok, test.want, test.ok)
			}
		})
	}
}

const fakeAgyLoginScript = `#!/bin/sh
printf '\033[32mOpen this URL:\033[0m %s\n' '` + fakeAuthURL + `'
IFS= read -r code
[ "$code" = "fixture-code" ] || exit 3
printf '%s' '{"token":{"access_token":"synthetic-access","refresh_token":"synthetic-refresh","token_type":"Bearer","expiry":"2099-01-01T10:00:00Z"},"auth_method":"consumer","id_token_email":"owner@example.test"}' > "$PWD/profile/antigravity-cli/antigravity-oauth-token"
exit 0
`

func writeFakeAgy(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake agy login script uses a POSIX shell")
	}
	path := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStartAgyLoginPassesLoginArgs(t *testing.T) {
	t.Parallel()
	binary := writeFakeAgy(t, `#!/bin/sh
[ "$#" -eq 8 ] || exit 2
[ "$1" = acp ] && [ "$2" = --login ] || exit 2
[ "$3" = --log-file ] && [ "$4" = /dev/null ] || exit 2
[ "$5" = --cli_log_file ] && [ "$6" = /dev/null ] || exit 2
[ "$7" = --gemini-dir ] && [ "$8" -ef ./profile ] || exit 2
printf 'Open this URL: %s\n' '`+fakeAuthURL+`'
IFS= read -r line
`)
	process, err := StartAgyLogin(binary, time.Minute)
	if err != nil {
		t.Fatalf("StartAgyLogin with a CLI that requires login args: %v", err)
	}
	t.Cleanup(func() {
		process.Stop()
		_, _ = process.Wait()
		process.Cleanup()
	})
	if got := process.AuthURL(); got != fakeAuthURL {
		t.Fatalf("AuthURL() = %q, want %q", got, fakeAuthURL)
	}
}

func TestAgyLoginProcessPrintsURLReadsCodeAndCleansProfile(t *testing.T) {
	t.Parallel()
	process, err := StartAgyLogin(writeFakeAgy(t, fakeAgyLoginScript), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := process.TokenPath()
	if process.AuthURL() != fakeAuthURL {
		t.Fatalf("auth URL = %q", process.AuthURL())
	}
	if err := process.Submit("fixture-code"); err != nil {
		t.Fatal(err)
	}
	result, err := process.Wait()
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("login run = %+v, %v", result, err)
	}
	data, err := os.ReadFile(tokenPath)
	if err != nil || !strings.Contains(string(data), "synthetic-refresh") {
		t.Fatal("login did not write the synthetic token")
	}
	process.Cleanup()
	if _, err := os.Stat(filepath.Dir(filepath.Dir(tokenPath))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("login profile was not removed")
	}
}

func TestAgyLoginProcessCancelStopsChildAndRejectsLateInput(t *testing.T) {
	t.Parallel()
	process, err := StartAgyLogin(writeFakeAgy(t, "#!/bin/sh\nprintf 'open %s\\n' '"+fakeAuthURL+"'\nsleep 60\n"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	process.Stop()
	if _, err := process.Wait(); err == nil {
		t.Fatal("cancelled login reported success")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("cancel waited %s", elapsed)
	}
	if err := process.Submit("fixture-code"); !errors.Is(err, ErrAgyLoginClosed) {
		t.Fatalf("late submit = %v", err)
	}
	process.Cleanup()
}
