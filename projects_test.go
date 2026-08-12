//
// Date: 2026-07-05
// Author: Spicer Matthews (spicer@cloudmanic.com)
// Copyright: 2026 Cloudmanic Labs, LLC. All rights reserved.
//

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestIsInsideGitWorkTree confirms the pre-flight check openProjectAsWorktree uses
// before creating a worktree: a plain directory is not a work tree, while a
// git-initialized one is.
func TestIsInsideGitWorkTree(t *testing.T) {
	// A fresh temp dir with no git repo is not inside a work tree.
	plain := t.TempDir()
	if isInsideGitWorkTree(plain) {
		t.Fatalf("expected %s to not be inside a git work tree", plain)
	}

	// A git-initialized dir is. Skip (rather than fail) if git can't init here, so
	// the suite still runs in an environment without a usable git.
	repo := t.TempDir()
	if out, err := exec.Command("git", "-C", repo, "init").CombinedOutput(); err != nil {
		t.Skipf("git init unavailable, skipping: %v (%s)", err, out)
	}
	if !isInsideGitWorkTree(repo) {
		t.Fatalf("expected %s to be inside a git work tree", repo)
	}
}

// TestResolveTabDirs confirms the pre-flight every layout runs: a tab without a
// working_dir resolves to nothing (it inherits the workspace's), a relative one
// is anchored to the base directory, and a directory that does not exist fails
// the whole layout before a single tab is created.
func TestResolveTabDirs(t *testing.T) {
	base := t.TempDir()
	nested := filepath.Join(base, "api")
	if err := os.Mkdir(nested, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	dirs, err := resolveTabDirs(base, []ProjectTab{
		{Name: "shell"},
		{Name: "api", WorkingDir: "./api"},
		{Name: "root", WorkingDir: base},
	})
	if err != nil {
		t.Fatalf("resolveTabDirs returned error: %v", err)
	}
	if dirs[0] != "" {
		t.Fatalf("tab without working_dir = %q, want empty", dirs[0])
	}
	if dirs[1] != nested {
		t.Fatalf("relative working_dir = %q, want %q", dirs[1], nested)
	}
	if dirs[2] != base {
		t.Fatalf("absolute working_dir = %q, want %q", dirs[2], base)
	}

	missing := []ProjectTab{{Name: "docs", WorkingDir: "./not-here"}}
	if _, err := resolveTabDirs(base, missing); err == nil {
		t.Fatal("expected an error for a working_dir that does not exist")
	}

	// A file is not a directory a pane can start in.
	file := filepath.Join(base, "notes.md")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, err := resolveTabDirs(base, []ProjectTab{{Name: "notes", WorkingDir: file}}); err == nil {
		t.Fatal("expected an error for a working_dir that is a file")
	}
}
