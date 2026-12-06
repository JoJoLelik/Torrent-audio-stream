// Command wordcheck fails when a file of the repository, or a commit message,
// has a word from a list kept outside git (.wordcheck by default): names that
// are not to be published. Without the list it checks nothing.
//
// A line of the list is a word, matched case-insensitively anywhere, or
// "re:" and a regular expression; "#" starts a comment.
//
//	wordcheck            the files git tracks or would add
//	wordcheck -msg FILE  a commit message
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

type rule struct {
	text string
	word string
	re   *regexp.Regexp
}

func main() {
	list := flag.String("list", ".wordcheck", "the list of words")
	msg := flag.String("msg", "", "check this commit message instead of the files")
	flag.Parse()

	rules, err := load(*list)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		fail(err)
	}
	var files []string
	if *msg != "" {
		files = []string{*msg}
	} else if files, err = gitFiles(); err != nil {
		fail(err)
	}
	found := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted, not yet staged
		}
		if err != nil {
			fail(err)
		}
		for _, h := range check(b, rules) {
			fmt.Printf("%s:%d: %s\n", f, h.line, h.rule)
			found++
		}
	}
	if found > 0 {
		fmt.Fprintf(os.Stderr, "wordcheck: %d found\n", found)
		os.Exit(1)
	}
}

func load(path string) ([]rule, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rules []rule
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		r := rule{text: l}
		if p, ok := strings.CutPrefix(l, "re:"); ok {
			if r.re, err = regexp.Compile("(?i)" + p); err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
		} else {
			r.word = strings.ToLower(l)
		}
		rules = append(rules, r)
	}
	return rules, nil
}

// gitFiles are the files git tracks and those it would add: not ignored.
func gitFiles() ([]string, error) {
	out, err := exec.CommandContext(context.Background(), "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

type hit struct {
	line int
	rule string
}

// check finds the rules in a file, binary ones too: a name in a tag of a
// sample is as published as one in a comment.
func check(b []byte, rules []rule) []hit {
	low := string(bytes.ToLower(b))
	var hits []hit
	for _, r := range rules {
		var at []int
		if r.re != nil {
			for _, m := range r.re.FindAllStringIndex(string(b), -1) {
				at = append(at, m[0])
			}
		} else {
			for i := 0; ; {
				j := strings.Index(low[i:], r.word)
				if j < 0 {
					break
				}
				at = append(at, i+j)
				i += j + len(r.word)
			}
		}
		for _, a := range at {
			// bytes.ToLower keeps lengths for the letters that matter here
			// (Latin and Cyrillic), so an offset in low is one in b.
			hits = append(hits, hit{bytes.Count(b[:min(a, len(b))], []byte("\n")) + 1, r.text})
		}
	}
	return hits
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "wordcheck:", err)
	os.Exit(2)
}
