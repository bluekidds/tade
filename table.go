package main

import (
	"fmt"
	"io"
	"strings"
)

// truncW cuts s to at most w display cells, ending in "…" when something was dropped.
func truncW(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if displayWidth(s) <= w {
		return s
	}
	var b strings.Builder
	cells := 0
	for _, r := range s {
		rw := runeWidth(r)
		if cells+rw > w-1 {
			break
		}
		b.WriteRune(r)
		cells += rw
	}
	return b.String() + "…"
}

func padW(s string, w int) string {
	if d := w - displayWidth(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

// cleanTitle strips the status glyphs agent CLIs put in front of the pane title
// (Claude Code's ✳ and braille spinner frames) and flattens whitespace.
func cleanTitle(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimLeft(s, " ")
	for {
		t := strings.TrimLeftFunc(s, func(r rune) bool {
			return (r >= 0x2800 && r <= 0x28FF) || strings.ContainsRune("✳✶✻✽✢✷✸✹✺✦✧⁎∗*·•●○◐◑◒◓◴◵◶◷⏺⏵ \u00a0", r)
		})
		if t == s {
			break
		}
		s = t
	}
	return strings.TrimSpace(s)
}

// printTable prints rows with column widths computed from the content (display-width aware).
// maxw caps each column (0 = no cap); the last column is never padded or cut.
func printTable(w io.Writer, indent string, header []string, rows [][]string, maxw []int) {
	n := len(header)
	widths := make([]int, n)
	all := append([][]string{header}, rows...)
	for _, r := range all {
		for i := 0; i < n && i < len(r); i++ {
			if d := displayWidth(r[i]); d > widths[i] {
				widths[i] = d
			}
		}
	}
	for i := 0; i < n-1; i++ {
		if i < len(maxw) && maxw[i] > 0 && widths[i] > maxw[i] {
			widths[i] = maxw[i]
		}
	}
	for _, r := range all {
		var b strings.Builder
		b.WriteString(indent)
		for i := 0; i < n; i++ {
			c := ""
			if i < len(r) {
				c = r[i]
			}
			if i == n-1 {
				b.WriteString(c)
				break
			}
			b.WriteString(padW(truncW(c, widths[i]), widths[i]) + "  ")
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
}
