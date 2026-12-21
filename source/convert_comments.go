package main

// Source-comment preservation for full conversion (Phase 4): clang's AST
// drops comments, but C headers (glue.h above all) carry ownership notes
// in comments that a human porting to Ahoy needs. We scan the source for
// comment blocks and re-emit the block preceding each declaration as
// `?` Ahoy comments. String/char-literal aware.

import (
	"strings"
)

type commentBlock struct {
	start, end int
	lines      []string
}

func scanComments(src []byte) []commentBlock {
	var blocks []commentBlock
	line := 1
	i := 0
	n := len(src)
	for i < n {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == '"':
			i++
			for i < n && src[i] != '"' && src[i] != '\n' {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			if i < n && src[i] == '"' {
				i++
			}
		case c == '\'':
			i++
			for i < n && src[i] != '\'' && src[i] != '\n' {
				if src[i] == '\\' {
					i++
				}
				i++
			}
			if i < n && src[i] == '\'' {
				i++
			}
		case c == '/' && i+1 < n && src[i+1] == '/':
			j := i + 2
			for j < n && src[j] != '\n' {
				j++
			}
			text := strings.TrimSpace(string(src[i+2 : j]))
			if text != "" {
				// Merge runs of adjacent // lines into one block.
				if len(blocks) > 0 && blocks[len(blocks)-1].end == line-1 {
					last := &blocks[len(blocks)-1]
					last.lines = append(last.lines, text)
					last.end = line
				} else {
					blocks = append(blocks, commentBlock{start: line, end: line, lines: []string{text}})
				}
			}
			i = j
		case c == '/' && i+1 < n && src[i+1] == '*':
			start := line
			j := i + 2
			var inner []string
			cur := strings.Builder{}
			for j+1 < n && !(src[j] == '*' && src[j+1] == '/') {
				if src[j] == '\n' {
					line++
					inner = append(inner, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cur.String()), "*")))
					cur.Reset()
					j++
					continue
				}
				cur.WriteByte(src[j])
				j++
			}
			inner = append(inner, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(cur.String()), "*")))
			j += 2
			if j > n {
				j = n
			}
			lines := []string{}
			for _, l := range inner {
				if l != "" {
					lines = append(lines, l)
				}
			}
			if len(lines) > 0 {
				blocks = append(blocks, commentBlock{start: start, end: line, lines: lines})
			}
			i = j
		default:
			i++
		}
	}
	return blocks
}

// leadingComments returns the nearest unused comment block ending just
// before node's declaration line, formatted as `?` lines.
func (c *fullConverter) leadingComments(n *clangNode) string {
	if n == nil || len(c.comments) == 0 {
		return ""
	}
	line := n.line()
	if n.Range != nil && n.Range.Begin != nil && n.Range.Begin.Line > 0 {
		line = n.Range.Begin.Line
	}
	best := -1
	for i, blk := range c.comments {
		if c.commentUsed[i] || blk.end >= line {
			continue
		}
		if line-blk.end > 4 {
			continue
		}
		if best < 0 || blk.end > c.comments[best].end {
			best = i
		}
	}
	if best < 0 {
		return ""
	}
	c.commentUsed[best] = true
	var b strings.Builder
	for _, l := range c.comments[best].lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		b.WriteString("? " + l + "\n")
	}
	return b.String()
}
