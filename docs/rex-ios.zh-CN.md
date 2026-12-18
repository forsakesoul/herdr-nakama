# 在 iPhone 上用 Rex 操作 Nakama

[English](rex-ios.md)

在 Rex for iOS 中连接运行 Nakama 的 Rex Server，使用和电脑端相同的账号。模型配置和团队都保存在服务器上，手机无需安装 Nakama。

**已有团队？** 打开原来的 Rex 会话，点进 `O1` 分屏就能继续给 Owner 发任务。只要服务器和成员进程还在运行，切换设备无需重新建组或初始化。

## 第一次使用

在服务器上按 [Rex 安装说明](../README.zh-CN.md#在-rex-中运行) 配好 Nakama，加载 `rex/nakama.lua` 并执行 `rex config reload`。手机端无需绑定 Mac 快捷键。

在手机上打开该服务器的 Rex 终端，运行 `rex actions | grep nakama`。应能看到 `nakama_pick`、`nakama_init`、`nakama_status` 等动作。如果没有输出，检查连接的服务器、账号和该账号的 `~/.config/rex/init.lua`。

## 从手机建组

1. 在空闲的终端分屏里用 `cd` 进入项目目录。保留这个分屏，后面还要回到这里初始化。Nakama 称它为「锚点」。
2. 输入 `rex do nakama_pick` 打开选择浮窗。依次选择 Owner、Worker 和 Advisor 的模型，按提示填写人数。有默认值时可按回车接受，不需要 Advisor 就填 `none`。核对目录和成员后输入 `y` 确认。
3. 查看新建的 `O1`、`W1` 等分屏，处理登录或信任提示。等各成员在 Rex 中上报状态后，回到第 1 步的终端运行 `rex do nakama_init`。如果已自动初始化，跳过这一步。
4. 初始化成功后，在 `O1` 中给 Owner 发任务。在原终端运行 `rex do nakama_status` 查看团队状态。

在原终端再次运行 `rex do nakama_pick` 会打开已有团队的管理菜单。直接运行 `nakama pick` 会缺少 Rex 动作传入的锚点信息。

## 用命令面板减少输入

选中原终端，打开 **Command Palette**，搜索 `Nakama`。如果面板显示服务器的自定义动作，可直接点选下表中的条目。找不到时，使用右栏的终端命令。

| 操作 | 命令面板 | 终端命令 |
| --- | --- | --- |
| 建组或管理团队 | Nakama: pick engines and create a team | `rex do nakama_pick` |
| 初始化 | Nakama: init | `rex do nakama_init` |
| 查看状态 | Nakama: status | `rex do nakama_status` |

在 **Settings → Keyboard → Command Palette** 查看打开面板的方法。**Shortcut Groups** 可自定义键盘快捷组，能否直接绑定服务器动作尚未在 iPhone 上验证。详见 [Rex iOS 键盘设置](https://www.superlogical.com/rex/docs/reference/ios-settings)。

## Rex Server 重启后

如果分屏标签还在，但成员已退回 shell，先在原终端运行 `nakama status` 找到团队 ID。把下面的 `<id>` 替换为实际 ID，执行只读预检。

```sh
nakama rebind --team <id> --preflight
```

核对会话和锚点后，按预检提示补齐确认参数再执行重绑。详见 [Rex 恢复说明](reference.zh-CN.md#在-rex-上运行)。
