package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func snapGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, b)
	}
	return string(b)
}

func snapRepo(t *testing.T) (dir, base string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	dir, _ = filepath.EvalSymlinks(t.TempDir())
	snapGit(t, dir, "init", "-q")
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored.txt\n.nakama/\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.txt"), []byte("b\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0, 1, 2, 3}, 0o644)
	snapGit(t, dir, "add", ".")
	snapGit(t, dir, "commit", "-qm", "base")
	return dir, strings.TrimSpace(snapGit(t, dir, "rev-parse", "HEAD"))
}

func runSnap(t *testing.T, args ...string) (snapshot, string, error) {
	t.Helper()
	var out, errb syncBuf
	a := &app{stdout: &out, stderr: &errb}
	err := a.dispatch(append([]string{"snapshot"}, args...))
	var s snapshot
	if err == nil {
		if e := json.Unmarshal([]byte(out.String()), &s); e != nil {
			t.Fatalf("输出不是 JSON：%q", out.String())
		}
	}
	return s, errb.String(), err
}

func snapKey(s snapshot) string { b, _ := json.Marshal(s); return string(b) }

func TestSnapshotDetectsChanges(t *testing.T) {
	dir, base := snapRepo(t)
	s0, _, err := runSnap(t, "--repo", dir, "--base", base, "--all")
	if err != nil {
		t.Fatal(err)
	}
	eq(t, s0.Repo, dir, "repo 为 realpath")
	eq(t, s0.Base, base, "base 为完整 SHA")
	eq(t, s0.Head, base, "head")
	eq(t, s0.Paths, any("*"), "--all 时 paths 为 *")
	eq(t, len(s0.Untracked), 0, "干净仓库无 untracked")

	// 忽略的文件（含 .nakama/）不改变快照。
	os.WriteFile(filepath.Join(dir, "ignored.txt"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(dir, ".nakama"), 0o755)
	os.WriteFile(filepath.Join(dir, ".nakama/x"), []byte("x"), 0o644)
	s, _, _ := runSnap(t, "--repo", dir, "--base", base, "--all")
	eq(t, snapKey(s), snapKey(s0), "被忽略的文件不计入")

	// unstaged、staged、untracked 都会改变快照。
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a2\n"), 0o644)
	su, _, _ := runSnap(t, "--repo", dir, "--base", base, "--all")
	if su.PatchSha == s0.PatchSha {
		t.Error("unstaged 修改应改变 patch")
	}
	snapGit(t, dir, "add", "a.txt")
	ss, _, _ := runSnap(t, "--repo", dir, "--base", base, "--all")
	eq(t, ss.PatchSha, su.PatchSha, "同一内容 staged 与 unstaged 的 patch（相对 base）一致")
	os.WriteFile(filepath.Join(dir, "new.txt"), []byte("n"), 0o644)
	sn, _, _ := runSnap(t, "--repo", dir, "--base", base, "--all")
	eq(t, len(sn.Untracked), 1, "新增 untracked")
	eq(t, sn.Untracked[0].Path, "new.txt", "untracked 路径")
	sum := sha256.Sum256([]byte("n"))
	eq(t, sn.Untracked[0].Sha256, hex.EncodeToString(sum[:]), "untracked 内容 sha256")

	// --paths 范围外的改动不影响快照。
	p1, _, _ := runSnap(t, "--repo", dir, "--base", base, "--paths", "b.txt")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a3\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "other.txt"), []byte("o"), 0o644)
	p2, _, _ := runSnap(t, "--repo", dir, "--base", base, "--paths", "b.txt")
	eq(t, snapKey(p2), snapKey(p1), "范围外改动不改变快照")
	has(t, snapKey(p1), `"paths":["b.txt"]`, "paths 原样回显")
}

func TestSnapshotPatchMatchesManualCommand(t *testing.T) {
	dir, base := snapRepo(t)
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{9, 8, 7, 0}, 0o644)
	for _, tc := range []struct {
		args []string
		spec []string
	}{{[]string{"--all"}, nil}, {[]string{"--paths", "a.txt,bin.dat"}, []string{"--", "a.txt", "bin.dat"}}} {
		s, _, err := runSnap(t, append([]string{"--repo", dir, "--base", base}, tc.args...)...)
		if err != nil {
			t.Fatal(err)
		}
		b, err := exec.Command("git", append([]string{"-C", dir, "diff", "--binary", "--full-index", base}, tc.spec...)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		eq(t, s.PatchSha, hex.EncodeToString(sum[:]), "与手工 git diff 的 sha256 一致 "+strings.Join(tc.args, " "))
	}
}

func TestSnapshotSymlinkUsesTarget(t *testing.T) {
	dir, base := snapRepo(t)
	if err := os.Symlink("target/does-not-exist", filepath.Join(dir, "link")); err != nil {
		t.Skip("无法创建符号链接")
	}
	s, _, err := runSnap(t, "--repo", dir, "--base", base, "--all")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("target/does-not-exist"))
	eq(t, len(s.Untracked), 1, "符号链接列入 untracked")
	eq(t, s.Untracked[0].Sha256, hex.EncodeToString(sum[:]), "按 readlink 目标字符串计算，不跟随")
}

func TestSnapshotErrors(t *testing.T) {
	dir, base := snapRepo(t)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"base 无效", []string{"--repo", dir, "--base", "no-such-rev", "--all"}, "无法解析 base"},
		{"paths 与 all 同给", []string{"--repo", dir, "--base", base, "--all", "--paths", "a.txt"}, "二选一"},
		{"都没给", []string{"--repo", dir, "--base", base}, "二选一"},
		{"空路径", []string{"--repo", dir, "--base", base, "--paths", "a.txt,"}, "空路径"},
		{"缺 repo", []string{"--base", base, "--all"}, "必须提供"},
		{"非 git", []string{"--repo", t.TempDir(), "--base", base, "--all"}, "不是 Git 工作树"},
		{"子目录", []string{"--repo", filepath.Join(dir, "sub"), "--base", base, "--all"}, "无法解析仓库路径"},
	}
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	for _, c := range cases {
		if c.name == "子目录" {
			c.want = "工作树根目录"
		}
		_, msg, err := runSnap(t, c.args...)
		if err == nil || !strings.Contains(msg, c.want) {
			t.Errorf("%s：err=%v msg=%q 应含 %q", c.name, err, msg, c.want)
		}
	}
}
