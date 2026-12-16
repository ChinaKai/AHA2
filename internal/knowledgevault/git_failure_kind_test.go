package knowledgevault

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// fromLine is git's first stderr line of a pull, long enough to push the real
// error past the 320-rune display cut.
func fromLine(path string) string {
	return "From " + path + "\n * branch            main       -> FETCH_HEAD\n"
}

func TestClassifyGitFailureReadsGitMessagesNotPaths(t *testing.T) {
	longPath := "/srv/" + strings.Repeat("x", 400) + "/remote.git"
	keywordPath := "/srv/Not possible to fast-forward/diverging branches/" +
		"untracked working tree files would be overwritten by merge/" +
		"couldn't find remote ref main/" + strings.Repeat("y", 300) + "/remote.git"
	divergedHint := "hint: Diverging branches can't be fast-forwarded, you need to either:\nhint:\nhint: \tgit merge --no-ff\nhint:\nhint: or:\nhint:\nhint: \tgit rebase\nhint:\nhint: Disable this message with \"git config set advice.diverging false\"\n"
	cases := []struct {
		name   string
		stderr string
		want   gitFailureKind
	}{
		// Shapes below are git 2.53 output of `git pull --ff-only origin main`.
		{"diverged_with_hint", fromLine(longPath) + "   444b56e..3f7b90c  main       -> origin/main\n" + divergedHint + "fatal: Not possible to fast-forward, aborting.\n", gitFailureDiverged},
		{"diverged_advice_off", fromLine(longPath) + "fatal: Not possible to fast-forward, aborting.\n", gitFailureDiverged},
		{"diverged_crlf", strings.ReplaceAll(fromLine(longPath)+"fatal: Not possible to fast-forward, aborting.\n", "\n", "\r\n"), gitFailureDiverged},
		{"untracked_blocked", fromLine(longPath) + "error: The following untracked working tree files would be overwritten by merge:\n\t.env\nPlease move or remove them before you merge.\nAborting\n", gitFailureWorktreeBlocked},
		{"local_changes_blocked", fromLine(longPath) + "error: Your local changes to the following files would be overwritten by merge:\n\tf.md\nPlease commit your changes or stash them before you merge.\nAborting\n", gitFailureWorktreeBlocked},
		{"untracked_removed_by_merge", "error: The following untracked working tree files would be removed by merge:\n\told.md\nPlease move or remove them before you merge.\nAborting\n", gitFailureWorktreeBlocked},
		{"local_changes_advice_off", "error: Your local changes to the following files would be overwritten by merge:\n\tf.md\nAborting\n", gitFailureWorktreeBlocked},
		// unpack-trees plumbing forms name one quoted path.
		{"plumbing_untracked_overwritten", "error: Untracked working tree file '.env' would be overwritten by merge.\n", gitFailureWorktreeBlocked},
		{"plumbing_untracked_removed", "error: Untracked working tree file 'old.md' would be removed by merge.\n", gitFailureWorktreeBlocked},
		{"plumbing_entry_overwritten", "error: Entry 'f.md' would be overwritten by merge. Cannot merge.\nfatal: Not possible to fast-forward, aborting.\n", gitFailureDiverged},
		{"plumbing_entry_only", "error: Entry 'f.md' would be overwritten by merge. Cannot merge.\n", gitFailureWorktreeBlocked},
		{"entry_not_uptodate", "error: Entry 'f.md' not uptodate. Cannot merge.\n", gitFailureOther},
		{"remote_ref_missing", "fatal: couldn't find remote ref refs/heads/main\n", gitFailureRemoteRefMissing},
		{"remote_branch_not_found", "warning: Could not find remote branch dev to clone.\nfatal: Remote branch dev not found in upstream origin\n", gitFailureRemoteRefMissing},
		// The hint alone is advice, not git's verdict.
		{"hint_only", fromLine(longPath) + divergedHint, gitFailureOther},
		// Paths full of git's phrases: in the From line, quoted in a fatal
		// line, or as an indented file-list entry.
		{"keyword_path_in_from_line", fromLine(keywordPath) + "fatal: unable to access remote\n", gitFailureOther},
		{"keyword_path_quoted_in_fatal", "fatal: '" + keywordPath + "' does not appear to be a git repository\nfatal: Could not read from remote repository.\n\nPlease make sure you have the correct access rights\nand the repository exists.\n", gitFailureOther},
		{"keyword_file_in_list", "error: Your local changes to the following files would be overwritten by checkout:\n\tfatal: Not possible to fast-forward.md\nPlease commit your changes or stash them before you switch branches.\n", gitFailureWorktreeBlocked},
		// A server hook echoing git's words is remote output, not our pull.
		{"remote_hook_echo", "remote: fatal: Not possible to fast-forward, aborting.\nremote: error: Your local changes to the following files would be overwritten by merge:\n", gitFailureOther},
		{"remote_branch_line_without_not_found", "fatal: remote branch main is protected\n", gitFailureOther},
		{"empty", "", gitFailureOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyGitFailure(tc.stderr); got != tc.want {
				t.Fatalf("classifyGitFailure = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestNewGitCommandErrorClassifiesBeforeTruncatingAndKeepsDisplayBounded(t *testing.T) {
	stderr := "From https://owner:s3cret-token@example.invalid/" + strings.Repeat("z", 400) + "/vault.git\n" +
		" * branch            main       -> FETCH_HEAD\n" +
		"fatal: Not possible to fast-forward, aborting.\n"
	err := newGitCommandError("pull", stderr, "")
	if err.kind != gitFailureDiverged {
		t.Fatalf("kind = %d, want diverged", err.kind)
	}
	// The display text is the old one: redacted, single-spaced, 320 runes
	// plus an ellipsis, and the verdict line is past the cut.
	if want := sanitizeGitOutput(strings.TrimSpace(stderr)); err.Detail != want {
		t.Fatalf("Detail changed:\n got %q\nwant %q", err.Detail, want)
	}
	if utf8.RuneCountInString(err.Detail) != 321 || !strings.HasSuffix(err.Detail, "…") {
		t.Fatalf("Detail is not capped at 320 runes: %d %q", utf8.RuneCountInString(err.Detail), err.Detail)
	}
	for _, text := range []string{err.Detail, err.Error()} {
		if strings.Contains(text, "s3cret-token") || strings.Contains(strings.ToLower(text), "not possible") {
			t.Fatalf("display text leaked secret or raw tail: %q", text)
		}
	}
	// Only Op and Detail are public; the raw output is not kept in any form.
	typ := reflect.TypeOf(GitCommandError{})
	var exported []string
	for index := 0; index < typ.NumField(); index++ {
		field := typ.Field(index)
		if field.IsExported() {
			exported = append(exported, field.Name)
		} else if field.Type.Kind() == reflect.String || field.Type.Kind() == reflect.Slice {
			t.Fatalf("GitCommandError has a text field %s that could hold raw output", field.Name)
		}
	}
	if strings.Join(exported, ",") != "Op,Detail" {
		t.Fatalf("GitCommandError exported fields = %v", exported)
	}
	encoded, marshalErr := json.Marshal(err)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if strings.Contains(strings.ToLower(string(encoded)), "not possible") || strings.Contains(string(encoded), "kind") {
		t.Fatalf("encoded error exposes more than the display text: %s", encoded)
	}
	// redactGitError copies the error and must keep the classification.
	if gitFailureKindOf(redactGitError(err, "https://example.invalid/x")) != gitFailureDiverged {
		t.Fatal("redactGitError dropped the classification")
	}
	// Short output keeps its full display text and classification.
	short := newGitCommandError("pull", "fatal: Not possible to fast-forward, aborting.\n", "Updating 1..2\n")
	if short.kind != gitFailureDiverged || short.Detail != "fatal: Not possible to fast-forward, aborting. Updating 1..2" {
		t.Fatalf("short error = %+v", short)
	}
	if timeout := (&GitCommandError{Op: "pull", Detail: "操作超时"}); gitFailureKindOf(timeout) != gitFailureOther {
		t.Fatal("unclassified error has a kind")
	}
}

// Real git against a long local remote: the verdict sits past the display cut
// with and without advice.diverging, and the error still carries it.
func TestGitPullFailureKindSurvivesLongRemotePath(t *testing.T) {
	for _, adviceOff := range []bool{false, true} {
		ctx := context.Background()
		config, manager := newAutoSyncTestManager(t)
		git := manager.Git()
		remote := longBareRemote(t)
		if _, err := git.SetRemote(ctx, remote, "main"); err != nil {
			t.Fatal(err)
		}
		if adviceOff {
			testGitCommand(t, config.VaultPath, "config", "advice.diverging", "false")
		}
		writeGitTestFile(t, config.VaultPath, "global/general/base.md", "# Base\n")
		if _, err := git.Commit(ctx, "base"); err != nil {
			t.Fatal(err)
		}
		if _, err := git.Push(ctx); err != nil {
			t.Fatal(err)
		}
		clone := cloneRemote(t, remote, "other-writer")
		writeGitTestFile(t, clone, "global/general/remote.md", "# Remote\n")
		testGitCommand(t, clone, "add", "-A")
		testGitCommand(t, clone, "commit", "-m", "remote side")
		testGitCommand(t, clone, "push", "origin", "main")
		writeGitTestFile(t, config.VaultPath, "global/general/local.md", "# Local\n")
		if _, err := git.Commit(ctx, "local side"); err != nil {
			t.Fatal(err)
		}

		_, err := git.command(ctx, "pull", "--ff-only", "origin", "main")
		var commandErr *GitCommandError
		if !errors.As(err, &commandErr) {
			t.Fatalf("advice off=%v: pull error = %v", adviceOff, err)
		}
		if commandErr.kind != gitFailureDiverged {
			t.Fatalf("advice off=%v: kind = %d, want diverged; detail %q", adviceOff, commandErr.kind, commandErr.Detail)
		}
		// Proves the case is real: the verdict is not in the display text,
		// and with advice off there is no hint at all.
		lower := strings.ToLower(commandErr.Detail)
		if strings.Contains(lower, "not possible to fast-forward") {
			t.Fatalf("advice off=%v: verdict fits in the display text, path too short: %q", adviceOff, commandErr.Detail)
		}
		if adviceOff && strings.Contains(lower, "hint:") {
			t.Fatalf("advice.diverging=false still printed hints: %q", commandErr.Detail)
		}
		if utf8.RuneCountInString(commandErr.Detail) != 321 {
			t.Fatalf("advice off=%v: detail is %d runes, want the 320 cap", adviceOff, utf8.RuneCountInString(commandErr.Detail))
		}
	}
}
