package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"
)

// version / update：版本取自插件根的 herdr-plugin.toml（与 Herdr 看到的一致，不另埋进二进制）。
// update 按安装方式分三路：Herdr 从 GitHub 安装的交给 herdr plugin update；源码检出（有 .git）不代为改动；
// 发布包（link 的解压目录）才由本命令下载、校验并替换。

const releaseRepo = "https://github.com/forsakesoul/nakama"

var (
	versionLineRe = regexp.MustCompile(`(?m)^version = "([^"]+)"$`)
	releaseTagRe  = regexp.MustCompile(`^v[0-9]+(\.[0-9]+){2}$`)
	httpClient    = &http.Client{Timeout: 60 * time.Second}
)

// #89：version 只读 herdr-plugin.toml，旧二进制也会显示源码树里的新版本号。
// 用构建时嵌入的 VCS 信息与源码树 HEAD 对比，让「二进制已过期」可见；两者缺一就静默。
var (
	readBuildInfo = debug.ReadBuildInfo
	gitOut        = func(root string, args ...string) string {
		// 插件根未知时 git -C "" 会落到当前目录（可能是用户项目），只能静默；
		// 不是 Git 工作树（发布包里 .git 不存在）：不启动子进程。
		if root == "" {
			return ""
		}
		if _, err := os.Lstat(filepath.Join(root, ".git")); err != nil {
			return ""
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...).Output()
		if err != nil { // git 缺失、超时、非零退出：静默降级。
			return ""
		}
		return strings.TrimSpace(string(out))
	}
)

// buildStamp：当前二进制自己的构建信息；ok=false 表示没有 VCS 信息（-buildvcs=false、go run、在非 Git 目录构建）。
type buildStamp struct {
	ok       bool
	revision string
	modified bool
}

func currentBuild() buildStamp {
	info, ok := readBuildInfo()
	if !ok || info == nil {
		return buildStamp{}
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	rev := settings["vcs.revision"]
	if rev == "" {
		return buildStamp{}
	}
	return buildStamp{ok: true, revision: rev, modified: settings["vcs.modified"] == "true"}
}

// short：展示用短 rev（前 12 位，不足则原样）。
func short(rev string) string {
	if len(rev) > 12 {
		return rev[:12]
	}
	return rev
}

// checkBinaryDrift 只告警：不改变退出码、不阻断任何命令；每进程最多一次。
func (a *app) checkBinaryDrift() {
	if a.driftChecked {
		return
	}
	a.driftChecked = true
	st := currentBuild()
	if !st.ok {
		return
	}
	head := gitOut(a.root, "rev-parse", "HEAD")
	if head == "" || head == st.revision {
		return
	}
	a.warnf(L("二进制构建于 %s，源码树 HEAD 是 %s：当前运行的 bin/nakama 可能已过期。请由用户在 %s 重新构建（go build -trimpath -o bin/nakama ./cmd/nakama）；Agent 不要自行重建，告知用户即可"), short(st.revision), short(head), a.root)
	// 二进制的版本号取自构建提交里的清单；构建提交不在本仓库时读不到，只保留上面的告警。
	if m := versionLineRe.FindSubmatch([]byte(gitOut(a.root, "show", st.revision+":herdr-plugin.toml"))); m != nil {
		a.noteBreaking(string(m[1]), a.localVersion())
	}
}

// 版本约定（AGENTS.md）：不兼容变更在 0.x 升 minor，1.0 起升 major。from → to 跨过这类版本即为不兼容。
func breaking(from, to string) bool {
	f, t := strings.Split(strings.TrimPrefix(from, "v"), "."), strings.Split(strings.TrimPrefix(to, "v"), ".")
	if len(f) < 2 || len(t) < 2 {
		return false
	}
	return f[0] != t[0] || (f[0] == "0" && f[1] != t[1])
}

func (a *app) noteBreaking(from, to string) {
	if !breaking(from, to) {
		return
	}
	from, to = strings.TrimPrefix(from, "v"), strings.TrimPrefix(to, "v")
	a.warnf(L("%s → %s 含不兼容变更：请用户先阅读发布说明 %s，按其中步骤处理已有编组与配置"), from, to, releaseBase()+"/releases/tag/v"+to)
}

func releaseBase() string {
	if b := os.Getenv("NAKAMA_RELEASE_BASE_URL"); b != "" { // 测试用
		return b
	}
	return releaseRepo
}

func (a *app) localVersion() string {
	b, _ := os.ReadFile(filepath.Join(a.root, "herdr-plugin.toml"))
	if m := versionLineRe.FindSubmatch(b); m != nil {
		return string(m[1])
	}
	return ""
}

// 最新版本：releases/latest 会跳转到 releases/tag/<tag>，只读跳转目标，不走有频率限制的 API。
func latestTag() (string, error) {
	c := *httpClient
	// 仓库改名后旧地址先 301 到新仓库的 releases/latest，再 302 到 tag；沿途逐跳跟随，停在 tag 跳转。
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if releaseTagRe.MatchString(path.Base(req.URL.Path)) {
			return http.ErrUseLastResponse
		}
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects")
		}
		return nil
	}
	resp, err := c.Get(releaseBase() + "/releases/latest")
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	tag := path.Base(resp.Header.Get("Location"))
	if !releaseTagRe.MatchString(tag) {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return tag, nil
}

// 按数字逐段比较 x.y.z；a 新于 b 返回 true。
func newer(a, b string) bool {
	as, bs := strings.Split(strings.TrimPrefix(a, "v"), "."), strings.Split(strings.TrimPrefix(b, "v"), ".")
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, _ := strconv.Atoi(as[i])
		y, _ := strconv.Atoi(bs[i])
		if x != y {
			return x > y
		}
	}
	return len(as) > len(bs)
}

func (a *app) cmdVersion(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama version [--check]\n"), nil, []string{"--check"})
	if help || err != nil {
		return err
	}
	cur := a.localVersion()
	if cur == "" {
		return a.fail(L("无法从 %s 读取版本号。"), filepath.Join(a.root, "herdr-plugin.toml"))
	}
	a.outf("nakama %s\n", cur)
	// 第二行是二进制自己的身份：源码树里的版本号会变，二进制不会跟着变。
	if st := currentBuild(); st.ok {
		if st.modified {
			a.outf(L("binary %s（构建时有未提交改动）\n"), short(st.revision))
		} else {
			a.outf("binary %s\n", short(st.revision))
		}
	}
	if _, check := v["--check"]; !check {
		return nil
	}
	tag, err := latestTag()
	if err != nil {
		return a.fail(L("无法查询最新版本：%v"), err)
	}
	if newer(tag, cur) {
		a.outf(L("有新版本 %s，运行 nakama update 升级。\n"), tag)
		a.noteBreaking(cur, tag)
	} else {
		a.outf(L("已是最新版本（最新发布 %s）。\n"), tag)
	}
	return nil
}

func fetch(url string, limit int64) ([]byte, error) {
	resp, err := httpClient.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s: too large", url)
	}
	return b, err
}

// 单个包内文件的大小上限；超限即拒绝，不截断。
var maxEntry int64 = 64 << 20

// 解包到 dir：只接受 nakama/ 下的普通文件和目录，拒绝链接、绝对路径与 ..。
func untar(pkg []byte, dir string) error {
	gz, err := gzip.NewReader(bytes.NewReader(pkg))
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(h.Name)
		if name == "nakama" {
			continue
		}
		rel := strings.TrimPrefix(name, "nakama/")
		if rel == name || !filepath.IsLocal(rel) {
			return fmt.Errorf("unexpected entry %q", h.Name)
		}
		dest := filepath.Join(dir, rel)
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(dest, 0o755)
		case tar.TypeReg:
			if h.Size > maxEntry {
				return fmt.Errorf("entry %q is too large", h.Name)
			}
			if err = os.MkdirAll(filepath.Dir(dest), 0o755); err == nil {
				var f *os.File
				if f, err = os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, h.FileInfo().Mode().Perm()); err == nil {
					_, err = io.Copy(f, tr)
					if cerr := f.Close(); err == nil {
						err = cerr
					}
				}
			}
		default:
			err = fmt.Errorf("unexpected entry type for %q", h.Name)
		}
		if err != nil {
			return err
		}
	}
}

func (a *app) cmdUpdate(args []string) error {
	v, help, err := a.parseArgs(args, L("用法：nakama update [--check] [--yes]\n"), nil, []string{"--check", "--yes"})
	if help || err != nil {
		return err
	}
	_, check := v["--check"]
	_, yes := v["--yes"]
	cur := a.localVersion()
	if cur == "" {
		return a.fail(L("无法从 %s 读取版本号。"), filepath.Join(a.root, "herdr-plugin.toml"))
	}
	tag, err := latestTag()
	if err != nil {
		return a.fail(L("无法查询最新版本：%v"), err)
	}
	if !newer(tag, cur) {
		a.outf("nakama %s\n", cur)
		a.outf(L("已是最新版本（最新发布 %s）。\n"), tag)
		return nil
	}
	a.outf(L("有新版本 %s（当前 %s）。\n"), tag, cur)
	a.noteBreaking(cur, tag) // 确认与源码检出拒绝之前给出，用户能先读说明再决定
	if check {
		return nil
	}

	// 安装方式以 Herdr 的记录为准；查不到（未注册）时按本地目录处理。
	var list struct {
		Result struct {
			Plugins []struct {
				Source struct {
					Kind string `json:"kind"`
				} `json:"source"`
			} `json:"plugins"`
		} `json:"result"`
	}
	if r := a.plugin().Exec("plugin", "list", "--json", "--plugin", pluginID); r.OK() {
		_ = json.Unmarshal(r.Stdout, &list)
	}
	ps := list.Result.Plugins
	viaHerdr := len(ps) == 1 && ps[0].Source.Kind != "" && ps[0].Source.Kind != "local"
	if _, err := os.Lstat(filepath.Join(a.root, ".git")); err == nil && !viaHerdr {
		return a.fail(L("插件目录 %s 是源码检出，update 不改动它：请在该目录 git pull 后重新构建（go build -trimpath -o bin/nakama ./cmd/nakama）。"), a.root)
	}

	// 两条升级路径共用同一次确认：只有调用者确认后，才替换文件或向 Herdr 传 --yes。
	if !yes {
		if !stdinIsTTY() {
			return a.fail(L("非交互环境需要 --yes 确认；未升级。"))
		}
		a.outf(L("将下载 %s 并替换 %s 中的插件文件，确认？[y/N] "), tag, a.root)
		ans, err := a.readLine()
		if l := strings.ToLower(ans); err != nil || (l != "y" && l != "yes") {
			a.outf("%s", L("已取消。\n"))
			return nil
		}
	}
	if viaHerdr {
		a.outf("%s", L("本插件由 Herdr 从 GitHub 安装，交给 herdr plugin update 升级。\n"))
		if r := a.plugin().ExecPass("plugin", "update", pluginID, "--yes"); !r.OK() {
			return a.fail(L("herdr plugin update 失败。若当前 Herdr 不支持该子命令，请升级 Herdr，或重新执行 herdr plugin install forsakesoul/nakama。"))
		}
		return nil
	}
	name := "nakama-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	dl := releaseBase() + "/releases/download/" + tag + "/"
	sums, err := fetch(dl+"SHA256SUMS", 1<<20)
	if err != nil {
		return a.fail(L("下载失败：%v"), err)
	}
	want := ""
	for _, l := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			want = f[0]
		}
	}
	if want == "" {
		return a.fail(L("发布 %s 没有适用于本机的安装包 %s。"), tag, name)
	}
	pkg, err := fetch(dl+name, 256<<20)
	if err != nil {
		return a.fail(L("下载失败：%v"), err)
	}
	if got := sha256.Sum256(pkg); hex.EncodeToString(got[:]) != want {
		return a.fail(L("安装包 %s 的 SHA-256 与 SHA256SUMS 不一致；未升级。"), name)
	}
	// 暂存目录与插件根同级，保证之后的 rename 不跨文件系统。
	stage, err := os.MkdirTemp(filepath.Dir(a.root), ".nakama-update-*")
	if err != nil {
		return a.fail(L("升级失败：%v"), err)
	}
	defer os.RemoveAll(stage)
	if err := untar(pkg, stage); err != nil {
		return a.fail(L("升级失败：%v"), err)
	}
	if !readableFile(filepath.Join(stage, "bin", "nakama")) || !readableFile(filepath.Join(stage, "herdr-plugin.toml")) {
		return a.fail(L("升级失败：%v"), "package is incomplete")
	}
	oldProto, _ := a.protocolSha()
	// 逐文件换入，只动包内文件；清单最后换：版本号是“已升级”的标记，中途失败时它还是旧的，重跑会从头补齐。
	// ponytail: 不是整体原子，也不删除新版本已去掉的旧文件；需要时改成整目录切换。
	const manifest = "herdr-plugin.toml"
	err = filepath.WalkDir(stage, func(p string, d os.DirEntry, err error) error {
		rel, _ := filepath.Rel(stage, p)
		switch {
		case err != nil || rel == "." || rel == manifest:
			return err
		case d.IsDir():
			// 已存在的目标必须是真实目录：跟随符号链接会把文件换到插件根之外。
			dest := filepath.Join(a.root, rel)
			if _, err := os.Lstat(dest); err == nil && !realDir(dest) {
				return fmt.Errorf("%s is not a real directory", dest)
			}
			return os.MkdirAll(dest, 0o755)
		}
		return os.Rename(p, filepath.Join(a.root, rel))
	})
	if err == nil {
		err = os.Rename(filepath.Join(stage, manifest), filepath.Join(a.root, manifest))
	}
	// 失败出口也要提示：协议可能已经换入，重跑时新旧摘要相同，就不会再提示了。
	if newProto, _ := a.protocolSha(); newProto != oldProto {
		a.outf("%s", L("共享协议有变化：已有规则快照的编组会继续使用原规则。旧组若提示漂移，请按提示运行 restore-rules。\n"))
	}
	if err != nil {
		return a.fail(L("升级失败：%v"), err)
	}
	a.outf(L("已升级到 %s。运行 herdr server reload-config 让 Herdr 读取新的插件清单。\n"), tag)
	return nil
}
