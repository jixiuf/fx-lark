package card

import (
	"strings"
	"testing"
)

func TestRenderMarkdownCollapsesBlankLineRuns(t *testing.T) {
	got := RenderMarkdown("第一段。\n\n\n\n\n第二段。")
	if got != "第一段。\n\n第二段。" {
		t.Fatalf("RenderMarkdown = %q", got)
	}
}

func TestRenderMarkdownTrimsOuterBlankLines(t *testing.T) {
	got := RenderMarkdown("\n\n 正文 \n\n")
	if got != "正文" {
		t.Fatalf("RenderMarkdown = %q", got)
	}
}

func TestRenderMarkdownSplitsProgressSentenceBlob(t *testing.T) {
	// A run of streamed progress sentences with no line break at all — what
	// fx releases without the paragraph-break fix stream — must come out as
	// one paragraph per sentence.
	blob := "收到：升级 sonic 依赖并推送。" +
		strings.Repeat("先核对当前版本与 CI 的 Go 版本约束。", 10) +
		"升级完成，两个提交已推送。"
	got := RenderMarkdown(blob)
	parts := strings.Split(got, "\n\n")
	if len(parts) < blobRescueMinSentences {
		t.Fatalf("blob not split into sentences: %q", got)
	}
	joined := strings.Join(parts, "")
	if joined != blob {
		t.Fatalf("sentences changed: got %q want %q", joined, blob)
	}
}

func TestRenderMarkdownKeepsIntendedProse(t *testing.T) {
	// Fewer than three sentences read as intended prose even when long: two
	// ~100-rune sentences stay one paragraph.
	long := strings.Repeat("这是一段足够长的普通陈述句，包含多个从句与修饰成分，用于验证整段不会被拆散，", 12) + "第一句到此为止。"
	long += strings.Repeat("第二句同样足够长，包含大量细节描述、命令名称 go test 以及路径 internal/card，用于把长度推过阈值，", 12) + "第二句到此为止。"
	if got := RenderMarkdown(long); got != long {
		t.Fatalf("prose paragraph rewritten: %q", got)
	}
	// A long paragraph that already holds a line break stays as it is.
	lines := strings.Repeat("第一行内容。\n", 60)
	if got := RenderMarkdown(lines); got != strings.TrimRight(lines, "\n") {
		t.Fatalf("multi-line paragraph rewritten: %q", got)
	}
}

func TestRenderMarkdownDoesNotSplitAsciiVersionDots(t *testing.T) {
	sentence := "依赖 sonic v1.16.0 升级完成，构建与测试全部通过并已推送分支。"
	blob := strings.Repeat(sentence, 8)
	got := RenderMarkdown(blob)
	if strings.Count(got, "\n\n") != 7 {
		t.Fatalf("unexpected split count: %q", got)
	}
	if strings.Contains(got, "\nv1.16.0") || strings.Contains(got, "v1.16\n") {
		t.Fatalf("version number split: %q", got)
	}
}

func TestRenderMarkdownKeepsClosingBracketsWithSentence(t *testing.T) {
	blob := strings.Repeat("探测各候选版本（indirect）？", 10) + "最后确认推送结果。"
	got := RenderMarkdown(blob)
	for _, p := range strings.Split(got, "\n\n") {
		if strings.Contains(p, "？\n") || strings.HasSuffix(p, "（") {
			t.Fatalf("bad split at %q", p)
		}
	}
}

func TestRenderMarkdownPreservesCodeFences(t *testing.T) {
	text := "运行结果。\n\n```go\n// keep 。 as is\n\nfmt.Println(\"v1.16.0\")\n```\n\n完成。"
	if got := RenderMarkdown(text); got != text {
		t.Fatalf("code fence rewritten: got %q want %q", got, text)
	}
}

func TestRenderMarkdownRescueNeverSplitsInsideInlineCode(t *testing.T) {
	blob := strings.Repeat("输出 `a。b。c。d。e。f` 与结果。", 8)
	got := RenderMarkdown(blob)
	// Every CJK mark outside the code span is a boundary, nothing inside it is.
	marks := 0
	inCode := false
	for _, r := range blob {
		if r == '`' {
			inCode = !inCode
			continue
		}
		if !inCode && isSentenceMark(r) {
			marks++
		}
	}
	if strings.Count(got, "\n\n") != marks-1 {
		t.Fatalf("split count = %d, want %d: %q", strings.Count(got, "\n\n"), marks-1, got)
	}
}
