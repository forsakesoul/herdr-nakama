package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProjectFirstRun(t *testing.T) {
	e := newEnv(t)
	t.Chdir(e.root)
	t.Setenv("HERDR_PLUGIN_CONFIG_DIR", "new config")
	if !filepath.IsAbs(projectsDir()) {
		t.Fatal("first-use command must work from another shell")
	}
	e.config("noproj")
	e.anchorEnv(t)
	withTTY(t, true)
	ok, out := e.pick("\n\n\n\nn\n")
	if !ok {
		t.Fatal(out)
	}
	has(t, out, " project init "+posixQuote(realPath(e.proj)), "picker offers setup before creating a team")
	if _, err := os.Stat(projectsDir()); !os.IsNotExist(err) {
		t.Fatal("picker wrote project config", err)
	}
	has(t, e.mustFail("up", "--related"), "nakama project init", "CLI offers setup")
	eq(t, e.count("pane", "split"), 0, "missing relation creates no team")
	has(t, e.mustRun("up"), " project init ", "plain up can proceed without registration")
}

func TestProjectScopeAcrossWorktrees(t *testing.T) {
	for _, related := range []bool{false, true} {
		name := "single"
		if related {
			name = "related"
		}
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.config("normal")
			git := func(dir string, args ...string) {
				t.Helper()
				if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			peer := filepath.Join(e.root, "portal app")
			if err := os.Mkdir(peer, 0700); err != nil {
				t.Fatal(err)
			}
			git(peer, "init", "-q")
			// Enter the related repo through a linked worktree, reversing registration order.
			git(peer, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "initial")
			wt := filepath.Join(e.root, "portal task")
			git(peer, "worktree", "add", "--detach", wt)
			out := e.mustRun("project", "init", e.proj, peer)
			key, _, err := gitProject(e.proj)
			if err != nil {
				t.Fatal(err)
			}
			file := projectFile(key)
			has(t, out, file, "prints absolute editable context path")
			if err := os.WriteFile(file, []byte("custom gateway constraint"), 0600); err != nil {
				t.Fatal(err)
			}
			e.mustRun("project", "init", peer, e.proj)
			e.proj = wt
			t.Setenv("FAKE_ANCHOR_CWD", wt)
			e.anchorEnv(t)
			withTTY(t, true)
			answer := "\n"
			if related {
				answer = "y\n"
			}
			ok, out := e.pick(answer + "\n\n\ncc\n\ny\n")
			if !ok {
				t.Fatal(out)
			}
			has(t, out, "[y/N]", "picker offers related mode")
			hasNot(t, out, " project init ", "registered repo skips first-use hint")
			id := e.teamID()
			e.mustRun("init", "--team", id)
			for _, role := range []string{"O1", "W1", "A1"} {
				t.Setenv("HERDR_PANE_ID", e.str("roles", role, "pane"))
				for _, prompt := range []string{e.prompts(e.str("roles", role, "name"))[0], e.mustRun("rules", "--team", id, "--from", role)} {
					has(t, prompt, realPath(wt), "uses active worktree")
					if related {
						has(t, prompt, "custom gateway constraint", "preserves edited context across registration")
						has(t, prompt, e.ctx, "includes existing configured context of peer")
					} else {
						hasNot(t, prompt, file, "single mode omits peer")
						hasNot(t, prompt, e.ctx, "single mode omits peer legacy context")
					}
				}
			}
			if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HERDR_PANE_ID", e.str("roles", "W1", "pane"))
			if related {
				e.mustFail("rules", "--team", id, "--from", "W1")
			} else {
				e.mustRun("rules", "--team", id, "--from", "W1")
			}
		})
	}
}

func TestConcurrentProjectRegistrationKeepsBothLinks(t *testing.T) {
	e := newEnv(t)
	var peers []string
	for _, name := range []string{"portal", "worker"} {
		dir := filepath.Join(e.root, name)
		if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		peers = append(peers, dir)
	}
	results := make(chan string, len(peers))
	for _, peer := range peers {
		go func() {
			ok, out := e.run("project", "init", e.proj, peer)
			if ok {
				out = ""
			}
			results <- out
		}()
	}
	for range peers {
		if out := <-results; out != "" {
			t.Fatal(out)
		}
	}
	scope, err := lookupProject(e.proj)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(scope.index[scope.key].Peers), 2, "concurrent registrations retain each link")
}
