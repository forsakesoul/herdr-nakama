package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

type projectEntry struct {
	Root  string   `json:"worktree"`
	Peers []string `json:"related,omitempty"`
}

var errNotGit = errors.New("not a Git worktree")

// gitEnv 去掉会改变仓库定位的 GIT_* 变量：否则 cwd 不在本仓时，调用方环境可把它伪装成别的仓库。
var gitLocatorVars = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true, "GIT_INDEX_FILE": true,
	"GIT_CEILING_DIRECTORIES": true, "GIT_DISCOVERY_ACROSS_FILESYSTEM": true, "GIT_NAMESPACE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
}

func gitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); !gitLocatorVars[k] {
			env = append(env, kv)
		}
	}
	return env
}

// 同仓 worktree 共用 Git 公共目录；独立克隆分别登记。
func gitProject(dir string) (key, root string, err error) {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel")
	cmd.Env = append(gitEnv(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			msg := strings.TrimSpace(string(exit.Stderr))
			if strings.HasPrefix(msg, "fatal: not a git repository (or any ") {
				return "", "", fmt.Errorf("%s: %w", dir, errNotGit)
			}
			if msg != "" {
				err = errors.New(msg)
			}
		}
		return "", "", fmt.Errorf("%s: %w", dir, err)
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != 2 || !filepath.IsAbs(lines[0]) || !filepath.IsAbs(lines[1]) {
		return "", "", fmt.Errorf(L("无法识别 Git 工作树：%s"), dir)
	}
	return realPath(lines[0]), realPath(lines[1]), nil
}

func projectsDir() string {
	// 首次登记时配置目录可能还不存在。
	dir, err := filepath.Abs(filepath.Dir(configFile()))
	if err != nil {
		dir = filepath.Dir(configFile())
	}
	return filepath.Join(realPath(dir), "projects")
}

func projectFile(key string) string {
	hash := sha256.Sum256([]byte(key))
	return filepath.Join(projectsDir(), fmt.Sprintf("%x", hash[:12]), "context.md")
}

// 延迟解析每个仓库，未参与本次操作的记录按原 JSON 值保留。
type projectIndex map[string]json.RawMessage

func readProjectIndex() (projectIndex, error) {
	file := filepath.Join(projectsDir(), "relations.json")
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return projectIndex{}, nil
	}
	if err != nil {
		return nil, err
	}
	var index projectIndex
	if err := json.Unmarshal(b, &index); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if index == nil {
		return nil, fmt.Errorf(L("配置 %s 不是合法 JSON 对象"), file)
	}
	return index, nil
}

func (idx projectIndex) entry(key string) (projectEntry, error) {
	raw, ok := idx[key]
	if !ok {
		return projectEntry{}, nil
	}
	var e projectEntry
	if err := json.Unmarshal(raw, &e); err != nil {
		return e, fmt.Errorf("relations.json [%q]: %w", key, err)
	}
	if !filepath.IsAbs(key) || !filepath.IsAbs(e.Root) {
		return e, fmt.Errorf(L("项目关联文件无效：%s"), fmt.Sprintf("relations.json [%q]: worktree=%q", key, e.Root))
	}
	return e, nil
}

func (idx projectIndex) put(key string, e projectEntry) {
	idx[key], _ = json.Marshal(e) // 仅含字符串和字符串数组。
}

const projectUsage = "nakama project init [REPO ...]\n  nakama project unlink REPO PEER"

func (a *app) cmdProject(args []string) error {
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		a.outf("%s\n", projectUsage)
		return nil
	}
	if len(args) == 0 || (args[0] != "init" && args[0] != "unlink") || (args[0] == "unlink" && len(args) != 3) {
		return a.fail("%s", projectUsage)
	}
	if err := mkdirSecure(projectsDir()); err != nil {
		return a.fail("%v", err)
	}
	lock, err := os.OpenFile(filepath.Join(projectsDir(), ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return a.fail("%v", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return a.fail("%v", err)
	}
	index, err := readProjectIndex()
	if err != nil {
		return a.fail("%v", err)
	}
	var paths []string
	if args[0] == "unlink" {
		err = index.unlink(args[1], args[2])
	} else {
		paths, err = index.register(args[1:])
	}
	if err != nil {
		return a.fail("%v", err)
	}
	file := filepath.Join(projectsDir(), "relations.json")
	b, err := json.MarshalIndent(index, "", "  ")
	if err == nil {
		err = writeAtomic(file, append(b, '\n'))
	}
	if err != nil {
		return a.fail("%v", err)
	}
	for _, path := range paths {
		a.outf("%s\n", path)
	}
	a.outf("%s\n", file)
	return nil
}

func (index projectIndex) register(dirs []string) ([]string, error) {
	if len(dirs) == 0 {
		dirs = []string{"."}
	}
	entries := map[string]projectEntry{}
	var keys, paths []string
	for _, dir := range dirs {
		k, root, err := gitProject(dir)
		if err != nil {
			return nil, err
		}
		if _, exists := entries[k]; exists {
			continue
		}
		e, err := index.entry(k)
		if err != nil {
			return nil, err
		}
		e.Root = root
		entries[k] = e
		keys = append(keys, k)
	}
	for _, k := range keys {
		file := projectFile(k)
		if err := mkdirSecure(filepath.Dir(file)); err != nil {
			return nil, err
		}
		if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
			body := L("在目标工作树读取适用的 AGENTS.md。在此补充该项目的协作约束。仓库关联本身不授予写入或部署权限。\n\n## 长期约定\n\n## 已否决方案\n")
			if err := writeAtomic(file, []byte(body)); err != nil {
				return nil, err
			}
		} else if err != nil || !readableFile(file) {
			return nil, fmt.Errorf(L("项目上下文不可读：%s"), file)
		}
		e := entries[k]
		for _, peer := range keys {
			if peer != k && !slices.Contains(e.Peers, peer) {
				e.Peers = append(e.Peers, peer)
			}
		}
		slices.Sort(e.Peers)
		index.put(k, e)
		paths = append(paths, fmt.Sprintf("%s → %s", e.Root, file))
	}
	return paths, nil
}

func (index projectIndex) unlink(dir, peerPath string) error {
	key, _, err := gitProject(dir)
	if err != nil {
		return err
	}
	entry, err := index.entry(key)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(peerPath)
	if err != nil {
		return err
	}
	storedPath := realPath(abs)
	// macOS 的 /tmp 等父目录可能为符号链接，此时对端本身已不存在。
	if parent, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil && storedPath == abs {
		storedPath = filepath.Join(parent, filepath.Base(abs))
	}
	// 通过登记过的工作树路径匹配，已删除的对端也能解除关联。
	var unreadable error
	for _, peer := range entry.Peers {
		p, err := index.entry(peer)
		if err != nil {
			if peer == storedPath || peer == abs {
				return err
			}
			unreadable = err
			continue
		}
		if p.Root != storedPath && peer != storedPath && p.Root != abs && peer != abs {
			continue
		}
		entry.Peers = slices.DeleteFunc(entry.Peers, func(s string) bool { return s == peer })
		index.put(key, entry)
		if p.Root != "" {
			p.Peers = slices.DeleteFunc(p.Peers, func(s string) bool { return s == key })
			index.put(peer, p)
		}
		return nil
	}
	if unreadable != nil {
		return unreadable
	}
	return fmt.Errorf(L("未找到这条关联：%s → %s"), dir, peerPath)
}

type worktreeRef struct{ key, root string }
type projectScope struct {
	worktreeRef
	registered  bool
	peers       []worktreeRef
	relationErr error
}

func (idx projectIndex) related(key string) ([]worktreeRef, error) {
	e, err := idx.entry(key)
	if err != nil {
		return nil, err
	}
	var peers []worktreeRef
	for _, keyOther := range e.Peers {
		p, err := idx.entry(keyOther)
		if err != nil {
			return nil, err
		}
		if keyOther == key || !slices.Contains(p.Peers, key) {
			return nil, fmt.Errorf(L("项目关联文件无效：%s"), fmt.Sprintf("relations.json [%q ↔ %q]", key, keyOther))
		}
		peers = append(peers, worktreeRef{keyOther, p.Root})
	}
	return peers, nil
}

func lookupProject(dir string) (projectScope, error) {
	key, root, err := gitProject(dir)
	if errors.Is(err, errNotGit) {
		return projectScope{}, nil
	}
	if err != nil {
		return projectScope{}, err
	}
	scope := projectScope{worktreeRef: worktreeRef{key, root}}
	idx, err := readProjectIndex()
	if err == nil {
		_, scope.registered = idx[key]
		scope.peers, err = idx.related(key)
	}
	scope.relationErr = err
	if !scope.registered {
		// 关联索引单独损坏或丢失时，已有的本仓约束仍然有效。
		_, err := os.Stat(filepath.Dir(projectFile(key)))
		scope.registered = !errors.Is(err, os.ErrNotExist)
	}
	return scope, nil
}

func (s projectScope) hint() string {
	if s.relationErr != nil {
		return fmt.Sprintf(L("关联索引异常，本次仅可使用单仓上下文：%v\n"), s.relationErr)
	}
	if s.key == "" || s.registered {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		exe = "nakama"
	}
	cmd := "HERDR_PLUGIN_CONFIG_DIR=" + posixQuote(filepath.Dir(projectsDir())) + " " + posixQuote(exe) + " project init " + posixQuote(s.root)
	return fmt.Sprintf(L("首次在此仓库建组？建议先运行 %s 生成项目上下文；要建立关联，在命令末尾加上其他仓库路径。也可以直接继续单仓建组。\n"), cmd)
}

func (s projectScope) contextText(a *app, cfg *config, entryProject project, related bool) ([]byte, error) {
	if related && s.key == "" {
		return nil, a.fail(L("--related 需要在 Git 工作树内建组。"))
	}
	if related && s.relationErr != nil {
		return nil, a.fail("%v", s.relationErr)
	}
	if related && len(s.peers) == 0 {
		return nil, a.fail(L("尚无关联仓库。请先用 nakama project init 登记要一起使用的仓库。"))
	}
	if !s.registered {
		return nil, nil
	}
	repos := []worktreeRef{s.worktreeRef}
	if related {
		repos = append(repos, s.peers...)
	}
	var text bytes.Buffer
	for _, repo := range repos {
		k, root := repo.key, repo.root
		p := entryProject
		if k != s.key {
			current, _, err := gitProject(root)
			if err != nil || current != k {
				return nil, a.fail(L("关联工作树已变更：%s。请重新登记，或用 nakama project unlink 解除关联。"), root)
			}
			p, err = a.detectProject(cfg, root)
			if err != nil {
				return nil, err
			}
		}
		fmt.Fprintf(&text, L("项目工作树：%s\n"), root)
		for _, file := range []string{p.contextFile, projectFile(k)} {
			if file == "" {
				continue
			}
			if !readableFile(file) {
				return nil, a.fail(L("项目上下文不可读：%s"), file)
			}
			body, err := os.ReadFile(file)
			if err != nil {
				return nil, a.fail("%v", err)
			}
			fmt.Fprintf(&text, L("项目上下文（来源：%s）：\n%s\n"), file, body)
		}
	}
	return text.Bytes(), nil
}

// 首次保存新组状态成功后，快照路径才对其他角色可见。
func (s store) projectSnapshot(id string, body []byte, trigger string) (*Context, error) {
	dir, err := filepath.Abs(filepath.Join(s.dir, "project-contexts"))
	if err != nil {
		return nil, err
	}
	if err := mkdirSecure(dir); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, id+"-*.md")
	if err != nil {
		return nil, err
	}
	_, err = f.Write(body)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return nil, err
	}
	return &Context{File: f.Name(), Sha256: fmt.Sprintf("%x", sha256.Sum256(body)), Trigger: trigger}, nil
}
