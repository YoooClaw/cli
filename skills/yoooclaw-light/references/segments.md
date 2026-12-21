# Custom lighting segments

Use this reference when presets cannot represent the requested effect. Build the closest finite effect; light send validates it locally before dispatch.

## Structure

Pass a JSON array of 1–12 segments to --segments in playback order. Each needs mode and a nonnegative duration_s.

- Prefer native finite durations of 0.5, 1, 2, 3, 5, 6, 8, 16, 24, 32 or 48 seconds. Other durations are quantized to the nearest step.
- duration_s: 0 means indefinite duration and requires an explicit request and reconfirmation.
- Each RGB channel is 0–255. Match the requested color; default to green (0,255,0).
- Brightness is 0–255, default 192. Only steady allows zero.
- Default to 5 seconds per segment, 8 for breathing. Use interval_ms 300 for strobe, 200 for wave, with direction ltr and window 2.

## Modes

### steady

Steady illumination takes mode, duration_s, brightness and color.

```json
[{"mode":"steady","duration_s":5,"brightness":192,"color":{"r":128,"g":0,"b":255}}]
```

### breath

Breathing supports optional breath_timing. Omit for firmware defaults. Custom timing requires rise_ms > 0, hold_ms >= 0, fall_ms > 0 and off_ms >= 0.

```json
[{"mode":"breath","duration_s":8,"brightness":192,"color":{"r":255,"g":128,"b":0}}]
```

### strobe

Set a nonnegative interval_ms. Prefer native steps of 50, 100, 200, 300, 500, 600, 800, 1600, 2400, 3200 or 4800 ms.

```json
[{"mode":"strobe","duration_s":2,"interval_ms":300,"brightness":192,"color":{"r":255,"g":0,"b":255}}]
```

### wave

A single-color wave adds interval_ms, direction (ltr/rtl) and window (1/2/3). Optional background takes RGB plus brightness.

```json
[{"mode":"wave","duration_s":5,"interval_ms":200,"brightness":192,"color":{"r":0,"g":255,"b":255},"direction":"ltr","window":2,"background":{"r":0,"g":0,"b":0,"brightness":0}}]
```

### color_flow

Color flow uses wave fields; at least one anchor must be nonblack. For multiple colors, set foreground color and background with positive brightness. Use wave for single-color flow.

```json
[{"mode":"color_flow","duration_s":8,"interval_ms":300,"brightness":192,"color":{"r":255,"g":0,"b":128},"direction":"ltr","window":2,"background":{"r":0,"g":64,"b":255,"brightness":192}}]
```

## Generate and validate

1. Map requested colors, modes, directions, duration, speed, brightness and sequence to segments. Apply defaults only for unspecified details.
2. Default to one finite playback. Confirm indefinite duration or repeats separately.
3. Pass the compact JSON array as one --segments argument, with both --title and --reason.
4. For VALIDATION_FAILED, correct only the invalid fields and retry once. Follow one-shot verification for other failures.
