package card

import (
	"strings"
	"unicode/utf8"
)

// Feishu card markdown collapses a lone "\n" into a space and starts a new
// paragraph only at a blank line. Agent text reaches the card as one
// accumulated stream, and fx releases older than the paragraph-break fix
// frame each streamed progress sentence without any line break at all, so
// the raw text renders as one cramped block. RenderMarkdown normalizes text
// for the card's markdown element: blank-line runs collapse to a single
// blank line, and a paragraph that is very long while holding no line break
// at all (a run of streamed progress sentences) is split into one paragraph
// per sentence. Fenced code blocks pass through unchanged.
func RenderMarkdown(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.Trim(text, " \t\n")
	if text == "" {
		return ""
	}

	var out []string
	var prose strings.Builder
	// flush emits the pending segment; fence segments pass through verbatim.
	flush := func(fence bool) {
		if prose.Len() == 0 {
			return
		}
		segment := prose.String()
		prose.Reset()
		if fence {
			out = append(out, segment)
		} else {
			out = append(out, renderProse(segment))
		}
	}
	inFence := false
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "```") || (!inFence && isBlockFence(trimmed)) {
			if !inFence {
				// Opening fence: the prose before it ends here.
				flush(false)
				prose.WriteString(line)
				prose.WriteString("\n")
				inFence = true
			} else {
				// Closing fence: the fence segment ends with this line.
				prose.WriteString(line)
				prose.WriteString("\n")
				flush(true)
				inFence = false
			}
			continue
		}
		prose.WriteString(line)
		prose.WriteString("\n")
	}
	flush(inFence)

	// A fenced block must sit apart from the prose around it, so segments
	// join with a blank line; the fence's own trailing newline goes away.
	for i, segment := range out {
		out[i] = strings.TrimRight(segment, "\n")
	}
	rendered := strings.Join(out, "\n\n")
	if inFence {
		rendered += "\n"
	}
	return rendered
}

// renderProse collapses blank-line runs to one blank line and rescues long
// line-free paragraphs by splitting them into sentences.
func renderProse(text string) string {
	blocks := strings.Split(text, "\n")
	var paragraphs []string
	var current []string
	flush := func() {
		if len(current) == 0 {
			return
		}
		paragraphs = append(paragraphs, rescueBlob(strings.Join(current, "\n")))
		current = nil
	}
	for _, line := range blocks {
		if strings.TrimSpace(line) == "" {
			// One blank line already ends the block; further empty lines
			// within the run collapse away.
			if len(current) > 0 {
				flush()
			}
			continue
		}
		current = append(current, line)
	}
	flush()
	return strings.Join(paragraphs, "\n\n")
}

// isBlockFence reports whether a line opens a tilde code fence.
func isBlockFence(trimmed string) bool {
	return strings.HasPrefix(trimmed, "~~~")
}

// A paragraph this long with no line break is almost certainly a run of
// streamed progress sentences rather than intended prose.
const blobRescueMinRunes = 150

// Fewer sentences than this in an over-long paragraph reads as intended
// prose, so it stays untouched.
const blobRescueMinSentences = 3

// rescueBlob splits a long paragraph without any line break into one
// paragraph per sentence, so a run of streamed progress updates renders as
// readable steps instead of one cramped block. Short paragraphs, paragraphs
// that already hold line breaks, and ASCII sentences without CJK sentence
// marks stay untouched.
func rescueBlob(paragraph string) string {
	if utf8.RuneCountInString(paragraph) < blobRescueMinRunes {
		return paragraph
	}
	if strings.Contains(paragraph, "\n") {
		return paragraph
	}
	sentences := splitSentences(paragraph)
	if len(sentences) < blobRescueMinSentences {
		return paragraph
	}
	return strings.Join(sentences, "\n\n")
}

// splitSentences cuts after CJK sentence marks, keeping the mark and any
// directly following closing brackets or quotes with their sentence, and
// never cuts inside inline code spans. ASCII dots are not boundaries so
// versions such as v1.16.0 stay whole.
func splitSentences(text string) []string {
	runes := []rune(text)
	var out []string
	inCode := false
	start := 0
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '`' {
			inCode = !inCode
			continue
		}
		if inCode || !isSentenceMark(r) {
			continue
		}
		end := i + 1
		for end < len(runes) && isCloser(runes[end]) {
			end++
		}
		next := end
		for next < len(runes) && runes[next] == ' ' {
			next++
		}
		out = append(out, string(runes[start:end]))
		i = next - 1
		start = next
	}
	if start < len(runes) {
		if tail := strings.TrimSpace(string(runes[start:])); tail != "" {
			out = append(out, tail)
		}
	}
	return out
}

func isSentenceMark(r rune) bool {
	switch r {
	case '。', '！', '？', '；':
		return true
	}
	return false
}

func isCloser(r rune) bool {
	switch r {
	case '」', '』', '）', '】', '〉', '》', '”', '’', '"', '\'':
		return true
	}
	return false
}
