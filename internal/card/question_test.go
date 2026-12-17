package card

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestQuestionCardSingleSelectHasAnswerButtons(t *testing.T) {
	c := BuildQuestionCard(QuestionCardState{
		Header:       "部署",
		Question:     "选择方案？",
		Options:      []string{"蓝绿", "滚动"},
		Descriptions: []string{"先切新环境", "逐步替换"},
		Index:        0,
		Total:        1,
		Status:       QuestionOpen,
	}, "q1")
	raw, _ := json.Marshal(c)
	s := string(raw)
	if !strings.Contains(s, `"action":"fx_lark_answer"`) {
		t.Fatalf("missing answer action: %s", s)
	}
	if !strings.Contains(s, `"content":"蓝绿"`) || !strings.Contains(s, `"content":"滚动"`) {
		t.Fatalf("missing option button labels: %s", s)
	}
	if !strings.Contains(s, `"content":"先切新环境"`) || !strings.Contains(s, `"content":"逐步替换"`) {
		t.Fatalf("missing option descriptions: %s", s)
	}
	if !strings.Contains(s, `"tag":"column_set"`) {
		t.Fatalf("options with descriptions should use a button+description row: %s", s)
	}
	if strings.Contains(s, "1. 蓝绿") {
		t.Fatalf("options must not also be listed as separate markdown rows: %s", s)
	}
	if strings.Contains(s, `"action":"fx_lark_toggle"`) {
		t.Fatalf("single-select card should not toggle: %s", s)
	}
}

func TestQuestionCardMultiSelectWithDescriptionUsesRow(t *testing.T) {
	c := BuildQuestionCard(QuestionCardState{
		Question:     "选多项？",
		Options:      []string{"A", "B"},
		Descriptions: []string{"第一行\n第二行", ""},
		MultiSelect:  true,
		Selected:     map[int]bool{0: true},
		Status:       QuestionOpen,
	}, "qm")
	raw, _ := json.Marshal(c)
	s := string(raw)
	if !strings.Contains(s, `"content":"✅ A"`) {
		t.Fatalf("missing selected label: %s", s)
	}
	if !strings.Contains(s, `"content":"第一行\n第二行"`) {
		t.Fatalf("multi-line description should stay in markdown: %s", s)
	}
	if !strings.Contains(s, `"tag":"column_set"`) {
		t.Fatalf("expected column_set row: %s", s)
	}
}

func TestQuestionCardMultiSelectHasToggleAndSubmit(t *testing.T) {
	c := BuildQuestionCard(QuestionCardState{
		Question:    "选择多项？",
		Options:     []string{"A", "B"},
		MultiSelect: true,
		Selected:    map[int]bool{1: true},
		Status:      QuestionOpen,
	}, "q2")
	raw, _ := json.Marshal(c)
	s := string(raw)
	if !strings.Contains(s, `"action":"fx_lark_toggle"`) || !strings.Contains(s, `"action":"fx_lark_submit"`) {
		t.Fatalf("multi-select actions missing: %s", s)
	}
	if !strings.Contains(s, `"content":"✅ B"`) || !strings.Contains(s, `"content":"⬜ A"`) {
		t.Fatalf("selected markers missing: %s", s)
	}
}

func TestQuestionCardAnsweredHasNoButtons(t *testing.T) {
	c := BuildQuestionCard(QuestionCardState{
		Question: "确认？",
		Options:  []string{"是", "否"},
		Status:   QuestionAnswered,
		Answer:   "是",
	}, "q3")
	raw, _ := json.Marshal(c)
	s := string(raw)
	if strings.Contains(s, `"tag":"button"`) {
		t.Fatalf("answered card should not have buttons: %s", s)
	}
	if !strings.Contains(s, "回答：") || !strings.Contains(s, "是") {
		t.Fatalf("answer missing: %s", s)
	}
}
