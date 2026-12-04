# @yoooclaw/cli

这是旧版 CLI 的 npm 启动器。自 0.18.1 起，新版 CLI 通过原生安装器分发。

macOS / Linux

```sh
curl -fsSL https://artifact.yoooclaw.com/cli/install.sh | sh
```

Windows PowerShell 5.1 或更高版本

```powershell
irm https://artifact.yoooclaw.com/cli/install.ps1 | iex
```

安装后运行 `yoooclaw --version` 查看版本。Windows 安装器验证新的 CLI 后会清理已检测到的旧版全局 npm 包，可传入 `-KeepNpm` 保留旧包。
