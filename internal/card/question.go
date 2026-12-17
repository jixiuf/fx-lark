package card

import (
	"fmt"
	"strings"
)

const (
	ActionAnswer = "fx_lark_answer"
	ActionToggle = "fx_lark_toggle"
	ActionSubmit = "fx_lark_submit"
	ActionCancel = "fx_lark_cancel"

	QuestionOpen      = "open"
	QuestionAnswered  = "answered"
	QuestionCancelled = "cancelled"
)

type QuestionCardState struct {
	Header       string
	Question     string
	Options      []string
	Descriptions []string
	MultiSelect  bool
	Selected     map[int]bool
	Index        int // 0-based question index in a batch
	Total        int
	Status       string
	Answer       string
	Note         string
}

// BuildQuestionCard builds an interactive card for one question. Buttons carry
// callback values handled by the bridge's card.action.trigger handler.
func BuildQuestionCard(q QuestionCardState, qid string) map[string]any {
	if q.Status == "" {
		q.Status = QuestionOpen
	}
	parts := make([]string, 0, 4)
	if strings.TrimSpace(q.Header) != "" {
		parts = append(parts, "**"+strings.TrimSpace(q.Header)+"**")
	}
	parts = append(parts, q.Question)
	if q.Total > 1 {
		parts = append(parts, fmt.Sprintf("（第 %d/%d 题）", q.Index+1, q.Total))
	}

	switch q.Status {
	case QuestionAnswered:
		parts = append(parts, "**回答：** "+q.Answer)
	case QuestionCancelled:
		if q.Note != "" {
			parts = append(parts, "**已取消**", q.Note)
		} else {
			parts = append(parts, "**已取消**")
		}
	default:
		if len(q.Options) > 0 {
			if q.MultiSelect {
				parts = append(parts, "可多选：点击选项切换选中状态（✅ 为已选），选好后点击“提交”。也可以直接回复文字。")
			} else {
				parts = append(parts, "点击选项即可提交。也可以直接回复文字作为答案。")
			}
		} else {
			parts = append(parts, "请直接回复消息回答此问题。")
		}
	}

	elements := []any{
		map[string]any{
			"tag":     "markdown",
			"content": strings.Join(parts, "\n\n"),
		},
	}

	if q.Status == QuestionOpen {
		if len(q.Options) > 0 {
			for i, opt := range q.Options {
				text := opt
				action := ActionAnswer
				buttonType := "default"
				if q.MultiSelect {
					action = ActionToggle
					if q.Selected != nil && q.Selected[i] {
						text = "✅ " + opt
						buttonType = "primary"
					} else {
						text = "⬜ " + opt
					}
				}
				value := map[string]any{
					"action": action,
					"qid":    qid,
					"qi":     q.Index,
					"oi":     i,
				}
				button := questionButton(text, buttonType, value)
				desc := ""
				if i < len(q.Descriptions) {
					desc = strings.TrimSpace(q.Descriptions[i])
				}
				if desc == "" {
					elements = append(elements, button)
					continue
				}
				elements = append(elements, optionRow(button, desc))
			}
			if q.MultiSelect {
				elements = append(elements, questionButton("提交", "primary", map[string]any{
					"action": ActionSubmit,
					"qid":    qid,
					"qi":     q.Index,
				}))
			}
		}
		elements = append(elements, questionButton("取消", "default", map[string]any{
			"action": ActionCancel,
			"qid":    qid,
		}))
	}

	return map[string]any{
		"schema": "2.0",
		"config": map[string]any{
			"wide_screen_mode": true,
			"update_multi":     true,
		},
		"header": map[string]any{
			"template": questionHeaderTemplate(q.Status),
			"title": map[string]any{
				"tag":     "plain_text",
				"content": questionTitle(q.Status),
			},
		},
		"body": map[string]any{
			"elements": elements,
		},
	}
}

// optionRow places the clickable option button and its (possibly multi-line)
// description on the same row, with the description wrapping in Markdown.
func optionRow(button map[string]any, description string) map[string]any {
	return map[string]any{
		"tag":                "column_set",
		"flex_mode":          "none",
		"horizontal_spacing": "8px",
		"columns": []any{
			map[string]any{
				"tag":            "column",
				"width":          "auto",
				"vertical_align": "center",
				"elements":       []any{button},
			},
			map[string]any{
				"tag":            "column",
				"width":          "weighted",
				"weight":         1,
				"vertical_align": "center",
				"elements": []any{
					map[string]any{
						"tag":     "markdown",
						"content": description,
					},
				},
			},
		},
	}
}

func questionButton(text, buttonType string, value map[string]any) map[string]any {
	return map[string]any{
		"tag":   "button",
		"type":  buttonType,
		"text":  map[string]any{"tag": "plain_text", "content": text},
		"value": value,
		"behaviors": []any{
			map[string]any{"type": "callback", "value": value},
		},
	}
}

func questionTitle(status string) string {
	switch status {
	case QuestionAnswered:
		return "已回答"
	case QuestionCancelled:
		return "已取消"
	default:
		return "需要你的选择"
	}
}

func questionHeaderTemplate(status string) string {
	switch status {
	case QuestionAnswered:
		return "green"
	case QuestionCancelled:
		return "grey"
	default:
		return "blue"
	}
}
