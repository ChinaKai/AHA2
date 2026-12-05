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

func TestExtractAgyAuthURLToleratesANSIAndPromptText(t *testing.T) {
	for _, test := range []struct {
		line string
		want string
		ok   bool
	}{
		{"\x1b[32mOpen this URL:\x1b[0m https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&state=s", "https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&state=s", true},
		{"Visit https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture).", "https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture", true},
		{"docs: https://antigravity.google/docs", "", false},
		{"redirect_uri=https://antigravity.google/oauth-callback", "", false},
		{"paste the code: ", "", false},
	} {
		got, ok := extractAgyAuthURL(test.line)
		if ok != test.ok || (test.ok && got != test.want) {
			t.Fatalf("extractAgyAuthURL(%q) = %q, %v; want %q, %v", test.line, got, ok, test.want, test.ok)
		}
	}
}

const fakeAgyLoginScript = `#!/bin/sh
printf '\033[32mOpen this URL:\033[0m https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&state=s\n'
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

func TestAgyLoginProcessPrintsURLReadsCodeAndCleansProfile(t *testing.T) {
	t.Parallel()
	process, err := StartAgyLogin(writeFakeAgy(t, fakeAgyLoginScript), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	tokenPath := process.TokenPath()
	if process.AuthURL() != "https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture&state=s" {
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
	process, err := StartAgyLogin(writeFakeAgy(t, "#!/bin/sh\nprintf 'open https://accounts.google.com/o/oauth2/v2/auth?client_id=fixture\\n'\nsleep 60\n"), time.Minute)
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
