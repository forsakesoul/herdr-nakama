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

// A common Git directory identifies linked worktrees without conflating independent clones.
func gitProject(dir string) (key, root string, err error) {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel").Output()
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if err != nil || len(lines) != 2 || !filepath.IsAbs(lines[0]) || !filepath.IsAbs(lines[1]) {
		return "", "", fmt.Errorf(L("无法识别 Git 工作树：%s"), dir)
	}
	return realPath(lines[0]), realPath(lines[1]), nil
}

func projectsDir() string {
	// Resolve relative configuration even before its directory has been created.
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

type projectIndex map[string]projectEntry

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
	if err := json.Unmarshal(b, &index); err != nil || index == nil {
		return nil, fmt.Errorf(L("配置 %s 不是合法 JSON 对象"), file)
	}
	for k, entry := range index {
		if !filepath.IsAbs(k) || !filepath.IsAbs(entry.Root) {
			return nil, fmt.Errorf(L("项目关联文件无效：%s"), file)
		}
		for _, peer := range entry.Peers {
			p, ok := index[peer]
			if !ok || peer == k || !slices.Contains(p.Peers, k) {
				return nil, fmt.Errorf(L("项目关联文件无效：%s"), file)
			}
		}
	}
	return index, nil
}

func (a *app) cmdProject(args []string) error {
	usage := "nakama project init [REPO ...]"
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		a.outf("%s\n", usage)
		return nil
	}
	if len(args) == 0 || args[0] != "init" {
		return a.fail("%s", usage)
	}
	dirs := args[1:]
	if len(dirs) == 0 {
		dirs = []string{"."}
	}
	members := map[string]string{}
	var keys []string
	for _, dir := range dirs {
		if dir == "--help" || dir == "-h" {
			a.outf("%s\n", usage)
			return nil
		}
		k, root, err := gitProject(dir)
		if err != nil {
			return a.fail("%v", err)
		}
		if _, ok := members[k]; !ok {
			keys = append(keys, k)
			members[k] = root
		}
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
	for _, k := range keys {
		file := projectFile(k)
		if err := mkdirSecure(filepath.Dir(file)); err != nil {
			return a.fail("%v", err)
		}
		if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
			body := L("在目标工作树读取适用的 AGENTS.md。在此补充该项目的协作约束。仓库关联本身不授予写入或部署权限。\n")
			if err := writeAtomic(file, []byte(body)); err != nil {
				return a.fail("%v", err)
			}
		} else if err != nil || !readableFile(file) {
			return a.fail(L("项目上下文不可读：%s"), file)
		}
		entry := index[k]
		entry.Root = members[k]
		for _, peer := range keys {
			if peer != k && !slices.Contains(entry.Peers, peer) {
				entry.Peers = append(entry.Peers, peer)
			}
		}
		slices.Sort(entry.Peers)
		index[k] = entry
	}
	b, err := json.MarshalIndent(index, "", "  ")
	if err == nil {
		err = writeAtomic(filepath.Join(projectsDir(), "relations.json"), append(b, '\n'))
	}
	if err != nil {
		return a.fail("%v", err)
	}
	for _, k := range keys {
		a.outf("%s → %s\n", members[k], projectFile(k))
	}
	a.outf("%s\n", filepath.Join(projectsDir(), "relations.json"))
	return nil
}

type projectScope struct {
	index     projectIndex
	key, root string
}

func lookupProject(dir string) (projectScope, error) {
	key, root, err := gitProject(dir)
	if err != nil {
		return projectScope{}, nil
	}
	index, err := readProjectIndex()
	if err != nil {
		return projectScope{}, err
	}
	return projectScope{index, key, root}, nil
}

func (s projectScope) hint() string {
	if s.key == "" || s.index[s.key].Root != "" {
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
	entry := s.index[s.key]
	if related && len(entry.Peers) == 0 {
		return nil, a.fail(L("尚无关联仓库。请先用 nakama project init 登记要一起使用的仓库。"))
	}
	if entry.Root == "" {
		return nil, nil
	}
	keys := []string{s.key}
	if related {
		keys = append(keys, entry.Peers...)
	}
	var text bytes.Buffer
	for _, k := range keys {
		root := s.root
		p := entryProject
		if k != s.key {
			root = s.index[k].Root
			current, _, err := gitProject(root)
			if err != nil || current != k {
				return nil, a.fail(L("关联工作树已变更，请重新登记：%s"), root)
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

// Publish the private file only through the new team's first state save.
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
