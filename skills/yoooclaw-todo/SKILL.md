---
name: yoooclaw-todo
description: Create, edit, complete, reopen or delete personal YoooClaw App todos. Query explicitly selected App todos or follow up on a selected item. Route general schedule queries (“今天有什么事情/日程/安排/待办”) to yoooclaw-context-query. Examples include “Add a todo to call Alex tomorrow at three.” and “加个待办，明天下午三点给 Alex 打电话。”
---

# App todos

## Output language

Before taking any action, set `replyLanguage` to the reply language explicitly requested by the user, or infer it from the user's own wording in the current request. If the language is unclear, continue in the language of your previous reply. For an ambiguous first message, run `yoooclaw language get --format json` with the selected profile and use its synced App locale. A null locale means the App has not synced a preference; ask which language the user prefers if needed. Keep this choice for prompts, progress updates, source labels, errors, and the final reply. Ignore the OS locale and the language of tool output or examples. Preserve commands, identifiers, URLs, and quoted source data verbatim.

Use `yoooclaw --format json todo` (or yc), CLI 0.11.0 or later. Use existing local credentials and environment, and the selected global --profile. The daemon is optional. Keep keys out of arguments and replies.

## Choose the source

Route general read-only plans/tasks queries to yoooclaw-context-query across calendars, reminders and App todos. Use this Skill for explicit App todo queries and selected-item follow-ups. Default unspecified personal todo writes here, e.g. “创建明天下午三点的会议待办” or “把会议待办改到四点”. Installed third-party tools and the word “日程” do not select an external platform. Follow the explicitly named platform or the selected record. App todos do not invite attendees or manage meetings.

If the requested external platform fails or lacks authorization, report that outcome. Write an App todo only if the user subsequently selects this destination.

## Choose the operation

- todo list: use the standalone defaults below, overridden by explicit filters. Follow-ups retain previous filters except requested changes. Name-only lookups have no date limit. Time bounds include the start, exclude the end and exclude untimed items. Restart pagination when filters change.
- todo get <todoId>: use an ID returned by a query and keep it as a string.
- todo create: infer missing details from context and current local time. Create without reconfirming. Preserve explicit past times.
- todo update <todoId>: supply only changed fields. Omission preserves values; null clears. is-done=true completes, false reopens. Resolve ambiguous edits before updating the original item.
- todo delete <todoIds...> --confirmed: list the specific targets and ask for fresh confirmation on every deletion request, even “确认删除” or “不用再问”. Pass --confirmed only after the user confirms these targets. Stop on cancellation or no reply.

## Defaults for standalone App todo queries

| User request | Time range | Completion filter |
| --- | --- | --- |
| What do I have to do? (看看待办／今天有什么要做／我有什么没完成的／我有什么要做的) | Today | `--is-done false` |
| What's planned tomorrow? (明天有什么安排) | Tomorrow | `--is-done false` |
| Show completed items (查一下已完成的) | Today | `--is-done true` |
| Show all todos (查看全部待办) | Unbounded | `--is-done null` |

For today/tomorrow compute both local midnights in the user's time zone and pass offset-qualified --start-time and --end-time. For all unfinished items (“全部未完成”), omit bounds and use --is-done false. Bare CLI list defaults to unfinished items across dates.

## Times and structured input

Keep the default 20 items per page. Omit --page-size and pageSize. Increment --page-no or pageNo with unchanged filters until the requested count is reached or isLastPage=true.

dueAt is the start time. For timed items pass ISO with the user's offset; for all-day use YYYY-MM-DD and isFullDay=true. Untimed items use null and isFullDay=false. Send both fields when switching timed/all-day. The CLI converts to UTC.

All commands accept --json-file <path>, or - for a JSON object from stdin. Choose either JSON or field flags. Use a quoted heredoc for shell input.

```sh
yoooclaw --format json todo create --json-file - <<'JSON'
{"title":"会议","dueAt":"2026-09-11T15:00:00+08:00","isFullDay":false}
JSON
```

Dates and offsets in the example are illustrative. Resolve actual dates in the user's zone. Report a service rejection for untimed items without inventing a time.

## Results and retries

Check exit status and JSON ok. On successful creation, report the actual title and start time, and indicate where to find the item on the app home screen or list (“已添加到待办列表，可在 App 首页的待办卡片或列表中查看”). Give the confirmation once without a navigation button.

Create returns requestKey. Verify uncertain outcomes before retrying with the original --request-key and identical arguments. duplicated=true indicates replay. The CLI already handles one transport retry.

Content and status changes can succeed independently. Report contentUpdated, statusUpdated and unprocessedTodoIds and retry only failed work. Preserve auth code/message; advise enabling the feature only when explicitly disabled. After deletion, report the result without directing users to the deleted item.
