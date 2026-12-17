// Package ask defines the arguments and answer format of the Feishu
// interactive ask_user tool.
package ask

import (
	"encoding/json"
	"fmt"
	"strings"
)

const MaxQuestions = 20
const CancelSentinel = "(user cancelled the question)"

type Option struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type Question struct {
	Question    string   `json:"question"`
	Header      string   `json:"header,omitempty"`
	Options     []Option `json:"options,omitempty"`
	MultiSelect bool     `json:"multiSelect,omitempty"`
}

type Args struct {
	Questions []Question `json:"questions"`
}

func ParseArgs(raw json.RawMessage) (*Args, error) {
	var args Args
	if len(raw) == 0 {
		return nil, fmt.Errorf("missing questions")
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if len(args.Questions) == 0 || len(args.Questions) > MaxQuestions {
		return nil, fmt.Errorf("provide 1 to %d questions", MaxQuestions)
	}
	for i := range args.Questions {
		q := &args.Questions[i]
		q.Question = strings.TrimSpace(q.Question)
		if q.Question == "" {
			return nil, fmt.Errorf("question %d is empty", i+1)
		}
		if len(q.Options) > 20 {
			return nil, fmt.Errorf("question %d has too many options (max 20)", i+1)
		}
		for j := range q.Options {
			opt := &q.Options[j]
			opt.Label = strings.TrimSpace(opt.Label)
			if opt.Label == "" {
				return nil, fmt.Errorf("question %d option %d has an empty label", i+1, j+1)
			}
		}
	}
	return &args, nil
}

func (q Question) OptionLabels() []string {
	labels := make([]string, len(q.Options))
	for i, opt := range q.Options {
		labels[i] = opt.Label
	}
	return labels
}

// EncodeAnswers produces the JSON array fx's ask_user_question returns.
func EncodeAnswers(questions []Question, answers []string) string {
	type item struct {
		Question string `json:"question"`
		Answer   string `json:"answer"`
	}
	items := make([]item, 0, len(questions))
	for i, q := range questions {
		answer := ""
		if i < len(answers) {
			answer = answers[i]
		}
		items = append(items, item{Question: q.Question, Answer: answer})
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}
