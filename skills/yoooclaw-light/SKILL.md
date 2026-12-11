---
name: yoooclaw-light
description: Display text on the YoooClaw device, play a one-shot lighting effect, or manage rules that trigger lights on notifications (“通知→灯效”). Examples include “Show ‘Ready’ on the device screen” and 在设备屏幕上显示“准备好了”。
---

# Device display and lighting

## Output language

Before taking any action, set `replyLanguage` to the reply language explicitly requested by the user, or infer it from the user's own wording in the current request. If the language is unclear, continue in the language of your previous reply. For an ambiguous first message, run `yoooclaw language get --format json` with the selected profile and use its synced App locale. A null locale means the App has not synced a preference; ask which language the user prefers if needed. Keep this choice for prompts, progress updates, source labels, errors, and the final reply. Ignore the OS locale and the language of tool output or examples. Preserve commands, identifiers, URLs, and quoted source data verbatim.

Use the local CLI for immediate hardware requests and cloud notification rules.

## Select the operation

Choose by when the user wants the effect to happen. Read the corresponding reference before execution.

| Intent | Reference | Completion criterion |
|---|---|---|
| Display text or task results on the device | [One-shot requests](references/one-shot.md) | Verify dispatch in the response or report the failure |
| Play lights now or at an agreed task milestone | [One-shot requests](references/one-shot.md) | Verify dispatch or report the failure |
| Trigger lights on future notifications or manage existing rules | [Persistent rules](references/rules.md) | Verify changes or return the requested rules, including an empty result |

An online device receives immediate requests once. Cloud rules trigger on subsequent notifications. If the user requests both operations, execute and verify them separately in order.

## Execution

- Both routes require connectivity and a configured API key. Immediate requests also require an online device. Rule management works without a running daemon.
- Before the first lighting command, run `yoooclaw --version`. Report a missing CLI or invalid version.
- Place the global `--profile <name>` before the subcommand when the user selects a profile.
- Use `--format json` when supported and check both exit status and top-level `ok`.
- Read existing credentials. For reconfiguration use `yoooclaw auth set-api-key -` through stdin. Keep keys out of arguments and replies.
- For authentication, offline, network, and other errors, report the redacted code/message and one relevant next step. Retry a network write at most once; first verify an uncertain outcome with a read.

Report whether the display request was dispatched, the light request was dispatched, or a persistent rule was saved. Include the relevant title, body/reason, preset/rule, status and warnings. Chinese examples include “展示请求已下发”, “灯效请求已下发” and “持久规则已保存”.
