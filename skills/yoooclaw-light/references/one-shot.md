# One-shot requests

## Select parameters

For display and lighting requests use `yoooclaw light send` with both `--title` and `--reason`.

- The title appears on screen, for example “Task complete” (“任务完成”) or “Attention needed” (“需要关注”).
- The reason is the notification body. For a lighting request, state why the light was triggered, e.g. “代码修改与校验已完成”.
- Derive these fields from the request and verified task status. Ask if the reason cannot be determined.

For display requests, supply a short title and a body of up to 30 characters. A successful response confirms dispatch. Report that in the user's language (“展示请求已下发”).

Choose a matching built-in preset.

| Preset | Effect |
|---|---|
| `green-steady` | Steady green, about 5 seconds |
| `green-breath` | Breathing green, about 8 seconds |
| `blue-wave` | Blue wave, about 5 seconds |
| `blue-breath` | Breathing blue, about 8 seconds |
| `red-steady` | Steady red, about 5 seconds |
| `red-breath` | Breathing red, about 8 seconds |
| `red-strobe-3` | Three short red flashes |
| `yellow-strobe-3` | Three short yellow flashes |

Default to green-steady. For a requested color with no effect, use its steady preset or build a steady segment. Reserve red and flashing effects for requests that call for them.

If no preset matches the color, mode, duration, or sequence, read [segments.md](segments.md) and build compatible `--segments`, applying its defaults for unspecified details. Use `--rule <name>` to play a saved rule on request.

## Send

```bash
yoooclaw light send \
  --preset green-steady \
  --title "<亮灯标题>" \
  --reason "<亮灯原因>" \
  --format json
```

Custom effect:

```bash
yoooclaw light send \
  --segments '[{"mode":"steady","duration_s":5,"brightness":192,"color":{"r":128,"g":0,"b":255}}]' \
  --title "<亮灯标题>" \
  --reason "<亮灯原因>" \
  --format json
```

Play milestone effects only at the agreed times. Use the requested effect or blue-wave for start/progress, green-steady after verified completion. Play failure effects only when agreed.

An explicit one-shot request authorizes dispatch. Indefinite playback with `--repeat` or `--repeat-times 0` requires an explicit request and separate risk confirmation.

## Verify

- Successful exit and top-level `ok=true`: report dispatch and the actual title, reason and preset/rule.
- For `ok=false`, report the redacted code/message. Hardware illumination is unconfirmed.
- Offline device: ask the user to check the device and app connection; stop retrying.
- Authentication failure: stop and ask the user to reconnect the current agent in the YoooClaw app.
- Network failure: retry at most once and report persistent failure.

Keep internal URLs, full service responses and bizUniqueId out of ordinary replies.
