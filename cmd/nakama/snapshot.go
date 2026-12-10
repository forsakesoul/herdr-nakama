package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	s, err := takeSnapshot(repo, base, pathspec)
	if err != nil {
		return a.fail("%v", err)
	}
	b, _ := json.Marshal(s)
	fmt.Fprintln(a.stdout, string(b))
	return nil
}

// takeSnapshot 只读地计算快照；paths 为 nil 表示全树（Paths="*"）。只返回 error，由调用方决定呈现方式。
func takeSnapshot(repo, base string, paths []string) (snapshot, error) {
	real, err := filepath.EvalSymlinks(repo)
	if err == nil {
		real, err = filepath.Abs(real)
	}
	if err != nil {
		return snapshot{}, fmt.Errorf(L("无法解析仓库路径：%v"), err)
	}
	var env []string // 临时 index 副本：git diff 会顺手刷新并回写 index，副本让真实 index 一字节不动。
	git := func(args ...string) *exec.Cmd {
		c := exec.Command("git", append([]string{"-C", real}, args...)...)
		c.Env = append(os.Environ(), env...)
		return c
	}
	out := func(args ...string) (string, error) {
		b, err := git(args...).Output()
		return strings.TrimSpace(string(b)), gitErr(err)
	}
	top, err := out("rev-parse", "--show-toplevel")
	if err != nil {
		return snapshot{}, fmt.Errorf(L("%s 不是 Git 工作树。"), real)
	}
	// 子目录会让 diff（全仓）与 ls-files（仅当前目录）的范围不一致；SameFile 免受大小写不敏感文件系统影响。
	ts, e1 := os.Stat(top)
	rs, e2 := os.Stat(real)
	if e1 != nil || e2 != nil || !os.SameFile(ts, rs) {
		return snapshot{}, fmt.Errorf(L("--repo 必须是 Git 工作树根目录：%s"), real)
	}
	s := snapshot{Repo: real, Untracked: []snapFile{}}
	if s.Base, err = out("rev-parse", "--verify", "--end-of-options", base+"^{commit}"); err != nil {
		return snapshot{}, fmt.Errorf(L("无法解析 base：%s"), base)
	}
	if s.Head, err = out("rev-parse", "--verify", "HEAD"); err != nil {
		return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), err)
	}
	idx, err := out("rev-parse", "--git-path", "index")
	if err != nil {
		return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), err)
	}
	if !filepath.IsAbs(idx) {
		idx = filepath.Join(real, idx)
	}
	if fi, err := os.Stat(idx); err == nil { // 真实 index 不存在时不设置变量
		data, err := os.ReadFile(idx)
		if err != nil {
			return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), err)
		}
		tmp, err := os.MkdirTemp("", "nakama-snapshot-")
		if err != nil {
			return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), err)
		}
		defer os.RemoveAll(tmp)
		cp := filepath.Join(tmp, "index")
		// 副本必须保留 mtime：git 用 index 的 mtime 判断“racily clean”条目，mtime 变新会漏掉同秒内的同长度修改。
		if err := os.WriteFile(cp, data, 0o600); err != nil || os.Chtimes(cp, fi.ModTime(), fi.ModTime()) != nil {
			return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), fmt.Sprint("copy index ", err))
		}
		env = []string{"GIT_INDEX_FILE=" + cp}
	}
	spec := []string{}
	if paths == nil {
		s.Paths = "*"
	} else {
		s.Paths = paths
		spec = append([]string{"--"}, paths...)
	}

	// 默认配置下与 owner.md 的手工命令 `git diff --binary --full-index <base> -- <paths>` 逐字节一致；
	// 额外三个参数只是不让 color、外部 diff、textconv 配置改变输出。流式计算，不把整个 patch 读进内存。
	diff := git(append([]string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--binary", "--full-index", s.Base}, spec...)...)
	var derr strings.Builder
	diff.Stderr = &derr
	pipe, err := diff.StdoutPipe()
	if err != nil {
		return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), err)
	}
	if err := diff.Start(); err != nil {
		return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), err)
	}
	h := sha256.New()
	_, cerr := io.Copy(h, pipe)
	if werr := diff.Wait(); werr != nil || cerr != nil {
		msg := strings.TrimSpace(derr.String())
		if msg == "" {
			msg = fmt.Sprint(werr, cerr)
		}
		return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), msg)
	}
	s.PatchSha = hex.EncodeToString(h.Sum(nil))

	lsb, err := git(append([]string{"ls-files", "--others", "--exclude-standard", "-z"}, spec...)...).Output()
	if err != nil {
		return snapshot{}, fmt.Errorf(L("git 调用失败：%v"), gitErr(err))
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
			return snapshot{}, fmt.Errorf(L("无法计算 untracked 文件指纹 %s：%v"), n, err)
		}
		s.Untracked = append(s.Untracked, snapFile{Path: n, Sha256: sum})
	}
	return s, nil
}

// gitErr 把 git 自己的 stderr 带进错误，免得只剩 "exit status 128"。
func gitErr(err error) error {
	var x *exec.ExitError
	if errors.As(err, &x) {
		if m := strings.TrimSpace(string(x.Stderr)); m != "" {
			return errors.New(m)
		}
	}
	return err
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
		return "", fmt.Errorf("%s", L("不支持的文件类型（只支持普通文件与符号链接；可能是嵌套 Git 仓库，可以加入 .gitignore 或用 --paths 排除）"))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
