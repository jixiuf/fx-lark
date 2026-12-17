package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestHelpAndVersion(t *testing.T) {
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"--help"}, []string{"Commands:", "serve", "list-mcp", "list-skills", "过滤语法", "--lark-appid"}},
		{[]string{}, []string{"Commands:", "serve"}},
		{[]string{"help"}, []string{"Commands:", "list-mcp"}},
		{[]string{"help", "list-mcp"}, []string{"fx-lark list-mcp", "--mcp"}},
		{[]string{"serve", "--help"}, []string{"fx-lark serve", "--skills"}},
		{[]string{"list-skills", "--help"}, []string{"fx-lark list-skills", "--skills"}},
		{[]string{"version"}, []string{"fx-lark " + version}},
	}
	for _, tc := range cases {
		var out, errOut bytes.Buffer
		code := run(tc.args, &out, &errOut)
		if code != 0 {
			t.Fatalf("%v: code=%d stderr=%q", tc.args, code, errOut.String())
		}
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("%v: output missing %q:\n%s", tc.args, want, out.String())
			}
		}
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"nope"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "未知命令") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
}
