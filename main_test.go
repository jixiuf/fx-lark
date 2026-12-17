package main

import (
	"bytes"
	"os"
	"path/filepath"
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
		{[]string{"help", "list-mcp"}, []string{"fx-lark list-mcp", "--lark-appid"}},
		{[]string{"serve", "--help"}, []string{"fx-lark serve", "--lark-appid"}},
		{[]string{"list-skills", "--help"}, []string{"fx-lark list-skills", "--lark-appid"}},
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

func TestInitCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	var out, errOut bytes.Buffer
	code := run([]string{"init", "--config", path}, &out, &errOut)
	if code != 0 {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("config not created: %v", err)
	}
	if !strings.Contains(out.String(), path) {
		t.Fatalf("output = %q", out.String())
	}
	// Existing config is not overwritten unless --force.
	out.Reset()
	errOut.Reset()
	code = run([]string{"init", "--config", path}, &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "already exists") {
		t.Fatalf("existing code=%d stderr=%q", code, errOut.String())
	}
	out.Reset()
	errOut.Reset()
	code = run([]string{"init", "--config", path, "--force"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("force code=%d stderr=%q", code, errOut.String())
	}
}

func TestUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"nope"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "未知命令") {
		t.Fatalf("code=%d stderr=%q", code, errOut.String())
	}
}
