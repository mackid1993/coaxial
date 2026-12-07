//go:build native

// Word wrap for the command line. A terminal breaks a long line at its edge, in the middle of a word; the CLI
// writes through wrapWriter instead, which breaks lines between words at the terminal's width and indents the
// rest of a line under where its text began (under the text of a list item, under the second column of a table).
// Output that is not a terminal (a pipe, a file) is passed on as it is.
package main

import (
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

var (
	stdout io.Writer = &wrapWriter{w: os.Stdout, fd: int(os.Stdout.Fd())}
	stderr io.Writer = &wrapWriter{w: os.Stderr, fd: int(os.Stderr.Fd())}
)

type wrapWriter struct {
	w   io.Writer
	fd  int
	col int // where the cursor is on the current line (a prompt leaves it mid-line)
}

// atLineStart: input was read (the user pressed Enter): the next output starts a line.
func atLineStart() {
	for _, w := range []io.Writer{stdout, stderr} {
		if ww, ok := w.(*wrapWriter); ok {
			ww.col = 0
		}
	}
}

// termWidth: the terminal's width in columns, 0 when the output is not a terminal.
func termWidth(fd int) int {
	ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil || ws.Col == 0 {
		return 0
	}
	return int(ws.Col)
}

var ansi = regexp.MustCompile("\x1b\\[[0-9;]*m")

// visible: how many columns text takes (color codes take none; an emoji takes two).
func visible(s string) int {
	n := 0
	for _, r := range ansi.ReplaceAllString(s, "") {
		if r >= 0x1F300 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

var listMark = regexp.MustCompile(`^(\d+\.|-|•) `)

// hang: the column a wrapped line's continuation starts at: the line's own indent, past a list mark, or past the
// gap of two or more spaces that starts a second column.
func hang(line string) int {
	plain := ansi.ReplaceAllString(line, "")
	lead := len(plain) - len(strings.TrimLeft(plain, " "))
	rest := plain[lead:]
	if m := listMark.FindString(rest); m != "" {
		return lead + len(m)
	}
	if i := strings.Index(rest, "  "); i > 0 {
		j := i
		for j < len(rest) && rest[j] == ' ' {
			j++
		}
		if j < len(rest) {
			return lead + utf8.RuneCountInString(rest[:j])
		}
	}
	return lead
}

func (ww *wrapWriter) Write(p []byte) (int, error) {
	width := termWidth(ww.fd)
	if width < 20 {
		_, err := ww.w.Write(p)
		return len(p), err
	}
	width-- // (never the last column: some terminals then put the cursor on a line of its own)
	var out strings.Builder
	lines := strings.Split(string(p), "\n")
	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
			ww.col = 0
		}
		if ww.col+visible(line) <= width {
			out.WriteString(line)
			ww.col += visible(line)
			continue
		}
		indent := hang(line)
		if indent > width/2 {
			indent = 4
		}
		// The words, each with the spaces before it (a line's leading spaces stay with its first word).
		lead := len(line) - len(strings.TrimLeft(line, " "))
		words := strings.Split(line[lead:], " ")
		first, fresh := true, false // fresh: right after a break, where no space goes
		for _, word := range words {
			if word == "" { // (two or more spaces in a row: kept, except at a break)
				if !first && !fresh {
					out.WriteByte(' ')
					ww.col++
				}
				continue
			}
			piece := " " + word
			switch {
			case first:
				piece = line[:lead] + word
			case fresh:
				piece = word
			}
			if !first && !fresh && ww.col+visible(piece) > width && ww.col > indent {
				out.WriteString("\n" + strings.Repeat(" ", indent))
				ww.col = indent
				piece = word
			}
			out.WriteString(piece)
			ww.col += visible(piece)
			first, fresh = false, false
		}
	}
	_, err := io.WriteString(ww.w, out.String())
	return len(p), err
}
