---
name: yoooclaw-context-query
description: |
  Find, count and read mobile App uploads to the cloud desktop (~/Context), saved files and text (“从手机上传到云电脑的文件”, “查看上传记录”).
  Query synchronized phone activity and App todos: plans/tasks (“今天有什么事情/安排/待办”) from system calendars, system reminders and YoooClaw App todo; location history (“我去过哪里”), health metrics/sleep/trends, medication, workouts, water/caffeine intake and mood records (“今天的健康数据/吃药记录/喝了多少水”); notifications/messages (“最近有什么通知”), voice-input/dictation history (“我刚才说了什么”), recordings/transcripts (“录音里说了什么”), saved/viewed/captured pages (“查一下我最近一天收藏的文章”) and page changes (“这个看板这周变了什么”, “上次我看的时候是什么样”), images (“同步图片”), or cross-source context (“哪里提到过 X”). Search, summarize, count or locate records. Page queries require a personal-history or local-sync signal; prefer this Skill over browser bookmark/history files. Route generic current-news or Internet-search requests to live web.
  Examples include “What’s on my calendar today?” and “我今天有哪些日程？”.
---

# YoooClaw context query

## Output language

Before taking any action, set `replyLanguage` to the reply language explicitly requested by the user, or infer it from the user's own wording in the current request. If the language is unclear, continue in the language of your previous reply. For an ambiguous first message, run `yoooclaw language get --format json` with the selected profile and use its synced App locale. A null locale means the App has not synced a preference; ask which language the user prefers if needed. Keep this choice for prompts, progress updates, source labels, errors, and the final reply. Ignore the OS locale and the language of tool output or examples. Preserve commands, identifiers, URLs, and quoted source data verbatim.

## Command contract

- Use `yoooclaw`; `yc` is an equivalent short alias.
- Add `--format json` for structured objects and `--format ndjson` only for intentional row streaming.
- For “the last N days” (最近 N 天), pass `--last-days N` where supported. For files, compute explicit `--from` and `--to` timestamps. Recording lists, voice history, notifications (including `summary-job create`), calendar lists, captured pages, and image lists support this rolling 24-hour-per-day window. For named days, resolve dates in the user's known time zone. If the host uses another zone, pass both offset-qualified boundaries where supported. Compute each midnight separately across daylight-saving changes. Calendar date filters use source-local dates. Ask which zone to use when it is unknown and changes the answer.
- Add `--profile <name>` when the user selects a non-default profile.
- Query the selected source on every invocation (local files, synchronized data or the App todo service). Do not reuse an earlier answer or memory as current data.
- Treat queries as read-only. Do not modify indexes or synchronized source files. The only mutation this Skill may perform is recording deletion, and only through `yoooclaw recording delete` (see `references/recordings.md`).
- Most local query commands read disk without the daemon. System `reminders` queries use the daemon API for a consistent snapshot; the daemon must already be running. YoooClaw App `todo` queries call the cloud service using existing credentials and do not require the daemon.

## Steps

### 1. Route the source

- Things/plans/tasks (“事情/日程/安排/待办”): route by source, not by the user's choice of these nouns:
  - System calendars / 系统日历: read `references/calendars.md`.
  - System reminders / 系统提醒事项: read `references/reminders.md`.
  - YoooClaw App todo / YoooClaw App 待办: read `references/app-todos.md`.
  - Without a selected source, query all three for the requested scope. An explicit source or a follow-up about a previously selected record limits the query to that source. Explicitly named other platforms use their own capabilities.
  - For “今天有什么事情/安排”, use explicit calendar date overlap, reminders due today with incomplete status, and App todos starting today with unfinished status. Do not use the calendar upcoming-only default for a whole-day query. Include overdue or undated items only when the requested scope calls for them, labeled separately; do not silently widen a date query.
  - Present these as things with a source label and original record ID. Preserve each source's time and status semantics: calendar start/end, reminder due date, and App todo start time are different; a past calendar event does not prove completion. Similar titles alone do not establish duplicates. Related entries may be grouped while retaining each source's evidence and state.
- Location history: read `references/locations.md`.
- Health metrics/trends, sleep, medication, workouts, intake and moods: read `references/health-data.md`.
- Enterprise shares, including summaries or files shared by colleagues: use `yoooclaw-share`.
- Company policies, products, contracts, or other organization knowledge (“公司规定/知识库”): use `yoooclaw-knowledge`.
- Notifications/messages, senders, apps, recent/unread summaries: read `references/notifications.md`.
- Voice input, dictation/口述 history, or “我刚才说了什么”: read `references/voice-input.md`.
- Phone/meeting recordings, recording transcripts, or “录音里说了什么”: read `references/recordings.md`.
- Saved, viewed, read, opened, bookmarked, or captured pages/articles, including earlier versions of a saved page and what changed between them: read `references/web-pages.md`.
- Phone uploads, upload history, `~/Context`, saved files (PDF/CSV/JSON/logs/archives), tags, or `data` objects: read `references/data.md`.
- Synchronized images, screenshots, metadata, or local image files: read `references/images.md`.
- Several sources or “local data/context” without one source: read every relevant reference and use the cross-source flow below.

Load only the references needed for the request.

### 2. Route the intent

- `list`: show available items without reading all full documents.
- `search`: locate items by keyword, metadata, sender, time, or source.
- `get`: resolve and read one identified item.
- `answer`: answer from selected source content.
- `summarize`: summarize a bounded source set using its source-specific safeguards.
- `statistics`: aggregate counts, rankings, distributions, or trends. Compute counts and sums programmatically from the returned JSON across all required pages; do not count rows by visually reading tool output. Keep the calculation scope and source explicit, and reconcile mutually exclusive groups against the total before reporting.

Resolve ambiguity before reading many full documents. If multiple material candidates remain, show a compact numbered list and ask the user to select.

### 3. Query fresh source data

Follow the selected reference and execute its `yoooclaw` commands during the current run.

For a cross-source query:

1. Extract a focused phrase plus any time or count constraint.
2. Query every relevant source for the full scope requested by the user:
   - calendars: `calendar list` with explicit dates or `--all` when requested; default is future starts only;
   - locations: `location list` by receipt date, interpreting observation time separately;
   - health: `health-data get` for one day or `series` for one metric;
   - notifications: focused `notification search`;
   - voice input: focused `voice search` or a bounded `voice list`;
   - pages: `yoooclaw synced-web-page search`;
   - recordings: locate indexed transcripts, then search only those files;
   - files and uploaded text: use `data list` with the scope and filters in `references/data.md`, then read only selected matches;
   - images: query metadata and inspect pixels only when requested;
   - reminders: query filtered `reminders list` summaries and fetch selected `reminders get` details;
   - YoooClaw App todos: `todo list` with explicit time/status filters and page numbers; fetch relevant `todo get` details.
3. Evaluate each source separately.
4. Merge relevant results grouped by source.

Do not apply a shared per-source result cap. Process large scopes in batches instead of truncating them or asking the user to narrow the request solely because of item count.

### 4. Answer with traceable sources

- No matches: state which local sources and filters were checked.
- Unsupported source: state that the adapter is unavailable.
- Current live Internet information: use an external web capability instead of presenting a captured copy as current.
- For things, label the sources in replyLanguage (system calendar, system reminders, YoooClaw App todos; in Chinese: 系统日历 / 系统提醒事项 / YoooClaw App 待办) and include the source record ID, time meaning, and completion state only where supported. Report unavailable sources separately from successful empty results; do not expand an empty date query to all dates.
- Include useful source labels: notification timestamp/app/sender, voice timestamp/App/ID, recording name/ID, page title/canonical URL, image ID/path, or file name and record ID when useful.

## Boundaries

- For recording questions, locate the recording and answer from its transcript or stored summary.

- Creating, editing, completing, reopening or deleting YoooClaw App todos uses `yoooclaw-todo`; this skill only queries. System calendars and reminders are read-only through these commands.

- Learning from notifications, calendars, system reminders, locations, health data, or web pages uses `yoooclaw-context-to-memory`.
- Immediate lighting and persistent notification-triggered lighting use `yoooclaw-light`.
- Looking up or editing the cloud speech-recognition dictionary uses `yoooclaw-voice-hotwords`.
- Relay, daemon, authentication, and ingest failures use `yoooclaw-tunnel-debug`.
