// Fake native CLI for TestHostProfileRoundTrip. It refuses to run outside
// the fixture and never opens a network connection or a real login file.
package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	home := os.Getenv("AHA_PROFILE_FIXTURE")
	if home == "" || os.Getenv("USERPROFILE") != home || os.Getenv("HOME") != home {
		os.Exit(2)
	}
	args := strings.Join(os.Args[1:], " ")
	if args == "--version" {
		fmt.Println("2.1.337 (Claude Code)")
		return
	}
	claude := strings.HasPrefix(args, "auth ")
	profile := os.Getenv("CODEX_HOME")
	if claude {
		profile = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if profile == "" {
		profile = filepath.Join(home, ".codex")
		if claude {
			profile = filepath.Join(home, ".claude")
		}
	}
	rel, err := filepath.Rel(home, profile)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		os.Exit(3)
	}
	marker := filepath.Join(profile, "fixture")
	fmt.Fprintln(os.Stderr, "private-marker")
	switch args {
	case "auth login", "login":
		if !strings.HasPrefix(rel, ".aha2-") {
			os.Exit(4)
		}
		account, _ := os.ReadFile(filepath.Join(home, "choice"))
		if os.WriteFile(marker, account, 0600) != nil {
			os.Exit(5)
		}
		if !claude {
			writeAuth(profile, string(account))
		}
		return
	case "auth status --json", "app-server":
	default:
		os.Exit(6)
	}
	data, _ := os.ReadFile(marker)
	id := string(data)
	email := id + "@example.test"
	org, workspace := "org-"+id, "team-"+id
	selected, _ := os.ReadFile(filepath.Join(home, "selected"))
	if _, err := os.Stat(filepath.Join(home, "wrong-scope")); err == nil && id == "b" && string(selected) == profile {
		org, workspace = "wrong", "wrong"
	}
	if claude {
		if id == "" {
			_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"loggedIn": false, "authMethod": "none", "configDirectory": profile})
			os.Exit(1)
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"loggedIn": true, "authMethod": "claude.ai", "orgId": org, "orgName": "team-" + id, "email": email, "configDirectory": profile, "loginExpiresAt": "2099-01-01T00:00:00Z"})
		return
	}
	in := bufio.NewScanner(os.Stdin)
	if !in.Scan() {
		os.Exit(7)
	}
	fmt.Println(`{"id":1,"result":{}}`)
	if !in.Scan() || !in.Scan() || !strings.Contains(in.Text(), "account/read") {
		os.Exit(8)
	}
	if id == "" {
		fmt.Println(`{"id":2,"result":{"account":null}}`)
		return
	}
	fmt.Printf(`{"id":2,"result":{"account":{"type":"chatgpt","email":%q,"workspaceId":%q}}}`+"\n", email, workspace)
}
func writeAuth(dir, id string) {
	claims := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"email":"%s@example.test","exp":4102444800}`, id)))
	data := fmt.Sprintf(`{"tokens":{"account_id":"team-%s","access_token":"x.%s.x"}}`, id, claims)
	if os.WriteFile(filepath.Join(dir, "auth.json"), []byte(data), 0600) != nil {
		os.Exit(9)
	}
}
