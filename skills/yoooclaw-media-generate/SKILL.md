---
name: yoooclaw-media-generate
description: >-
  Generate downloadable images and videos from prompts, ideas and references.
  Use for illustrations, posters, avatars, wallpaper, covers and product concepts.
  Image examples include “帮我画一只小猫”, “生成一张日落海边的图片”, “做一张咖啡店宣传海报”, “给这篇文章配张图” and “我想要一个卡通头像”.
  Use for text-to-video, image-guided video, first/last frames and animated scenes.
  Video examples include “生成一个小猫喝水的视频”, “帮我做一段 5 秒的海浪视频”, “把这段文字生成视频” and “做一个镜头缓慢推进森林的短片”.
  Also use for credit estimates and checking an existing video job.
  Examples include “生成这个视频要多少积分” and “刚才的视频生成好了吗”. An explicit request to create media is sufficient.
  Route asset searches, prompt-only writing and editing existing videos elsewhere.
  Examples include “Make a five-second video of ocean waves.” and “帮我做一段 5 秒的海浪视频。”.
---

# Image and video generation

## Output language

Before taking any action, set `replyLanguage` to the reply language explicitly requested by the user, or infer it from the user's own wording in the current request. If the language is unclear, continue in the language of your previous reply. For an ambiguous first message, run `yoooclaw language get --format json` with the selected profile and use its synced App locale. A null locale means the App has not synced a preference; ask which language the user prefers if needed. Keep this choice for prompts, progress updates, source labels, errors, and the final reply. Ignore the OS locale and the language of tool output or examples. Preserve commands, identifiers, URLs, and quoted source data verbatim.

Use the bundled Python 3 standard-library scripts. Choose the requested media type; query existing videos by original task ID.

## Workflow

1. For each new request, ask the user to confirm this run's specifications, even when supplied in the initial request. For images confirm tier and count; for videos confirm resolution (480P/720P/1080P), duration (2–30 whole seconds) and count. Confirm source images and order as applicable. For “再来一张/一段”, get fresh choices. Present user-facing options without internal model or routing details.
2. Run estimate with the confirmed choices. Present the specifications and total estimate_response.credits. Stop if the estimate fails or the price is unknown.
3. Obtain explicit approval for this quote before using --confirmed. Changed specifications or prices require a new estimate and authorization.
4. Deliver valid results using reply_markdown. The response provides estimated credits; actual charges are unavailable.

Carry confirmed options through estimating, submitting, polling and delivery within this run. To resume an existing job, query its original ID directly. A new generation or redo starts a new selection and approval flow.

### Confirm options

- Bundle tier, resolution, duration, count and style questions in AskUserQuestion if available; otherwise ask in text.
- Treat submitted tool selections and free text as valid confirmations. Record each chosen value without asking the user to repeat it.
- Estimate once all required choices are clear. Ask only about missing, ambiguous, conflicting or changed fields. For example, retain both values in “480P、写实动物”.
- After estimating, ask for spending authorization using the confirmed options and total credits. An empty, cancelled or unsubmitted answer leaves the relevant choice open.

### Count submissions

- Before generate, reconcile confirmed counts, planned submits and in-flight requests. Resolve unclear counts during specification selection. Generate only requested outputs.
- For one image prompt, --n 3 requests three outputs in one submit. Submit distinct requests separately; split only to meet per-call limits. Each video generate creates one task. Obtain approval for the entire count and credit estimate.
- Record the process/session, submitted count, task IDs and associated request immediately. Assign a single submitter per request. Follow in-flight processes before any further submission.
- Progress checks, repeated confirmations, resends and PENDING/RUNNING/QUEUED states all use the original result or task. Preview and download refer to one output.
- Timeouts, HTTP 503, lost responses and unknown process status require verification of the original request before treating it as unsubmitted (“未提交”). Report failures or missing outputs and obtain fresh authorization before another paid submission.

### Prepare chat attachments

For uploaded references and first/last frames:

1. Match this request's attachments in the runtime's wuying-agent-workspace/.wuying-agent-runner/attachments/ by metadata, filename and content. Resolve the actual runtime path. Ask when the match is uncertain.
2. Copy verified inputs to media-inputs/ in the user's actual working directory. Create it if needed, retain originals, use unique filenames, and verify each copy matches the readable source.
3. Pass absolute copies to image_generate.py generate --image, video_generate.py generate --image, or --first-frame / --last-frame. Preserve confirmed order. The scripts encode local files as Base64 data URLs.

### Deliver results (结果交付)

Scripts download to --save-dir (default media-results/ under the current working directory) and return reply_markdown. Use the requested save directory and verified workspace. Use the script's links directly.

- Paste reply_markdown as ordinary Markdown with exact URLs. Translate bracketed labels if needed. Preserve the link syntax without escaping it, using image-preview syntax or adding a code fence.
- List saved paths from files. If download_failed is present, report how many local saves failed and provide the available download links.
- For a resend, retrieve the original reply_markdown or query the original video task ID. Avoid another paid generation.
- If the reply validator detects a changed URL, replace it exactly with the supplied correct URL and reissue the full reply.
- If the script fails, has no valid result or its output is truncated, verify the original task and report unavailability until the URL is known.

## Images

Generate or edit 1–4 images for the same prompt per submit (--n defaults to 1). Submit distinct requests separately. Offer both tiers using the known prices.

| Tier | Reference credits per image | CLI tier |
| --- | --- | --- |
| Standard | 10 | `standard` |
| Professional | 25 | `professional` |

Replace {baseDir} with this skill's absolute path.

```bash
python3 {baseDir}/scripts/image_generate.py estimate --tier standard
python3 {baseDir}/scripts/image_generate.py generate --tier standard --prompt '一只戴着墨镜的奶牛猫，坐在日落海边' --confirmed
```

Image generation waits synchronously with a 300-second network timeout. A successful result looks like this:

```json
{"status":"success","images":["https://..."],"files":["/abs/path/media-results/....png"],"reply_markdown":"[...（点击下载）](https://...)"}
```

Deliver the valid reply_markdown and report local save failures. Confirm uncertain responses before another submission. Only URL outputs are parsed. For estimates use --count for the total number of images at a tier, including separate prompts, and sum estimates across tiers. The estimate already covers the total count. Use --n for generation (1–4 per prompt); confirmed, estimated and submitted totals must agree.

### Output sizes

Use --size for text-to-image and editing, or omit it for backend defaults.

| Scenario | Sizes |
| --- | --- |
| Standard text-to-image | 1K, 2K |
| Professional text-to-image without reference images or grouped output | 1K, 2K, 4K |
| Either tier with reference images | 1K, 2K |

--n counts independent images; grouped generation and custom pixel dimensions are unavailable. Confirm the requested size each time. If unsupported, ask for a new selection before changing tier or references. Professional 4K passes parameter validation; live generation remains unverified.

```bash
python3 {baseDir}/scripts/image_generate.py estimate --tier professional --count 1
python3 {baseDir}/scripts/image_generate.py generate --tier professional --n 1 --size 4K --prompt '雪山日落，光线自然，细节丰富' --confirmed
```

Use --confirmed in these examples only after the current specifications and quote are authorized.

### Edit with reference images

Confirm edits, reference order, tier and output count, then estimate and obtain spending authorization. Repeat --image up to nine times; --n counts outputs (1–4).

```bash
python3 {baseDir}/scripts/image_generate.py estimate --tier professional --count 2
python3 {baseDir}/scripts/image_generate.py generate --tier professional --n 2 --prompt '保持图1主体不变，参考图2风格，将背景换成雪山日落' --image '/absolute/path/source.webp' --image 'https://example.com/style.webp' --size 1K --negative-prompt '模糊，畸变，文字' --seed 123456 --prompt-extend false --watermark false --confirmed
```

A verified single-image standard edit used `--size 1K --negative-prompt '模糊，畸变，文字' --seed 123456 --prompt-extend false --watermark false`. Confirm actual options each time. Output dimensions may vary.

Replace sample URLs and paths with actual inputs. Send top-level image array and prompt to /images/generations. Omit --image for text-only generation.

- Accept public HTTP(S), Base64 data URLs or local paths. Local files are encoded internally. Keep Base64 out of logs and replies.
- Allow JPEG/JPG, opaque PNG, BMP and WEBP, up to 20 MB each, 240–8000 pixels per side and aspect ratios 1:8–8:1. Scripts check size/signatures for local/Base64 inputs; the server validates full decoding, dimensions, alpha and remote inputs.
- Use provider-accessible URLs with signatures intact. Use redirecting media URLs only if the provider supports their 302 redirects.
- Editing prompts allow 5000 characters. Editing supports 1K and 2K (default 2K). For custom dimensions or 4K, explain available sizes and obtain a new selection.
- Optional for editing only: nonempty --negative-prompt, --seed 0–2147483647, --prompt-extend true|false and --watermark true|false. Omit unspecified options. A seed does not guarantee identical outputs.
- Both tiers support the edit contract when the backend route supports editing. On rejection report the error, preserving references and tier without resubmission. Timeout is 300 seconds.

## Video

For every new video request confirm resolution and a whole-number duration of 2–30 seconds. If unsupported, ask for a new choice before estimating or submitting. Never round or clamp on the user's behalf. Estimate the new selection and obtain authorization for its total before submission.

| Resolution | Reference credits per second |
| --- | --- |
| 480P | 25 |
| 720P | 50 |
| 1080P | 100 |

Use the actual estimate for total credits. Pass identical explicit --seconds for estimation (seconds) and generation (parameters.duration).

```bash
python3 {baseDir}/scripts/video_generate.py estimate --resolution 720P --seconds 5
python3 {baseDir}/scripts/video_generate.py generate --resolution 720P --seconds 5 --prompt '生成一个小猫的视频' --confirmed
python3 {baseDir}/scripts/video_generate.py query '<task_id>'
```

### References and boundary frames

- Text only: pass --prompt.
- Reference image: pass --image and --prompt. The image guides content without fixing the first frame.
- First frame: pass --first-frame and --prompt.
- Both frames: confirm order and pass --first-frame, --last-frame and --prompt. A last frame requires a first frame.
- All three accept public HTTP(S), Base64 data URLs or local paths, including legacy --image-url, --first-frame-url and --last-frame-url names. Preserve signed URLs. Keep encoded bytes out of logs and replies.
- Use JPEG/JPG, opaque PNG, BMP or WEBP within 20 MB, 240–8000 pixels per side and aspect ratio 1:8–8:1. Script checks local/Base64 size, signature and MIME. Server validates decoding, pixels, alpha and remote images.
- Reference mode and frame mode are mutually exclusive. Submit Wan 3.0 input.media via supported extension fields. Live verification is pending; report any rejection without dropping inputs, switching modes/models or retrying automatically.
- Estimate and authorize the same resolution and duration before submitting once. Poll and deliver normally.

```bash
python3 {baseDir}/scripts/video_generate.py generate --resolution 720P --seconds 5 --prompt '小猫转头看向镜头' --image '/absolute/path/cat.jpg' --confirmed
python3 {baseDir}/scripts/video_generate.py generate --resolution 720P --seconds 5 --prompt '从日出平滑过渡到夕阳' --first-frame '/absolute/path/start.jpg' --last-frame 'https://example.com/end.jpg' --confirmed
```

Replace example paths with the user's images. Use --confirmed only for authorized generation.

generate submits once, prints task ID/status immediately and polls with the full ID in the same process for up to 1200 seconds after submission by default. Follow the original process; configure a sufficient execution timeout. Deliver on success.

Use query after the original process exits or is interrupted. Its default wait is also 1200 seconds. --wait controls polling; generate --wait 0 submits only, query --wait 0 checks once. Poll every ten seconds; each connection/read timeout is bounded by remaining time and 60 seconds. Initial submission time is outside the polling window.

### Execute and wait

Claude Code installation merges hooks into ~/.claude/settings.json for new and resumed sessions. PreToolUse checks timeout and foreground execution and injects the session ID. The script records task IDs, processes and states under ~/.cache/yoooclaw/media-waits/ without keys or input media. Stop keeps waiting until completion, explicit failure or expiry even when stop_hook_active is true. Follow the original process or resume its task after interruption. Other agents follow the same waiting rules; hooks do not provide cross-turn hosting or notifications.

- For generate or a waiting query use a 20-minute execution tool timeout (1200000 milliseconds). Set it on the tool call, independently of Python --wait.
- Run in the foreground. Keep waiting on the original task until success, failure, polling expiry or confirmed interruption.
- If the host backgrounds a process automatically, retain the execution ID and keep waiting. Report progress from that process without promising later background notifications.
- If the host rejects the timeout or the process stops, report the actual constraint and retain the ID. Resume only the original task if needed. Tool timeout and polling windows are independent; submission and downloading can consume extra time.

For terminal status at submission, deliver the result or report failure immediately. Diagnostics are redacted and length-limited.

Interpret script output:

- PENDING / RUNNING / QUEUED: wait on the original process, reporting progress as needed.
- SUCCEEDED with video_url: deliver reply_markdown and report local save failures.
- FAILED / CANCELED / CANCELLED: report code, message, task ID and available request_id. State when no reason was supplied.
- wait_expired: true means the polling window ended. Retain the ID and latest status for a later query.
- For unknown status, malformed responses or query errors, retain the task ID and report the issue without resubmitting.

A task ID confirms submission. A valid video URL confirms generation. query always reads the original task.

## Configuration and errors

Shared code lives in [scripts/client.py](scripts/client.py). Read MODEL_PROXY_API_KEY only from ~/.config/yoooclaw/credentials. Use Bearer authentication. The credentials file accepts KEY=VALUE lines, blank lines, full-line # comments and outer single or double quotes; read it without shell execution or variable expansion. Keep credentials out of prompts, logs and replies.

Use https://openclaw-service.yoooclaw.com/model-proxy/v1, ignoring configured baseUrl, cookies and other credential sources. Report invalid configuration without exposing secrets.

Estimate with GET query parameters. On failure scripts emit status=error and message and exit 1. Retain video task IDs and redacted diagnostic fields when available.

Report generation HTTP errors, timeouts and invalid results without automatically retrying paid requests. Query existing IDs or verify the submission in service records if the ID is unknown. Summarize redacted errors to the user.

Report actual service or parameter errors. Authentication, balance and service failures do not establish an invalid duration. Changes to duration, resolution or model require a new selection, estimate and authorization. Verify uncertain outcomes first.
