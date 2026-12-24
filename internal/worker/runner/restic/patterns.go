package restic

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	syncrv1 "github.com/Zeptiny/Syncr/gen/go/syncr/v1"
	"github.com/Zeptiny/Syncr/internal/worker/runner"
)

// Exclude and include patterns are passed in files in the job's scratch
// directory (--exclude-file, --include-file), never as arguments: a job may
// have a thousand of them, and Windows limits a command line to 32767
// characters. restic puts the patterns of --exclude-file after those of
// --exclude, and in either list the last match decides, so all patterns of
// a command are in one file, in the command's order.

// patternFiles writes the patterns of cmd to files in dir and returns the
// flags that name them.
func (e *engine) patternFiles(dir string, cmd command) ([]string, error) {
	var flags []string
	for _, f := range []struct {
		flag, name string
		patterns   []string
	}{
		{"--exclude-file=", "excludes.txt", cmd.excludes},
		{"--include-file=", "includes.txt", cmd.includes},
	} {
		if len(f.patterns) == 0 {
			continue
		}
		for _, p := range f.patterns {
			// The user's patterns have none (checkText), but one that keeps
			// restic out of the worker's own folders could, from a folder's
			// name. It would end the pattern early.
			if strings.ContainsAny(p, "\r\n") {
				return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_PATH_NOT_ALLOWED, "the pattern %q contains a line break", p)
			}
		}
		path := filepath.Join(dir, f.name)
		if err := os.WriteFile(path, patternFile(f.patterns, e.goos), 0o600); err != nil {
			return nil, runner.Errorf(syncrv1.JobErrorCode_JOB_ERROR_CODE_INTERNAL, "write restic's patterns: %w", err)
		}
		flags = append(flags, f.flag+path)
	}
	return flags, nil
}

// patternFile returns the content of a pattern file: one line per pattern,
// in which each means what it means as the value of --exclude or --include
// (patternLine). The first line is a comment, so that no pattern is where
// restic looks for a byte order mark.
func patternFile(patterns []string, goos string) []byte {
	var b strings.Builder
	b.WriteString("# Written by Syncr\n")
	for _, p := range patterns {
		b.WriteString(patternLine(p, goos))
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// patternLine writes a pattern as a line of a pattern file. restic 0.20.0
// (internal/filter/exclude.go, readPatternsFromFiles) trims each line, skips
// it when it is empty or starts with "#", and expands environment variables
// ($NAME, ${NAME}; "$$" is a dollar sign). So "$" is doubled, and white
// space at either end and a leading "#" become a character class ("[ ]").
// The pattern is not empty, valid (validPattern) and has no line break.
func patternLine(pattern, goos string) string {
	first, size := utf8.DecodeRuneInString(pattern)
	head, rest := "", pattern
	if first == '#' || unicode.IsSpace(first) {
		head, rest = class(first), pattern[size:]
	}
	tail := ""
	if last, size := utf8.DecodeLastRuneInString(rest); unicode.IsSpace(last) {
		rest, tail = rest[:len(rest)-size], class(last)
		// Except on Windows, where it separates names, a backslash can
		// escape the white space; in a class it would be a character.
		if escapes := len(rest) - len(strings.TrimRight(rest, `\`)); goos != "windows" && escapes%2 == 1 {
			rest = rest[:len(rest)-1]
		}
	}
	return head + strings.ReplaceAll(rest, "$", "$$") + tail
}

func class(r rune) string { return fmt.Sprintf("[%c]", r) }
