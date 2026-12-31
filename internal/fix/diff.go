package fix

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

type lineChange struct {
	first, end int // zero-based half-open old line range
	new        []string
}

func splitLines(text string) []string {
	lines := strings.SplitAfter(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func lineChanges(src []byte, edits []change) ([]string, []lineChange) {
	lines := splitLines(string(src))
	p := positions(src)
	var result []lineChange
	for len(edits) != 0 {
		first, _ := p.position(edits[0].Start)
		end, _ := p.position(edits[0].End)
		first, end = first-1, min(end, len(lines))
		last := 1
		for last < len(edits) {
			line, _ := p.position(edits[last].Start)
			if line > end {
				break
			}
			end, _ = p.position(edits[last].End)
			end = min(end, len(lines))
			last++
		}
		a, b := p.starts[first], len(src)
		if end < len(p.starts) {
			b = p.starts[end]
		}
		patch := slices.Clone(edits[:last])
		for i := range patch {
			patch[i].Start -= a
			patch[i].End -= a
		}
		replacement := splitLines(string(apply(src[a:b], patch)))
		for len(replacement) != 0 && first < end && replacement[0] == lines[first] {
			first++
			replacement = replacement[1:]
		}
		for len(replacement) != 0 && first < end && replacement[len(replacement)-1] == lines[end-1] {
			end--
			replacement = replacement[:len(replacement)-1]
		}
		if first != end || len(replacement) != 0 {
			result = append(result, lineChange{first, end, replacement})
		}
		edits = edits[last:]
	}
	return lines, result
}

// Diff writes source text verbatim, including CRLF and missing final newlines.
func (r Result) Diff(w io.Writer, display func(string) string) error {
	const contextLines = 3
	for _, name := range slices.Sorted(maps.Keys(r.changes)) {
		lines, edits := lineChanges(r.original[name], r.changes[name])
		if len(edits) == 0 {
			continue
		}
		var out strings.Builder
		label := display(name)
		if strings.ContainsRune(label, ' ') {
			label += "\t"
		}
		fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", label, label)
		write := func(prefix byte, lines []string) {
			for _, line := range lines {
				out.WriteByte(prefix)
				out.WriteString(line)
				if !strings.HasSuffix(line, "\n") {
					out.WriteString("\n\\ No newline at end of file\n")
				}
			}
		}
		delta := 0
		for len(edits) != 0 {
			first, end := max(0, edits[0].first-contextLines), min(len(lines), edits[0].end+contextLines)
			last, gain := 0, 0
			for last < len(edits) && edits[last].first-contextLines <= end {
				e := edits[last]
				end = min(len(lines), e.end+contextLines)
				gain += len(e.new) - (e.end - e.first)
				last++
			}
			oldCount, newCount := end-first, end-first+gain
			oldStart, newStart := first, first+delta
			if oldCount != 0 {
				oldStart++
			}
			if newCount != 0 {
				newStart++
			}
			fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
			pos := first
			for _, e := range edits[:last] {
				write(' ', lines[pos:e.first])
				write('-', lines[e.first:e.end])
				write('+', e.new)
				pos = e.end
			}
			write(' ', lines[pos:end])
			edits, delta = edits[last:], delta+gain
		}
		if _, err := io.WriteString(w, out.String()); err != nil {
			return err
		}
	}
	return nil
}
