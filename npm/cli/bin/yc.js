#!/usr/bin/env node
"use strict";

// @yoooclaw/cli launcher —— 解析当前平台对应的 optionalDependency 子包里的 Go
// 二进制并执行它，透传 argv 与退出码。子包按 package.json 的 os/cpu 字段由 npm
// 自动只安装匹配当前平台的那一个。
//
// 设计与 esbuild / turbo 一致：主包不含二进制，只含这个极薄 launcher。

const { spawnSync } = require("node:child_process");
const fs = require("node:fs");

function resolveBinary() {
  const platform = process.platform; // darwin | linux | win32
  const arch = process.arch; // arm64 | x64
  const pkg = `@yoooclaw/cli-${platform}-${arch}`;
  const binName = platform === "win32" ? "yc.exe" : "yc";
  try {
    return require.resolve(`${pkg}/bin/${binName}`);
  } catch {
    return null;
  }
}

const bin = resolveBinary();
if (!bin) {
  const target = `${process.platform}-${process.arch}`;
  process.stderr.write(
    `@yoooclaw/cli: platform binary missing for ${target}.\n` +
      "Possible causes:\n" +
      "  - Unsupported platform (supported: macOS/Linux x64 and arm64, Windows x64)\n" +
      "  - Optional dependencies were omitted (--no-optional / --omit=optional)\n" +
      "macOS / Linux installer: https://artifact.yoooclaw.com/cli/install.sh\n" +
      "Windows PowerShell installer: https://artifact.yoooclaw.com/cli/install.ps1\n",
  );
  process.exit(1);
}

if (process.platform !== "win32") {
  try {
    fs.chmodSync(bin, 0o755);
  } catch {
    // Best effort only: spawnSync will surface the real error if execution still fails.
  }
}

const result = spawnSync(bin, process.argv.slice(2), { stdio: "inherit" });
if (result.error) {
  process.stderr.write(`@yoooclaw/cli: cannot start binary: ${result.error.message}\n`);
  process.exit(1);
}
// 子进程被信号杀死时 status 为 null；统一以非零码退出。
process.exit(typeof result.status === "number" ? result.status : 1);
