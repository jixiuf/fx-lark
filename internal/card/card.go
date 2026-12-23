// Package card builds Feishu interactive card JSON in the schema 2.0 shape
// used by both CardKit streaming cards and regular interactive replies.
package card

import (
	"fmt"
	"strings"
)

const (
	StatusRunning = "running"
	StatusDone    = "done"
	StatusFailed  = "failed"
	StatusStopped = "stopped"
)

const StopAction = "fx_lark_stop"
const waitingText = "正在回复…"

// Block is a fixed segment pinned inside the streamed card: a receipt note
// and/or images that must stay at their insertion position while later
// streamed text keeps appending below them. Note renders with Size
// (heading-0 … notation; empty means the default body size), Body renders
// right below it at the default body size.
type Block struct {
	Note   string
	Body   string
	Images []string
	Size   string
}

// BuildCard returns a schema 2.0 card. When streaming is true and status is
// running the card is marked streaming_mode so CardKit prints content as it
// is pushed.
func BuildCard(status, body, note, key, runID string, streaming bool, printFrequencyMs, printStep int) map[string]any {
	return BuildRunCard(status, note, []string{body}, nil, key, runID, streaming, printFrequencyMs, printStep)
}

// elementID names the streaming content elements: the first run streams into
// "content", later runs (below inserted blocks) stream into "content_2" and so
// on. Each id stays within CardKit's 20-char letters/digits/underscores rule.
func ElementID(run int) string {
	if run == 0 {
		return "content"
	}
	return fmt.Sprintf("content_%d", run+1)
}

// blockElements renders one block: note (sized via text_size) and body in a
// light-grey column so user-provided text reads distinctly against the agent's
// plain white background, followed by the images as top-level elements —
// CardKit rejects 通栏 img modes inside columns ("img mode is not supported"),
// and the compact top-level img keeps the footprint small. scale_type
// fit_horizontal + compact_width shows each image at max 278px width with the
// aspect ratio preserved and no cropping.
func blockElements(b Block) []any {
	var out []any
	var inner []any
	if note := strings.TrimSpace(b.Note); note != "" {
		el := map[string]any{"tag": "markdown", "content": note}
		if b.Size != "" {
			el["text_size"] = b.Size
		}
		inner = append(inner, el)
	}
	if body := strings.TrimSpace(b.Body); body != "" {
		inner = append(inner, mdElement("", body))
	}
	if len(inner) > 0 {
		out = append(out, map[string]any{
			"tag":       "column_set",
			"flex_mode": "none",
			"columns": []any{map[string]any{
				"tag":              "column",
				"width":            "weighted",
				"weight":           1,
				"background_style": "grey",
				"padding":          "8px",
				"vertical_spacing": "4px",
				"elements":         inner,
			}},
		})
	}
	for _, key := range b.Images {
		if key == "" {
			continue
		}
		out = append(out, map[string]any{
			"tag":           "img",
			"img_key":       key,
			"scale_type":    "fit_horizontal",
			"compact_width": true,
			"preview":       true,
			"alt":           map[string]any{"tag": "plain_text", "content": "图片"},
		})
	}
	return out
}

func mdElement(id, content string) map[string]any {
	el := map[string]any{"tag": "markdown", "content": content}
	if id != "" {
		el["element_id"] = id
	}
	return el
}

func stopButton(key, runID string) map[string]any {
	return map[string]any{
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
	}
}

// BuildRunCard builds a schema 2.0 card from streamed text runs separated by
// fixed blocks: runs[i] renders into element ElementID(i) and blocks[i] sits
// between runs[i] and runs[i+1]. A single run without blocks reproduces the
// historical BuildCard layout. Failed and stopped cards collapse back to one
// element (note first, blocks dropped): the error text is the message.
func BuildRunCard(status, note string, runs []string, blocks []Block, key, runID string, streaming bool, printFrequencyMs, printStep int) map[string]any {
	running := status == StatusRunning
	if len(runs) == 0 {
		runs = []string{""}
	}

	var elements []any
	switch {
	case running:
		for i, run := range runs {
			content := strings.TrimSpace(run)
			if i == 0 && content == "" {
				if len(blocks) == 0 {
					content = waitingText
				} else {
					content = " "
				}
			}
			elements = append(elements, mdElement(ElementID(i), content))
			if i < len(blocks) {
				elements = append(elements, blockElements(blocks[i])...)
			}
		}
		if key != "" {
			elements = append(elements, stopButton(key, runID))
		}
	case status == StatusDone:
		for i, run := range runs {
			content := strings.TrimSpace(run)
			if content == "" {
				content = " "
			}
			elements = append(elements, mdElement(ElementID(i), content))
			if i < len(blocks) {
				elements = append(elements, blockElements(blocks[i])...)
			}
		}
		if note != "" {
			elements = append(elements, mdElement("", note))
		}
	default:
		var parts []string
		if note != "" {
			parts = append(parts, normalizeNote(note))
		}
		if flat := strings.TrimSpace(strings.Join(runs, "\n\n")); flat != "" {
			parts = append(parts, flat)
		}
		content := strings.Join(parts, "\n\n")
		if content == "" {
			content = " "
		}
		elements = append(elements, mdElement("content", content))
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
