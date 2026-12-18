package duplicates

import (
	"strings"
)

const maxDiffLines = 200

func unifiedDiff(oldPath, newPath string, oldContent, newContent []byte, limit int) string {
	if limit <= 0 {
		limit = maxDiffLines
	}
	oldLines := splitLines(oldContent)
	newLines := splitLines(newContent)
	truncatedInput := false
	const maxInput = 2000
	if len(oldLines) > maxInput {
		oldLines = oldLines[:maxInput]
		truncatedInput = true
	}
	if len(newLines) > maxInput {
		newLines = newLines[:maxInput]
		truncatedInput = true
	}
	edits := diffEdits(oldLines, newLines)
	lines := formatUnified(oldPath, newPath, edits)
	if truncatedInput {
		lines = append(lines, "... diff input truncated")
	}
	lines = boundLines(lines, limit)
	return strings.Join(lines, "\n")
}

func boundLines(lines []string, limit int) []string {
	if len(lines) <= limit {
		return lines
	}
	if limit < 1 {
		return nil
	}
	kept := append([]string{}, lines[:limit-1]...)
	return append(kept, "... diff truncated to 200 lines")
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	return strings.Split(text, "\n")
}

type editKind int

const (
	editEqual editKind = iota
	editDelete
	editInsert
)

type edit struct {
	kind  editKind
	text  string
	oldNo int
	newNo int
}

func diffEdits(oldLines, newLines []string) []edit {
	n, m := len(oldLines), len(newLines)
	dp := make([][]int, n+1)
	for i := range dp {
		dp[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	edits := make([]edit, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		if oldLines[i] == newLines[j] {
			edits = append(edits, edit{kind: editEqual, text: oldLines[i]})
			i++
			j++
			continue
		}
		if dp[i+1][j] >= dp[i][j+1] {
			edits = append(edits, edit{kind: editDelete, text: oldLines[i]})
			i++
			continue
		}
		edits = append(edits, edit{kind: editInsert, text: newLines[j]})
		j++
	}
	for ; i < n; i++ {
		edits = append(edits, edit{kind: editDelete, text: oldLines[i]})
	}
	for ; j < m; j++ {
		edits = append(edits, edit{kind: editInsert, text: newLines[j]})
	}
	oldNo, newNo := 1, 1
	for i := range edits {
		if edits[i].kind != editInsert {
			edits[i].oldNo = oldNo
			oldNo++
		}
		if edits[i].kind != editDelete {
			edits[i].newNo = newNo
			newNo++
		}
	}
	return edits
}

func formatUnified(oldPath, newPath string, edits []edit) []string {
	const context = 3
	var changes []int
	for i, item := range edits {
		if item.kind != editEqual {
			changes = append(changes, i)
		}
	}
	lines := []string{"--- " + oldPath, "+++ " + newPath}
	if len(changes) == 0 {
		return lines
	}
	type span struct{ start, end int }
	var hunks []span
	for _, change := range changes {
		start := change - context
		if start < 0 {
			start = 0
		}
		end := change + context
		if end >= len(edits) {
			end = len(edits) - 1
		}
		if len(hunks) == 0 || start > hunks[len(hunks)-1].end+1 {
			hunks = append(hunks, span{start, end})
		} else if end > hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = end
		}
	}
	for _, hunk := range hunks {
		oldStart, oldCount := 0, 0
		newStart, newCount := 0, 0
		for _, item := range edits[hunk.start : hunk.end+1] {
			if item.kind != editInsert {
				if oldCount == 0 {
					oldStart = item.oldNo
				}
				oldCount++
			}
			if item.kind != editDelete {
				if newCount == 0 {
					newStart = item.newNo
				}
				newCount++
			}
		}
		lines = append(lines, formatHunkHeader(oldStart, oldCount, newStart, newCount))
		for _, item := range edits[hunk.start : hunk.end+1] {
			switch item.kind {
			case editDelete:
				lines = append(lines, "-"+item.text)
			case editInsert:
				lines = append(lines, "+"+item.text)
			default:
				lines = append(lines, " "+item.text)
			}
		}
	}
	return lines
}

func formatHunkHeader(oldStart, oldCount, newStart, newCount int) string {
	return "@@ -" + hunkRange(oldStart, oldCount) + " +" + hunkRange(newStart, newCount) + " @@"
}

func hunkRange(start, count int) string {
	if count == 1 {
		return itoa(start)
	}
	return itoa(start) + "," + itoa(count)
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var digits [20]byte
	i := len(digits)
	for value > 0 {
		i--
		digits[i] = byte('0' + value%10)
		value /= 10
	}
	if negative {
		i--
		digits[i] = '-'
	}
	return string(digits[i:])
}
