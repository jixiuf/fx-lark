package ask

import (
	"encoding/json"
	"testing"
)

func TestParseArgsValidation(t *testing.T) {
	args, err := ParseArgs(json.RawMessage(`{"questions":[{"question":"选哪个？","options":[{"label":"A"},{"label":"B"}],"multiSelect":true}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(args.Questions) != 1 || !args.Questions[0].MultiSelect || len(args.Questions[0].Options) != 2 {
		t.Fatalf("unexpected args: %+v", args)
	}
	if _, err := ParseArgs(json.RawMessage(`{"questions":[]}`)); err == nil {
		t.Fatal("expected error for empty questions")
	}
	if _, err := ParseArgs(json.RawMessage(`{"questions":[{"question":" "}]}`)); err == nil {
		t.Fatal("expected error for empty question text")
	}
	if _, err := ParseArgs(json.RawMessage(`{"questions":[{"question":"q","options":[{"label":""}]}]}`)); err == nil {
		t.Fatal("expected error for empty option label")
	}
}

func TestEncodeAnswers(t *testing.T) {
	questions := []Question{{Question: "Q1"}, {Question: "Q2"}}
	got := EncodeAnswers(questions, []string{"A、C", "文字"})
	want := `[{"question":"Q1","answer":"A、C"},{"question":"Q2","answer":"文字"}]`
	if got != want {
		t.Fatalf("EncodeAnswers = %s, want %s", got, want)
	}
}
