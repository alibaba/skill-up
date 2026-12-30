# Windows 支持

skill-up 原生支持 Windows。本页说明哪些功能可用、当前的限制，以及推荐的工作流。

---

## 已支持

- **构建与单元测试** —— `go build ./...` 和 `go test ./...` 在 Windows 上通过。
  Extended CI 的 Pull Request、Merge Group 和维护者手工触发任务统一使用可信
  自托管 Windows Runner。
- **`none` runtime** —— 命令通过 `cmd.exe` 在宿主机上执行。
- **`opensandbox` runtime** —— 不受宿主机 OS 影响，始终在 Linux 沙箱内执行。
- **script judge** —— 按文件扩展名（或 shebang）分派解释器：

  | 脚本              | Windows 上的解释器                          |
  | ----------------- | ------------------------------------------- |
  | `.ps1`            | PowerShell                                  |
  | `.cmd` / `.bat`   | `cmd.exe`                                   |
  | `.sh`             | bash（Git Bash，见下文）                    |

## 在 Windows 上运行 `.sh` script judge

`.sh` script judge 需要一个 `bash` 解释器。skill-up 按以下顺序查找：

1. `SKILL_UP_BASH` 环境变量（指向 `bash.exe` 的明确路径）；
2. `PATH` 上的 `bash`；
3. 知名 Git Bash 安装位置 —— `C:\Program Files\Git\bin\bash.exe` 与
   `C:\Program Files (x86)\Git\bin\bash.exe`。

若都找不到，script judge 会以明确的错误失败。请安装
[Git for Windows](https://git-scm.com/download/win) 或设置 `SKILL_UP_BASH`
（完整说明见[环境变量](./user-config.md#skill_up_bash)）。

`C:\Windows\System32\bash.exe`（WSL shim）会在三个步骤里都被主动忽略 ——
即使通过 `SKILL_UP_BASH` 显式指向或它在 PATH 上排在前面，因为它期望 Linux
风格的 `/mnt/c/...` 路径，而 skill-up 传入的是 Windows 路径，会静默失败。
需要走 WSL 的用户请自行处理路径翻译并把 `SKILL_UP_BASH` 指向非 WSL 的 bash，
或者直接在 WSL 内运行 skill-up（见下文「推荐工作流」）。

## Windows 上的 OpenSandbox runtime

`opensandbox` runtime 通过 HTTP 与远程 OpenSandbox 服务器通信，不会启动任何
宿主机 shell。在原生 Windows 上运行 `skill-up.exe` 连接远程 sandbox 当前即可
工作：所有宿主机侧的路径处理都已通过 `filepath.ToSlash` 跨越「宿主机→sandbox」
边界，而 sandbox 本身是 Linux 容器，因此其中的 script judge 和 agent 行为与在
Linux 上完全一致。

OpenSandbox 也提供 [**Windows guest profile**](https://github.com/alibaba/OpenSandbox/blob/main/docs/windows-sandbox.md)：
服务端在 Linux 容器里通过 KVM/QEMU 运行 `dockur/windows`，创建 API 接受
`platform: {"os": "windows", "arch": "amd64"}`。撰写本文时 Go SDK 尚未暴露
`Platform` 字段，因此从 skill-up 驱动 Windows guest sandbox 依赖上游 Go SDK
补齐 —— 单独跟进。

如果某台 Windows 机器需要在**没有**远程 sandbox 的情况下使用完整的 agent
工作流，请在 **WSL2** 中运行 skill-up。WSL2 是 Linux 环境，因此 `none` 与
`opensandbox` 两种 runtime —— 包括 agent 的 Node/nvm 引导 —— 都能无限制工作。

## 贡献者工具

Windows 默认没有 `make`。请改用 `scripts/windows/` 下的 PowerShell 脚本：

```powershell
# 安装 git hooks（等价于 `make hooks`）
powershell -NoProfile -File scripts/windows/hooks.ps1

# 将固定版本的 lint 工具装入 .tools/bin（等价于 `make lint-tools`）
powershell -NoProfile -File scripts/windows/lint-tools.ps1

# fmt-check + vet + revive + golangci-lint（等价于 `make verify`）
powershell -NoProfile -File scripts/windows/verify.ps1
```

这些脚本兼容 Windows Server 自带的 Windows PowerShell 5.1。PowerShell 7
不是必需依赖；如果已安装，也可以使用 `pwsh -NoProfile -File ...`。

构建和测试使用标准的 Go 工具链，本身就是跨平台的：

```powershell
go build -o bin/skill-up.exe ./cmd/skill-up
go test -race ./...
```

## 已知限制

- **Git Bash 下的长提示词**。原生 Windows 进程启动 MSYS2 Bash 时，带引号的
  命令行参数可能在约 8 KiB 处被截断。运行目标为 Windows 时，内置 CLI
  适配器通过文件传递提示词，调用 `agent_judge` 时也一样。即使调高
  `SKILL_UP_PROMPT_INLINE_MAX_BYTES`，也无法改为内联传递。若在 Windows
  上启动 skill-up，运行目标却是 Linux 沙箱，则仍按配置的阈值选择传递方式。
  使用支持该变量的旧版 skill-up 时，可在运行前通过 PowerShell 设置
  `$env:SKILL_UP_PROMPT_INLINE_MAX_BYTES = "0"`，强制通过文件传递提示词。
- **Kiro CLI** 需要 Bash 作为目标 shell，并预先安装 `kiro-cli`。
- **GitHub Copilot CLI** 需要 Bash 作为目标 shell，并预先安装 `copilot`。
- **原生运行真实 agent** —— Claude Code / Codex / Qoder CLI 通过基于 bash 的
  Node/nvm 引导脚本启动，该脚本无法在 `cmd.exe` 下运行。要在 Windows 上运行
  完整的 agent 评测，请预先自行安装 Node.js 和对应的 agent CLI，或使用 WSL2。
- **`.ps1` script judge 需要 Windows 目标** —— 当 runtime 目标是 POSIX
  （例如 `opensandbox` 的 Linux 沙箱）时，仅支持 `.sh` 脚本。
- **`cmd.exe` 会展开参数里的 `%VAR%`** —— 当宿主未发现 bash、回退到
  `cmd /d /s /c` 时，参数中的 `%NAME%` 子串仍会被 cmd 展开，命令行层面没有
  可靠的转义办法。不要把不可信字符串拼接到 shell 命令中。安装 Git Bash
  （skill-up 会自动发现）可完全避开此回退路径。

## 推荐工作流

- **编写并运行 script-judge 评测** —— 原生 Windows 即可。优先使用 `.ps1`
  script judge，或安装 Git for Windows 以支持 `.sh`。
- **运行完整的 agent 评测** —— 使用 **WSL2**，让评测器与 agent CLI 共享同一个
  POSIX 环境，避免路径与凭据的摩擦。
