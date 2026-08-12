//
// Date: 2026-06-15
// Author: Spicer Matthews (spicer@cloudmanic.com)
// Copyright: 2026 Cloudmanic Labs, LLC. All rights reserved.
//

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// launchProjects is the Projects action's entry point. herdr runs it server-side
// (from the plugin action / keybinding), so it has no terminal of its own. It
// asks herdr to open the projects browser as a zoomed plugin pane (the `picker`
// entrypoint in herdr-plugin.toml). herdr creates and tears down that pane for
// us, so — unlike the old design — there is no throwaway workspace to manage.
func launchProjects() {
	// HERDR_BIN_PATH points at the running herdr binary; it is the portable way to
	// call back into the CLI from a plugin command.
	herdr := os.Getenv("HERDR_BIN_PATH")
	if herdr == "" {
		herdr = "herdr"
	}

	cmd := exec.Command(herdr, "plugin", "pane", "open",
		"--plugin", pluginID,
		"--entrypoint", paneEntrypoint("picker"),
		"--placement", "zoomed",
	)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		errExit("could not open the projects browser:", err)
	}
}

// runProjectsUI renders the full-screen projects browser. It runs inside the
// zoomed pane herdr opens for the `picker` entrypoint (which has a real
// terminal), loads the projects, and — when one is chosen — spins up its
// workspace. On cancel it simply exits and herdr tears the pane down.
func runProjectsUI() {
	projects, err := loadProjects()
	if err != nil {
		// Leave the pane open so the user can read the config error.
		errExit(err)
	}

	cfg, err := loadPluginConfig()
	if err != nil {
		errExit(err)
	}

	dir, _ := projectsConfigDir()

	// WithMouseCellMotion enables click/release/wheel events so a project can be
	// opened with the mouse. herdr forwards these to us once we ask for them;
	// until then it keeps the mouse for its own pane focus/selection.
	p := tea.NewProgram(newProjectsModel(projects, dir, cfg.Worktree.BranchPrefix), tea.WithAltScreen(), tea.WithMouseCellMotion())
	result, err := p.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "herdr-plus:", err)
	}

	m, ok := result.(projectsModel)
	if !ok || m.chosen == nil {
		// Cancelled (or the program never produced a model) — nothing to do; herdr
		// closes the pane when this process exits.
		return
	}

	client, err := newHerdrClient()
	if err != nil {
		errExit(err)
	}
	if m.worktree {
		if err := openProjectAsWorktree(client, *m.chosen, m.branch); err != nil {
			errExit("could not open project as worktree:", err)
		}
		return
	}
	if err := openProject(client, *m.chosen); err != nil {
		errExit("could not open project:", err)
	}
}

// openProject turns a project into a live herdr workspace: it creates a focused
// workspace rooted at the project's working directory and lays out its tabs and
// panes, running each startup command. Creating the focused workspace switches
// the user to it; the picker pane this was launched from is then torn down by
// herdr when runProjectsUI exits.
func openProject(client *herdrClient, p Project) error {
	dir, err := p.expandedWorkingDir()
	if err != nil {
		return err
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("working directory does not exist: %s", dir)
	}

	// Check the tabs' own directories while nothing exists yet, so a project with
	// one bad path fails outright instead of leaving an empty workspace behind.
	// layoutTabs runs the same check for the worktree path, whose workspace herdr
	// has already created by the time we are called.
	if _, err := resolveTabDirs(dir, p.Tabs); err != nil {
		return err
	}

	ws, rootTab, rootPane, err := client.workspaceCreate(dir, p.Name, true)
	if err != nil {
		return fmt.Errorf("create workspace: %w", err)
	}

	// Lay the project's tabs into the new workspace. The project's directory is
	// the base a tab's own working_dir is resolved against.
	return layoutTabs(client, ws, rootTab, rootPane, dir, p.Tabs)
}

// openProjectAsWorktree creates a git worktree from the project's working
// directory instead of opening the project as a normal workspace. It resolves and
// validates the directory, confirms it is inside a git work tree (worktrees
// require one — a clearer error than herdr's if not), and asks herdr to create the
// worktree, focused. The new workspace's tabs are not laid out here: herdr's
// worktree.created event drives the worktree auto-layout, so a matching file in
// worktrees/ fills the workspace. Without one the worktree opens bare — the
// project's own [[tabs]] are not used for this path.
func openProjectAsWorktree(client *herdrClient, p Project, branch string) error {
	// filepath.Abs already returns an absolute path (or an error), so no separate
	// IsAbs check is needed after it.
	expanded, err := p.expandedWorkingDir()
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	dir, err := filepath.Abs(expanded)
	if err != nil {
		return fmt.Errorf("resolve working directory: %w", err)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("working directory does not exist: %s", dir)
	}
	if !isInsideGitWorkTree(dir) {
		return fmt.Errorf("not a git repository: %s (opening as a worktree requires one)", dir)
	}
	return client.worktreeCreate(dir, branch, true)
}

// isInsideGitWorkTree reports whether dir is inside a git work tree, so
// openProjectAsWorktree can give a clear error before asking herdr to create a
// worktree there. It shells out to git: when git runs and reports the directory is
// not a work tree it returns false, but when git cannot be run at all (not
// installed / not on PATH) it returns true, deferring the real check to herdr
// rather than blocking on git's absence.
func isInsideGitWorkTree(dir string) bool {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--is-inside-work-tree").Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return false // git ran and said this is not a work tree
		}
		return true // git could not run — let herdr make the call
	}
	return strings.TrimSpace(string(out)) == "true"
}

// resolveTabDirs resolves each tab's own working_dir against baseDir and confirms
// it exists, returning a slice parallel to tabs — an entry is empty where the tab
// named no directory and simply inherits the workspace's. It runs before any tab
// is created so a directory missing on this machine fails the whole layout
// instead of leaving a half-built workspace behind: a project file is shared
// across machines, and a tab pointed at a folder that is not there should say so
// rather than quietly open somewhere else.
func resolveTabDirs(baseDir string, tabs []ProjectTab) ([]string, error) {
	dirs := make([]string, len(tabs))
	for i, t := range tabs {
		dir, err := t.resolvedWorkingDir(baseDir)
		if err != nil {
			return nil, fmt.Errorf("tab %q: %w", t.Name, err)
		}
		if dir == "" {
			continue
		}
		if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("tab %q: working directory does not exist: %s", t.Name, dir)
		}
		dirs[i] = dir
	}
	return dirs, nil
}

// reRootPane replaces a tab's root pane with one rooted at dir, returning the new
// pane's id. A pane's directory is fixed when it is spawned and herdr has no call
// to change it afterwards, so a first tab that wants its own working_dir cannot
// reuse the root pane the workspace was created with — it splits off a
// replacement and closes the original. Only the first tab needs this; every later
// tab is created with its directory already set.
func reRootPane(client *herdrClient, paneID, dir string) (string, error) {
	rooted, err := client.paneSplit(paneID, SplitRight, 0, dir, false)
	if err != nil {
		return "", err
	}
	// Closing the pane the split came from leaves the replacement filling the tab,
	// and moves focus onto it.
	if err := client.closePane(paneID); err != nil {
		return "", err
	}
	return rooted, nil
}

// layoutTabs lays an ordered list of tabs — each with its panes and optional
// startup commands — into an existing workspace whose root tab and root pane are
// rootTab and rootPane. baseDir is the directory that workspace was created in:
// tabs without a working_dir of their own stay there, and the ones that have it
// resolve against it. tab[0] reuses the root tab (renamed) and root pane; each
// later tab is created without focus so the first stays in front while the rest
// spin up. Within a tab the first pane is the tab's root and each later pane is
// split off the previous one. Every startup command is run last, once all panes
// exist, paced to its freshly spawned shell.
func layoutTabs(client *herdrClient, ws, rootTab, rootPane, baseDir string, tabs []ProjectTab) error {
	dirs, err := resolveTabDirs(baseDir, tabs)
	if err != nil {
		return err
	}

	// pendingRun pairs a pane with the command it should run once all panes exist.
	type pendingRun struct {
		pane    string
		command string
	}
	var runs []pendingRun

	for i, t := range tabs {
		// Every tab names its directory outright, falling back to the workspace's.
		// Leaving it out is not the same as passing the workspace's own: herdr opens
		// a directory-less tab where the *active* pane sits, so one tab that moved
		// (a re-rooted first tab, below) would otherwise drag every later tab along
		// with it.
		dir := dirs[i]
		if dir == "" {
			dir = baseDir
		}

		tabRoot := rootPane
		if i == 0 {
			if err = client.tabRename(rootTab, t.Name); err != nil {
				return fmt.Errorf("rename root tab: %w", err)
			}
			if dirs[i] != "" && dirs[i] != baseDir {
				tabRoot, err = reRootPane(client, rootPane, dirs[i])
				if err != nil {
					return fmt.Errorf("open tab %q in %s: %w", t.Name, dirs[i], err)
				}
			}
		} else {
			_, tabRoot, err = client.tabCreate(ws, t.Name, dir, false)
			if err != nil {
				return fmt.Errorf("create tab %q: %w", t.Name, err)
			}
		}

		prev := tabRoot
		for j, pane := range t.effectivePanes() {
			paneID := tabRoot
			if j > 0 {
				paneID, err = client.paneSplit(prev, pane.Split, pane.splitRatio(), dir, false)
				if err != nil {
					return fmt.Errorf("split pane %d in tab %q: %w", j+1, t.Name, err)
				}
			}
			if lbl := strings.TrimSpace(pane.Label); lbl != "" {
				if err := client.paneRename(paneID, lbl); err != nil {
					// Labeling is cosmetic — warn but keep building the workspace.
					fmt.Fprintf(os.Stderr, "herdr-plus: failed to label pane %d in tab %q: %v\n", j+1, t.Name, err)
				}
			}
			if strings.TrimSpace(pane.Command) != "" {
				runs = append(runs, pendingRun{pane: paneID, command: pane.Command})
			}
			prev = paneID
		}
	}

	// Run each tab's startup command. runCommand paces itself to each freshly
	// spawned shell — waiting for its prompt, typing the command, then submitting
	// with a real Enter key — so the apps (claude, lazygit, …) actually start
	// instead of sitting unsubmitted at the prompt for the user to press Enter.
	for _, r := range runs {
		if err := client.runCommand(r.pane, r.command); err != nil {
			return fmt.Errorf("run command in pane %s: %w", r.pane, err)
		}
	}
	return nil
}
