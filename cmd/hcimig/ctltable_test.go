package main

import (
	"bytes"
	"strings"
	"testing"
)

// Columns sized to the content; long names cut in the middle so every
// line keeps its columns within the width.
func TestWriteTable(t *testing.T) {
	long := "finance-application-server-primary-01_20261202-0846" // 51 characters
	rows := [][]string{{"MACHINE", "STATUS", "CAUSE"}, {long, "copying", ""}, {"db01", "failed", "failed:copy.disk"}}
	var b bytes.Buffer
	writeTable(&b, rows, 200)
	lines := strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	if !strings.HasPrefix(lines[1], long+" copying") || strings.Index(lines[2], "failed") != len(long)+1 {
		t.Fatalf("wide:\n%s", b.String())
	}
	b.Reset()
	writeTable(&b, rows, 50)
	lines = strings.Split(strings.TrimRight(b.String(), "\n"), "\n")
	for _, l := range lines {
		if n := len([]rune(l)); n > 50 {
			t.Fatalf("line of %d > 50: %q", n, l)
		}
	}
	col := strings.Index(lines[0], "STATUS")
	if !strings.Contains(lines[1], "…") || !strings.HasPrefix(lines[1], "finance") || !strings.Contains(lines[1], "0846") ||
		len([]rune(lines[1][:strings.Index(lines[1], " copying")])) != len([]rune(lines[0][:col]))-1 {
		t.Fatalf("narrow:\n%s", b.String())
	}
	if cutMiddle("abcdefghij", 5) != "ab…ij" {
		t.Fatal(cutMiddle("abcdefghij", 5))
	}
}
