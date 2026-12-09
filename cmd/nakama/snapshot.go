package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type snapFile struct {
	Path   string `json:"path"`
	Sha256 string `json:"sha256"`
}

type snapshot struct {
	Repo      string     `json:"repo"`
	Base      string     `json:"base"`
	Head      string     `json:"head"`
	Paths     any        `json:"paths"` // []string 或 "*"
	PatchSha  string     `json:"patch_sha256"`
	Untracked []snapFile `json:"untracked"`
}

// cmdSnapshot 只读：用 git diff / ls-files 生成“代码未变”的指纹，不写文件、不动 index。
func (a *app) cmdSnapshot(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama snapshot --repo <路径> --base <rev> (--paths p1,p2 | --all)\n"), []string{"--repo", "--base", "--paths"}, []string{"--all"})
	if help || err != nil {
		return err
	}
	repo, base, paths := first(v["--repo"]), first(v["--base"]), first(v["--paths"])
	_, all := v["--all"]
	if repo == "" || base == "" {
		return a.fail(L("--repo 与 --base 必须提供。"))
	}
	if all == (paths != "") {
		return a.fail(L("--paths 与 --all 必须二选一。"))
	}
	var pathspec []string
	if !all {
		for _, p := range strings.Split(paths, ",") {
			if p == "" {
				return a.fail(L("--paths 含空路径。"))
			}
			pathspec = append(pathspec, p)
		}
	}
	real, err := filepath.EvalSymlinks(repo)
	if err == nil {
		real, err = filepath.Abs(real)
	}
	if err != nil {
		return a.fail(L("无法解析仓库路径：%v"), err)
	}
	git := func(args ...string) *exec.Cmd { return exec.Command("git", append([]string{"-C", real}, args...)...) }
	out := func(args ...string) (string, error) {
		b, err := git(args...).Output()
		return strings.TrimSpace(string(b)), err
	}
	top, err := out("rev-parse", "--show-toplevel")
	if err != nil {
		return a.fail(L("%s 不是 Git 工作树。"), real)
	}
	if t, err := filepath.EvalSymlinks(top); err != nil || t != real {
		// 子目录会让 diff（全仓）与 ls-files（仅当前目录）的范围不一致。
		return a.fail(L("--repo 必须是 Git 工作树根目录：%s"), real)
	}
	s := snapshot{Repo: real, Untracked: []snapFile{}}
	if s.Base, err = out("rev-parse", "--verify", "--end-of-options", base+"^{commit}"); err != nil {
		return a.fail(L("无法解析 base：%s"), base)
	}
	if s.Head, err = out("rev-parse", "--verify", "HEAD"); err != nil {
		return a.fail(L("git 调用失败：%v"), err)
	}
	spec := []string{}
	if all {
		s.Paths = "*"
	} else {
		s.Paths = pathspec
		spec = append([]string{"--"}, pathspec...)
	}

	// 与 owner.md 的手工命令同参数；流式计算，不把整个 patch 读进内存。
	diff := git(append([]string{"diff", "--binary", "--full-index", s.Base}, spec...)...)
	pipe, err := diff.StdoutPipe()
	if err != nil {
		return a.fail(L("git 调用失败：%v"), err)
	}
	if err := diff.Start(); err != nil {
		return a.fail(L("git 调用失败：%v"), err)
	}
	h := sha256.New()
	_, cerr := io.Copy(h, pipe)
	if werr := diff.Wait(); werr != nil || cerr != nil {
		return a.fail(L("git 调用失败：%v"), fmt.Sprint(werr, cerr))
	}
	s.PatchSha = hex.EncodeToString(h.Sum(nil))

	lsb, err := git(append([]string{"ls-files", "--others", "--exclude-standard", "-z"}, spec...)...).Output()
	if err != nil {
		return a.fail(L("git 调用失败：%v"), err)
	}
	var names []string
	for _, n := range strings.Split(string(lsb), "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		sum, err := fileDigest(filepath.Join(real, n))
		if err != nil {
			return a.fail(L("无法计算 untracked 文件指纹 %s：%v"), n, err)
		}
		s.Untracked = append(s.Untracked, snapFile{Path: n, Sha256: sum})
	}
	b, _ := json.Marshal(s)
	fmt.Fprintln(a.stdout, string(b))
	return nil
}

// 普通文件按内容；符号链接按 readlink 目标字符串（与 git 一致，不跟随）；其他类型报错。
func fileDigest(p string) (string, error) {
	fi, err := os.Lstat(p)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		t, err := os.Readlink(p)
		if err != nil {
			return "", err
		}
		h.Write([]byte(t))
	case fi.Mode().IsRegular():
		f, err := os.Open(p)
		if err != nil {
			return "", err
		}
		defer f.Close()
		if _, err := io.Copy(h, f); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("%s", L("不支持的文件类型（只支持普通文件与符号链接）"))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
