package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf8"
)

const restoreRulesUsage = "nakama restore-rules --team <id> --from <old-prompts-language-dir>"

type ruleFiles map[string]string

var ruleNames = []string{"protocol", "owner", "worker", "advisor"}

func readRuleFiles(dir string, names ...string) (ruleFiles, error) {
	files := ruleFiles{}
	for _, name := range names {
		path := filepath.Join(dir, name+".md")
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf(L("规则文件不是普通文件：%s"), path)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if len(body) == 0 || !utf8.Valid(body) {
			return nil, fmt.Errorf(L("规则文件为空或不是 UTF-8：%s"), path)
		}
		files[name] = string(body)
	}
	return files, nil
}

func (f ruleFiles) protocolSHA() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(f["protocol"])))
}

func (f ruleFiles) checkProtocol(t *Team) error {
	if got := f.protocolSHA(); got != t.ProtocolVersion {
		return fmt.Errorf(L("protocol.md 已变化（记录 %s，当前 %s）。"), t.ProtocolVersion, got)
	}
	return nil
}

func (f ruleFiles) digest() string {
	b, _ := json.Marshal(f) // 字符串 map 按键排序编码。
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type ruleSnapshot struct {
	Files  ruleFiles `json:"files"`
	SHA256 string    `json:"sha256"`
}

func (s store) ruleFile(id string) string {
	return filepath.Join(s.dir, "rule-snapshots", safeName(id)+".json")
}

// 组锁内原子发布；独立于 teams/*.json，让旧 CLI 保存旧格式状态时也能保留绑定。
func (s store) saveRules(id string, files ruleFiles) error {
	file := s.ruleFile(id)
	if err := mkdirSecure(filepath.Dir(file)); err != nil {
		return err
	}
	b, err := json.Marshal(ruleSnapshot{files, files.digest()})
	if err != nil {
		return err
	}
	return writeAtomic(file, b)
}

func (s store) readRules(t *Team) (ruleFiles, error) {
	path := s.ruleFile(t.TeamID)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && t.RulesSHA256 == "" {
		return nil, nil // 旧编组还没有快照。
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf(L("规则文件不是普通文件：%s"), path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var snap ruleSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if snap.SHA256 != snap.Files.digest() || (t.RulesSHA256 != "" && t.RulesSHA256 != snap.SHA256) {
		return nil, fmt.Errorf(L("规则快照校验失败：%s"), path)
	}
	for _, name := range ruleNames {
		if snap.Files[name] == "" {
			return nil, fmt.Errorf(L("规则快照校验失败：%s"), path)
		}
	}
	return snap.Files, nil
}

func (a *app) rulesFor(t *Team, role ...string) (ruleFiles, error) {
	files, err := a.st.readRules(t)
	if err == nil && files == nil {
		files, err = readRuleFiles(filepath.Dir(a.protocolPath()), append([]string{"protocol"}, role...)...)
		if err == nil {
			files, err = renderRules(a.st.runtime, filepath.Dir(a.protocolPath()), files)
		}
	}
	if err == nil {
		err = files.checkProtocol(t)
	}
	if err != nil {
		return nil, fmt.Errorf(L("%v；在可信旧版本的对应语言目录恢复规则：%s restore-rules --team %s --from <dir>"), err, a.cliPrefix(), t.TeamID)
	}
	return files, nil
}

func (a *app) cmdRestoreRules(args []string) error {
	v, help, err := a.parseArgs(args, restoreRulesUsage+"\n", []string{"--team", "--from"}, nil)
	if help || err != nil {
		return err
	}
	id, dir := first(v["--team"]), first(v["--from"])
	if id == "" || safeName(id) != id || dir == "" || len(v["--team"]) != 1 || len(v["--from"]) != 1 {
		return a.fail("%s", restoreRulesUsage)
	}
	if err := a.bindTeam(id); err != nil {
		return err
	}
	if err := a.lock("team-"+id, "restore-rules"); err != nil {
		return err
	}
	t, err := a.st.load(id)
	if err != nil {
		return a.fail("%v", err)
	}
	files, err := readRuleFiles(dir, ruleNames...)
	if err == nil {
		// 旧版本目录没有渲染表时用当前插件的同语言表。
		swaps := dir
		if _, serr := os.Stat(filepath.Join(dir, swapsFile(a.st.runtime))); serr != nil {
			swaps = filepath.Dir(a.protocolPath())
		}
		files, err = renderRules(a.st.runtime, swaps, files)
	}
	if err != nil {
		return a.fail("%v", err)
	}
	if err := files.checkProtocol(t); err != nil {
		return a.fail("%v", err)
	}
	// 已冻结四份模板的编组只接受原整包；旧记录仅能证明协议摘要。
	digest := files.digest()
	if t.RulesSHA256 != "" && t.RulesSHA256 != digest {
		return a.fail(L("来源规则与编组的完整快照不一致：%s"), id)
	}
	old, err := a.st.readRules(t)
	if err != nil && t.RulesSHA256 == "" {
		return a.fail("%v", err)
	}
	if old != nil && old.digest() != digest {
		return a.fail(L("来源规则与编组的完整快照不一致：%s"), id)
	}
	if old == nil {
		if err := a.st.saveRules(id, files); err != nil {
			return a.fail("%v", err)
		}
	}
	a.outf(L("编组 %s 的规则已就绪。请在成员 pane 重读：%s rules --team %s\n"), id, a.cliPrefix(), id)
	return nil
}
