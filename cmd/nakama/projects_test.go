package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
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
			out = e.mustRun("rules", "--team", id, "--from", "W1")
			if related {
				has(t, out, "custom gateway constraint", "active team keeps original body")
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
	eq(t, len(scope.peers), 2, "concurrent registrations retain each link")
}

func TestNonGitTeamIgnoresBrokenProjectIndex(t *testing.T) {
	e := newEnv(t)
	e.config("noproj")
	if err := os.MkdirAll(projectsDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectsDir(), "relations.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	e.mustFail("up", "--related")
	t.Setenv("FAKE_ANCHOR_CWD", e.root)
	e.mustRun("up")
}

func TestRunningTeamsKeepTheirProjectContext(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	// The entry and peer both declare a relative filename. The process sees a third file.
	peer := filepath.Join(e.root, "peer")
	if out, err := exec.Command("git", "init", "-q", peer).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Chdir(e.root)
	e.rawConfig(`{"default_profile":{"owner":"codex/gpt-6.2-sol","worker":"codex/gpt-6.2-sol","advisor":"none"},"projects":{"demo-repo":{"context_file":"policy.md"},"peer":{"context_file":"policy.md"}}}`)
	write := func(dir, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "policy.md"), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(e.root, "process cwd rules")
	write(e.proj, "entry v1")
	write(peer, "peer v1")
	e.mustRun("project", "init", e.proj, peer)
	e.mustRun("up", "--related")
	first := e.teamID()
	e.mustRun("init", "--team", first)
	rules := func(id string) string { return e.mustRun("rules", "--team", id, "--from", "W1") }
	old := rules(first)
	oldWorker := e.str("roles", "W1", "name")
	deliveries := len(e.prompts(oldWorker))
	eq(t, e.str("schema_version"), "5", "new snapshot team is readable by the stable CLI")
	snap := e.str("context", "file")
	info, err := os.Stat(snap)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, info.Mode().Perm(), os.FileMode(0600), "private snapshot")
	has(t, old, "entry v1", "entry-relative source")
	has(t, old, "peer v1", "peer-relative source")
	hasNot(t, old, "process cwd rules", "independent of invoking directory")
	oldState, err := os.ReadFile(newStore().file(first))
	if err != nil {
		t.Fatal(err)
	}
	write(e.proj, "entry v2")
	write(peer, "peer v2")
	e.mustRun("project", "init", peer, e.proj)
	e.mustRun("up", "--related") // Active anchor.
	splits := e.count("pane", "split")
	t.Setenv("FAKE_ANCHOR_PANE", e.str("roles", "W1", "pane"))
	e.mustFail("up", "--related")
	eq(t, e.count("pane", "split"), splits, "occupied role pane cannot nest a team")
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p2")
	e.mustRun("up", "--related")
	second := newStore().findByAnchor("w0:p2")
	if second == first || second == "" {
		t.Fatal("expected a separate team")
	}
	e.mustRun("init", "--team", second)
	has(t, rules(second), "peer v2", "new team starts with updated peer rules")
	eq(t, len(e.prompts(oldWorker)), deliveries, "new team sends no prompt to existing worker")
	eq(t, rules(first), old, "running team reads its original context")
	after, err := os.ReadFile(newStore().file(first))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, string(after), string(oldState), "other team's creation and initialization do not rewrite state")
}

func TestRegistrationLeavesLegacyTeamAlone(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("up")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	rules := e.mustRun("rules", "--team", id, "--from", "O1")
	f := newStore().file(id)
	before, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	e.mustRun("project", "init", e.proj)
	t.Setenv("FAKE_ANCHOR_PANE", "w0:p2")
	e.mustRun("up")
	other := newStore().findByAnchor("w0:p2")
	e.mustRun("init", "--team", other)
	eq(t, e.mustRun("rules", "--team", id, "--from", "O1"), rules, "running unregistered team keeps its original sources")
	after, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, string(after), string(before), "registration and another team leave the legacy record untouched")
}

func TestUnlinkMissingPeerPreservesOtherLinks(t *testing.T) {
	e := newEnv(t)
	paths := []string{e.proj, filepath.Join(e.root, "old"), filepath.Join(e.root, "keep")}
	for _, p := range paths[1:] {
		if out, err := exec.Command("git", "init", "-q", p).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	e.mustRun(append([]string{"project", "init"}, paths...)...)
	index, err := readProjectIndex()
	if err != nil {
		t.Fatal(err)
	}
	// 一条损坏的直接关联也不能挡住另一对仓库的解除。
	key, _, err := gitProject(e.proj)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := index.entry(key)
	if err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(e.root, "broken")
	index[broken] = json.RawMessage(`3`)
	entry.Peers = append([]string{broken}, entry.Peers...)
	index.put(key, entry)
	b, _ := json.Marshal(index)
	f := filepath.Join(projectsDir(), "relations.json")
	if err := os.WriteFile(f, b, 0600); err != nil {
		t.Fatal(err)
	}
	oldKey, _, err := gitProject(paths[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(paths[1]); err != nil {
		t.Fatal(err)
	}
	e.mustRun("project", "unlink", e.proj, paths[1])
	scope, err := lookupProject(paths[2])
	if err != nil || scope.relationErr != nil {
		t.Fatalf("lookup: %v, %v", err, scope.relationErr)
	}
	eq(t, len(scope.peers), 2, "unaffected repository can resolve both peers")
	index, err = readProjectIndex()
	if err != nil {
		t.Fatal(err)
	}
	old, err := index.entry(oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(old.Peers, key) {
		t.Fatal("reverse link retained")
	}
	entry, err = index.entry(key)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(entry.Peers, oldKey) || !slices.Contains(entry.Peers, broken) || !slices.Contains(entry.Peers, scope.key) {
		t.Fatalf("unexpected remaining links: %v", entry.Peers)
	}
	eq(t, string(index[broken]), "3", "malformed peer retained")
	if !readableFile(projectFile(oldKey)) {
		t.Fatal("unlink removed hand-written context")
	}
}

func TestBrokenRelationsKeepSingleRepositoryRules(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	e.mustRun("project", "init", e.proj)
	key, _, err := gitProject(e.proj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectFile(key), []byte("local-only instruction"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectsDir(), "relations.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	e.mustFail("up", "--related")
	eq(t, e.count("pane", "split"), 0, "cross-repo scope fails before side effects")
	has(t, e.mustRun("up"), "关联索引异常", "single repo shows the error")
	id := e.teamID()
	e.mustRun("init", "--team", id)
	has(t, e.mustRun("rules", "--team", id, "--from", "O1"), "local-only instruction", "retains project constraints")
	has(t, e.mustRun("up", "--related"), "--related 仅在新建编组时生效", "existing scope stays frozen")
}

func TestLookupDistinguishesGitFailure(t *testing.T) {
	e := newEnv(t)
	e.config("normal")
	t.Setenv("FAKE_ANCHOR_CWD", e.root)
	has(t, e.mustFail("up", "--related"), "--related 需要在 Git 工作树内建组", "non-Git diagnostic")
	t.Setenv("PATH", t.TempDir())
	_, err := lookupProject(e.proj)
	if err == nil || !strings.Contains(err.Error(), "git") {
		t.Fatalf("missing git: %v", err)
	}
}

// 新建的项目上下文模板含「长期约定」「已否决方案」两个空节；重复登记保留用户已编辑的原文件。
func TestProjectTemplateHasDecisionSections(t *testing.T) {
	heads := map[string][2]string{
		"zh": {"## 长期约定", "## 已否决方案"},
		"en": {"## Long-term conventions", "## Rejected options"},
	}
	for lang, h := range heads {
		t.Run(lang, func(t *testing.T) {
			t.Setenv("NAKAMA_LANG", lang)
			e := newEnv(t)
			e.config("normal")
			peer := filepath.Join(e.root, "peer")
			if out, err := exec.Command("git", "init", "-q", peer).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			e.mustRun("project", "init", e.proj, peer)
			key, _, err := gitProject(e.proj)
			if err != nil {
				t.Fatal(err)
			}
			file := projectFile(key)
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			has(t, string(b), h[0], "模板含长期约定空节")
			has(t, string(b), h[1], "模板含已否决方案空节")
			if err := os.WriteFile(file, []byte("custom gateway constraint"), 0600); err != nil {
				t.Fatal(err)
			}
			e.mustRun("project", "init", e.proj, peer)
			b, _ = os.ReadFile(file)
			eq(t, string(b), "custom gateway constraint", "重复登记保留原文件")
		})
	}
}
