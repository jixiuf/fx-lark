// Package card builds Feishu interactive card JSON in the schema 2.0 shape
// used by both CardKit streaming cards and regular interactive replies.
package card

import "strings"

const (
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
	StatusStopped = "stopped"
)

const StopAction = "fx_lark_stop"
const waitingText = "正在回复…"

// BuildCard returns a schema 2.0 card. When streaming is true and status is
// running the card is marked streaming_mode so CardKit prints content as it
// is pushed.
func BuildCard(status, body, note, key, runID string, streaming bool, printFrequencyMs, printStep int) map[string]any {
	running := status == StatusRunning
	body = strings.TrimSpace(body)
	note = normalizeNote(note)

	elements := make([]any, 0, 2)
	if running {
		if body == "" {
			body = waitingText
		}
		elements = append(elements, map[string]any{
			"tag":        "markdown",
			"content":    body,
			"element_id": "content",
		})
		if key != "" {
			elements = append(elements, map[string]any{
				"tag":  "button",
				"type": "danger",
				"text": map[string]any{"tag": "plain_text", "content": "停止"},
				"value": map[string]any{
					"action": StopAction,
					"key":    key,
					"runId":  runID,
				},
				"behaviors": []any{
					map[string]any{
						"type": "callback",
						"value": map[string]any{
							"action": StopAction,
							"key":    key,
							"runId":  runID,
						},
					},
				},
			})
		}
	} else if status == StatusDone {
		if body == "" {
			body = " "
		}
		elements = append(elements, map[string]any{
			"tag":        "markdown",
			"content":    body,
			"element_id": "content",
		})
	} else {
		parts := make([]string, 0, 2)
		if note != "" {
			parts = append(parts, note)
		}
		if body != "" {
			parts = append(parts, body)
		}
		content := strings.Join(parts, "\n\n")
		if content == "" {
			content = " "
		}
		elements = append(elements, map[string]any{
			"tag":        "markdown",
			"content":    content,
			"element_id": "content",
		})
	}

	if printFrequencyMs < 20 {
		printFrequencyMs = 50
	}
	if printStep < 1 {
		printStep = 1
	}
	config := map[string]any{
		"wide_screen_mode": true,
		"update_multi":     true,
		"streaming_mode":   streaming && running,
	}
	if streaming && running {
		config["streaming_config"] = map[string]any{
			"print_frequency_ms": map[string]any{"default": printFrequencyMs},
			"print_step":         map[string]any{"default": printStep},
		}
	}

	return map[string]any{
		"schema": "2.0",
		"config": config,
		"header": map[string]any{
			"template": headerTemplate(status),
			"title": map[string]any{
				"tag":     "plain_text",
				"content": titleForStatus(status),
			},
		},
		"body": map[string]any{
			"elements": elements,
		},
	}
}

func normalizeNote(text string) string {
	compact := strings.Join(strings.Fields(text), " ")
	if len(compact) <= 96 {
		return compact
	}
	runes := []rune(compact)
	if len(runes) <= 96 {
		return compact
	}
	return string(runes[:95]) + "…"
}

func titleForStatus(status string) string {
	switch status {
	case StatusDone:
		return "回复"
	case StatusFailed:
		return "出错了"
	case StatusStopped:
		return "已停止"
	default:
		return "回复中"
	}
}

// AddImages inserts img elements after the content element of a built card.
// scale_type fit_horizontal renders each image at the card's width with the
// aspect ratio preserved and no cropping.
func AddImages(cardMap map[string]any, keys []string) {
	if cardMap == nil || len(keys) == 0 {
		return
	}
	body, _ := cardMap["body"].(map[string]any)
	elements, _ := body["elements"].([]any)
	if len(elements) == 0 {
		return
	}
	imgs := make([]any, 0, len(keys))
	for _, key := range keys {
		if key == "" {
			continue
		}
		imgs = append(imgs, map[string]any{
			"tag":        "img",
			"img_key":    key,
			"scale_type": "fit_horizontal",
			"preview":    true,
			"alt":        map[string]any{"tag": "plain_text", "content": "图片"},
		})
	}
	if len(imgs) == 0 {
		return
	}
	out := make([]any, 0, len(elements)+len(imgs))
	inserted := false
	for _, el := range elements {
		out = append(out, el)
		if m, ok := el.(map[string]any); ok && m["element_id"] == "content" && !inserted {
			out = append(out, imgs...)
			inserted = true
		}
	}
	if !inserted {
		out = append(out, imgs...)
	}
	body["elements"] = out
}

func headerTemplate(status string) string {
	switch status {
	case StatusDone:
		return "green"
	case StatusFailed:
		return "red"
	case StatusStopped:
		return "grey"
	default:
		return "blue"
	}
}

// BottomNote is the default short note shown for non-done finishes.
func BottomNote(status string, errText string) string {
	switch status {
	case StatusFailed:
		if errText != "" {
			return "处理失败：" + errText
		}
		return "处理失败"
	case StatusStopped:
		return "已停止"
	default:
		return ""
	}
}
