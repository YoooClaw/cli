# Persistent notification lighting rules

## Create

For “play Y when notification X arrives” (“当 X 通知出现时播放 Y 灯效”), pass a faithful, complete natural-language `--intent` to the cloud agent to compile and save.

```bash
yoooclaw lightrule create \
  --intent "微信群里有人@我时红灯快闪" \
  --format json
```

Ask for missing triggers or effects only if context cannot resolve them. Preserve the requested app, sender, keywords, colors, modes and counts; let the service compile segments. Create complete rules directly. Confirm indefinite effects such as “一直、持续、不停、无限” before creation.

Require successful exit and top-level `ok=true`, then verify with `lightrule show <id> --format json`. Report actual name/ID, title, enabled state and warnings. If verification fails, report creation success and verification failure without creating again (“创建已返回成功，详情核验失败”). Saving a rule does not confirm a notification match.

## Inspect and manage

```bash
yoooclaw lightrule list --format json
yoooclaw lightrule show <id-or-name> --format json
yoooclaw lightrule disable <id-or-name> --format json
yoooclaw lightrule enable <id-or-name> --format json
yoooclaw lightrule +off --format json
yoooclaw lightrule +on --format json
```

- Resolve ambiguous titles with list. Use a unique returned ID or ask the user to choose among matches.
- For “暂停/暂时关闭” use disable to retain the definition.
- Use +off/+on only for explicit requests affecting all rules (“全部停用/全部启用”). Check both top-level ok and each results[].ok and report partial failures.

## Update

```bash
# Recompile the complete rule from a new intent
yoooclaw lightrule update <id-or-name> \
  --intent "改成绿灯呼吸" --format json

# Update only specified fields
yoooclaw lightrule update <id-or-name> \
  --title "老板微信" --repeat-times 3 --format json
```

Use --intent for natural-language changes. It conflicts with --title, --description, --segments and --repeat-times. Pass --segments only when the user supplies structured segments. Confirm indefinite playback before --repeat or --repeat-times 0.

Verify updated fields and enabled state with show. Do not repeat the update on verification failure.

## Delete

Deletion is a cloud soft delete. Verify the target with show and execute only on explicit deletion requests.

```bash
yoooclaw lightrule delete <id-or-name> --yes --format json
```

Require both ok=true and deleted=true. Clarify ambiguous targets; use disable when the user only wants to prevent triggering (“不想让它触发”).

For an explicit request to delete all persistent rules:

1. List all undeleted IDs, names and their count, present the affected set and obtain confirmation.
2. Delete serially with `delete <id> --yes --format json`, verifying each result.
3. Stop on failure or uncertainty and report the deleted and remaining items.

The CLI supports per-rule deletion. One-shot effects and presets cannot be deleted.

## Failures

- AUTH_REQUIRED: configure the key through stdin.
- NOT_FOUND: use lightrule list to resolve the target again.
- VALIDATION_FAILED: report redacted field errors. Keep natural-language compilation failures on the intent route.
- Network error: verify uncertain writes via list/show before retrying at most once.
- A cloud warning can accompany a successful write. Report it before considering any retry.
- If a saved rule does not trigger, verify its definition and enabled state with lightrule show, then run yoooclaw doctor --format json. Trigger an immediate effect only on request.
