package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/ChinaKai/AHA2/internal/instancelock"
	"github.com/ChinaKai/AHA2/internal/store"
	"github.com/ChinaKai/AHA2/internal/workspace"
)

func worktreesCommand(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: aha2 worktrees inspect|prune [--repo <primary-checkout>] [--data-dir <path>]"
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	if len(args) == 0 || (args[0] != "inspect" && args[0] != "prune") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	prune := args[0] == "prune"
	flags := flag.NewFlagSet("aha2 worktrees "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	repo := flags.String("repo", ".", "primary Git checkout on this host")
	dataDir := flags.String("data-dir", envOr("AHA2_DATA_DIR", ".data"), "data directory for this AHA2 instance (stop the service before pruning)")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dbPath := filepath.Join(*dataDir, "aha2.db")
	if prune {
		if _, err := os.Stat(dbPath); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		lock, err := instancelock.Acquire(*dataDir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer lock.Close()
	}
	db, err := store.OpenReadOnly(ctx, dbPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer db.Close()
	tasks, err := db.ListTasks(ctx, "")
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	result, err := workspace.OrphanWorktrees(ctx, *repo, tasks, prune)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
