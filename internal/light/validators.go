package light

import (
	"fmt"
	"math"
)

// MaxSegments 是 segments 校验的上限（与 MaxLightSegments 同值）。
const MaxSegments = 12

// validModes 是允许的 segment 模式。
var validModes = []string{"wave", "breath", "strobe", "steady", "color_flow"}

// ValidationError 是单个字段的校验错误。
type ValidationError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// ValidationWarning 是不阻塞的告警（如 color_flow 单锚点误用）。
type ValidationWarning struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ValidationResult 是 segments 校验结果。无效时 Errors 非空。
type ValidationResult struct {
	Valid    bool
	Segments []map[string]any
	Errors   []ValidationError
	Warnings []ValidationWarning
}

// ValidateSegments 校验 segments（接受解码后的 JSON 值）。
func ValidateSegments(raw any) ValidationResult {
	arr, ok := raw.([]any)
	if !ok {
		return invalid("segments", "must be an array")
	}
	if len(arr) == 0 {
		return invalid("segments", "cannot be empty")
	}
	if len(arr) > MaxSegments {
		return invalid("segments", fmt.Sprintf("maximum %d segments", MaxSegments))
	}

	var errs []ValidationError
	var warnings []ValidationWarning
	for i, seg := range arr {
		validateSegment(seg, fmt.Sprintf("segments[%d]", i), &errs, &warnings)
	}
	if len(errs) > 0 {
		return ValidationResult{Valid: false, Errors: errs}
	}
	segs := make([]map[string]any, len(arr))
	for i, seg := range arr {
		segs[i], _ = seg.(map[string]any)
	}
	return ValidationResult{Valid: true, Segments: segs, Warnings: warnings}
}

func invalid(field, message string) ValidationResult {
	return ValidationResult{Valid: false, Errors: []ValidationError{{Field: field, Message: message}}}
}

func validateSegment(raw any, prefix string, errs *[]ValidationError, warnings *[]ValidationWarning) {
	seg, ok := raw.(map[string]any)
	if !ok {
		add(errs, prefix, "must be an object")
		return
	}

	mode, _ := seg["mode"].(string)
	if !contains(validModes, mode) {
		add(errs, prefix+".mode", fmt.Sprintf("unsupported mode '%v'; supported: %s", stringifyMode(seg["mode"]), joinSlash(validModes)))
	}

	validateNonNegativeNumber(seg["duration_s"], prefix+".duration_s", errs, "must be a nonnegative number (0 means unlimited duration)")

	switch mode {
	case "wave":
		validateForegroundSegment(seg, prefix, errs)
		validateOptionalNonNegativeNumber(seg["interval_ms"], prefix+".interval_ms", errs)
		validateOptionalDirection(seg["direction"], prefix+".direction", errs)
		validateOptionalWindow(seg["window"], prefix+".window", errs)
		validateOptionalBackground(seg["background"], prefix+".background", errs)
	case "color_flow":
		validateForegroundSegment(seg, prefix, errs)
		validateOptionalNonNegativeNumber(seg["interval_ms"], prefix+".interval_ms", errs)
		validateOptionalDirection(seg["direction"], prefix+".direction", errs)
		validateOptionalWindow(seg["window"], prefix+".window", errs)
		validateOptionalBackground(seg["background"], prefix+".background", errs)
		if !hasNonZeroRgb(seg["color"]) && !hasNonZeroRgb(seg["background"]) {
			add(errs, prefix, "color_flow requires at least one nonzero color anchor (color or background)")
		}
		detectColorFlowSingleAnchorMisuse(seg, prefix, warnings)
	case "breath":
		validateForegroundSegment(seg, prefix, errs)
		validateOptionalBreathTiming(seg["breath_timing"], prefix+".breath_timing", errs)
	case "strobe":
		validateForegroundSegment(seg, prefix, errs)
		validateOptionalNonNegativeNumber(seg["interval_ms"], prefix+".interval_ms", errs)
	case "steady":
		validateForegroundSegment(seg, prefix, errs)
	default:
		validateOptionalNonNegativeNumber(seg["brightness"], prefix+".brightness", errs)
		validateOptionalColor(seg["color"], prefix+".color", errs)
		validateOptionalNonNegativeNumber(seg["interval_ms"], prefix+".interval_ms", errs)
		validateOptionalDirection(seg["direction"], prefix+".direction", errs)
		validateOptionalWindow(seg["window"], prefix+".window", errs)
		validateOptionalBreathTiming(seg["breath_timing"], prefix+".breath_timing", errs)
		validateOptionalBackground(seg["background"], prefix+".background", errs)
	}
}

func validateForegroundSegment(seg map[string]any, prefix string, errs *[]ValidationError) {
	validateNumberInRange(seg["brightness"], prefix+".brightness", errs, 0, 255, "must be a number from 0 to 255")
	validateColor(seg["color"], prefix+".color", errs)

	mode, _ := seg["mode"].(string)
	if b, ok := seg["brightness"].(float64); mode != "steady" && ok && b == 0 {
		add(errs, prefix+".brightness", "brightness=0 is valid only for steady; firmware filters other modes")
	}
}

func validateOptionalBreathTiming(value any, field string, errs *[]ValidationError) {
	if value == nil {
		return
	}
	bt, ok := value.(map[string]any)
	if !ok {
		add(errs, field, "must be an object")
		return
	}
	validatePositiveNumber(bt["rise_ms"], field+".rise_ms", errs, "rise_ms must be positive")
	validateNonNegativeNumber(bt["hold_ms"], field+".hold_ms", errs, "hold_ms must be nonnegative")
	validatePositiveNumber(bt["fall_ms"], field+".fall_ms", errs, "fall_ms must be positive")
	validateNonNegativeNumber(bt["off_ms"], field+".off_ms", errs, "off_ms must be nonnegative")
}

func validateOptionalBackground(value any, field string, errs *[]ValidationError) {
	if value == nil {
		return
	}
	bg, ok := value.(map[string]any)
	if !ok {
		add(errs, field, "must include numeric r/g/b/brightness")
		return
	}
	validateColor(bg, field, errs)
	validateNumberInRange(bg["brightness"], field+".brightness", errs, 0, 255, "must be a number from 0 to 255")
}

func validateOptionalColor(value any, field string, errs *[]ValidationError) {
	if value == nil {
		return
	}
	validateColor(value, field, errs)
}

func validateColor(value any, field string, errs *[]ValidationError) {
	c, ok := value.(map[string]any)
	if !ok {
		add(errs, field, "must include numeric r/g/b")
		return
	}
	validateNumberInRange(c["r"], field+".r", errs, 0, 255, "must be a number from 0 to 255")
	validateNumberInRange(c["g"], field+".g", errs, 0, 255, "must be a number from 0 to 255")
	validateNumberInRange(c["b"], field+".b", errs, 0, 255, "must be a number from 0 to 255")
}

func validateOptionalDirection(value any, field string, errs *[]ValidationError) {
	if value == nil {
		return
	}
	if d, ok := value.(string); !ok || (d != "ltr" && d != "rtl") {
		add(errs, field, "direction must be ltr or rtl")
	}
}

func validateOptionalWindow(value any, field string, errs *[]ValidationError) {
	if value == nil {
		return
	}
	w, ok := value.(float64)
	if !ok || (w != 1 && w != 2 && w != 3) {
		add(errs, field, "window must be 1, 2, or 3")
	}
}

func validateOptionalNonNegativeNumber(value any, field string, errs *[]ValidationError) {
	if value == nil {
		return
	}
	validateNonNegativeNumber(value, field, errs, "must be a nonnegative number")
}

func validatePositiveNumber(value any, field string, errs *[]ValidationError, message string) {
	if value == nil {
		return
	}
	if n, ok := value.(float64); !ok || !isFinite(n) || n <= 0 {
		add(errs, field, message)
	}
}

func validateNonNegativeNumber(value any, field string, errs *[]ValidationError, message string) {
	if n, ok := value.(float64); !ok || !isFinite(n) || n < 0 {
		add(errs, field, message)
	}
}

func validateNumberInRange(value any, field string, errs *[]ValidationError, min, max float64, message string) {
	if n, ok := value.(float64); !ok || !isFinite(n) || n < min || n > max {
		add(errs, field, message)
	}
}

func hasNonZeroRgb(value any) bool {
	m, ok := value.(map[string]any)
	if !ok {
		return false
	}
	for _, k := range []string{"r", "g", "b"} {
		if n, ok := m[k].(float64); ok && isFinite(n) && n > 0 {
			return true
		}
	}
	return false
}

// detectColorFlowSingleAnchorMisuse 对「单一极端纯色前景锚点 + 无有效底色」推一条 warning。
func detectColorFlowSingleAnchorMisuse(seg map[string]any, prefix string, warnings *[]ValidationWarning) {
	fg := extractChannels(seg["color"])
	if fg == nil {
		return
	}
	bg := extractChannels(seg["background"])
	bgBrightness := 0.0
	if bgm, ok := seg["background"].(map[string]any); ok {
		if v, ok := bgm["brightness"].(float64); ok && isFinite(v) {
			bgBrightness = v
		}
	}
	bgActive := bg != nil && anyPositive(bg) && bgBrightness > 0
	if bgActive {
		return
	}
	var activeFg []float64
	for _, c := range fg {
		if c > 0 {
			activeFg = append(activeFg, c)
		}
	}
	if len(activeFg) != 1 || activeFg[0] < 192 {
		return
	}
	*warnings = append(*warnings, ValidationWarning{
		Field: prefix,
		Code:  "COLOR_FLOW_SINGLE_ANCHOR_MISUSE",
		Message: "color_flow has one pure foreground color and no effective background anchor. The effect varies brightness within one hue." +
			"Use mode='wave' for a single-color wave or set background as a second anchor for multicolor flow.",
	})
}

func extractChannels(value any) []float64 {
	m, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	out := make([]float64, 3)
	for i, k := range []string{"r", "g", "b"} {
		if n, ok := m[k].(float64); ok && isFinite(n) {
			out[i] = n
		}
	}
	return out
}

func anyPositive(vals []float64) bool {
	for _, v := range vals {
		if v > 0 {
			return true
		}
	}
	return false
}

func add(errs *[]ValidationError, field, message string) {
	*errs = append(*errs, ValidationError{Field: field, Message: message})
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func joinSlash(list []string) string {
	out := ""
	for i, s := range list {
		if i > 0 {
			out += "/"
		}
		out += s
	}
	return out
}

func isFinite(v float64) bool {
	return !math.IsInf(v, 0) && !math.IsNaN(v)
}

func stringifyMode(v any) string {
	if v == nil {
		return "undefined"
	}
	return fmt.Sprintf("%v", v)
}

func trimNum(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%d", int(v))
	}
	return fmt.Sprintf("%v", v)
}
