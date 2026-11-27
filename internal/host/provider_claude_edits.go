package host

import (
	"fmt"
	"math"
	"strings"
)

type claudeEditStrings struct {
	OldString string `json:"old_string"`
	NewString string `json:"new_string"`
}

type claudeEditHunk struct {
	OldStart int      `json:"oldStart"`
	OldLines int      `json:"oldLines"`
	NewStart int      `json:"newStart"`
	NewLines int      `json:"newLines"`
	Lines    []string `json:"lines"`
}

type claudeEditResult struct {
	StructuredPatch []claudeEditHunk `json:"structuredPatch"`
}

func claudeFileEditTool(name string) bool {
	switch name {
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return true
	default:
		return false
	}
}

func claudeEditSnippetDiff(edits []claudeEditStrings) string {
	var diff strings.Builder
	write := func(prefix, text string) {
		if text == "" {
			return
		}
		text = strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
		for _, line := range strings.Split(text, "\n") {
			diff.WriteString("\n" + prefix + line)
		}
	}
	for _, edit := range edits {
		if edit.OldString == edit.NewString {
			continue
		}
		if diff.Len() == 0 {
			diff.WriteString("--- before\n+++ after")
		} else {
			diff.WriteString("\n⋯")
		}
		write("- ", edit.OldString)
		write("+ ", edit.NewString)
	}
	return diff.String()
}

func claudeStructuredEditDiff(path string, hunks []claudeEditHunk) string {
	if len(hunks) == 0 {
		return ""
	}
	if path == "" || strings.ContainsAny(path, "\r\n\t") {
		return ""
	}
	var diff strings.Builder
	fmt.Fprintf(&diff, "--- %s\n+++ %s", path, path)
	for _, hunk := range hunks {
		if !claudeEditDiffRange(hunk.OldStart, hunk.OldLines) || !claudeEditDiffRange(hunk.NewStart, hunk.NewLines) {
			return ""
		}
		fmt.Fprintf(&diff, "\n@@ -%d,%d +%d,%d @@", hunk.OldStart, hunk.OldLines, hunk.NewStart, hunk.NewLines)
		oldLines, newLines := 0, 0
		for _, line := range hunk.Lines {
			line = strings.TrimSuffix(line, "\r")
			if line == "" || strings.ContainsAny(line, "\r\n") {
				return ""
			}
			switch line[0] {
			case ' ':
				oldLines++
				newLines++
			case '-':
				oldLines++
			case '+':
				newLines++
			case '\\':
				if line != `\ No newline at end of file` {
					return ""
				}
			default:
				return ""
			}
			diff.WriteString("\n" + line)
		}
		if oldLines != hunk.OldLines || newLines != hunk.NewLines {
			return ""
		}
	}
	return diff.String()
}

func claudeEditDiffRange(start, count int) bool {
	return start >= 0 && count >= 0 && start <= math.MaxInt32-count && (start > 0 || count == 0)
}
