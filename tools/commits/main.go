// Command commits holds the commit convention (Conventional Commits 1.0) and
// the version it implies.
//
//	commits msg FILE      check a commit message
//	commits next          the version the commits since the last tag call for
//	commits check X.Y.Z   fail unless X.Y.Z is that version
//
// The bump: a breaking change (type! or a BREAKING CHANGE: footer) is major,
// minor before 1.0; feat is minor; anything else is patch.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

var (
	types     = "feat|fix|perf|refactor|test|docs|build|ci|chore|revert"
	subjectRe = regexp.MustCompile(`^(` + types + `)(\([a-z0-9][a-z0-9/._-]*\))?(!)?: [^A-Z\s].*[^.\s]$`)
	breakRe   = regexp.MustCompile(`(?m)^BREAKING[ -]CHANGE: `)
)

const maxSubject = 72

var errNoTag = errors.New("no tag to count from")

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "msg":
		if len(os.Args) != 3 {
			usage()
		}
		var b []byte
		if b, err = os.ReadFile(os.Args[2]); err == nil { //nolint:gosec // the message file git's hook names
			err = checkMsg(string(b))
		}
	case "next":
		var v string
		if v, err = next(); err == nil {
			fmt.Println(v)
		}
	case "check":
		if len(os.Args) != 3 {
			usage()
		}
		var v string
		v, err = next()
		switch {
		case errors.Is(err, errNoTag):
			err = nil // the first release: nothing to count from, any version goes
		case err == nil && v != os.Args[2]:
			err = fmt.Errorf("CHANGELOG.md says %s, the commits since the last tag call for %s", os.Args[2], v)
		}
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "commits:", err)
		os.Exit(1)
	}
}

// checkMsg checks the subject, the first line; git's comment lines aside.
func checkMsg(msg string) error {
	var lines []string
	for _, l := range strings.Split(msg, "\n") {
		if !strings.HasPrefix(l, "#") {
			lines = append(lines, strings.TrimRight(l, "\r"))
		}
	}
	if len(lines) == 0 || lines[0] == "" {
		return errors.New("empty message")
	}
	s := lines[0]
	if strings.HasPrefix(s, "Merge ") {
		return nil
	}
	if !subjectRe.MatchString(s) {
		return fmt.Errorf("%q: want \"type(scope): subject\", type one of %s, subject lower-case, no period", s, types)
	}
	if n := len([]rune(s)); n > maxSubject {
		return fmt.Errorf("%q: %d characters, at most %d", s, n, maxSubject)
	}
	if len(lines) > 1 && lines[1] != "" {
		return errors.New("a blank line goes between the subject and the body")
	}
	return nil
}

func git(args ...string) (string, error) {
	out, err := exec.CommandContext(context.Background(), "git", args...).Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

func next() (string, error) {
	tag, err := git("describe", "--tags", "--abbrev=0")
	if err != nil {
		return "", errNoTag
	}
	var v [3]int
	for i, p := range strings.SplitN(strings.TrimPrefix(tag, "v"), ".", 3) {
		if v[i], err = strconv.Atoi(p); err != nil {
			return "", fmt.Errorf("tag %s is not vX.Y.Z", tag)
		}
	}
	log, err := git("log", "--format=%s%x00%b%x01", tag+"..HEAD")
	if err != nil {
		return "", err
	}
	bump := 0 // 1 patch, 2 minor, 3 major
	for _, c := range strings.Split(log, "\x01") {
		subject, body, _ := strings.Cut(strings.TrimSpace(c), "\x00")
		if subject == "" || strings.HasPrefix(subject, "Merge ") {
			continue
		}
		m := subjectRe.FindStringSubmatch(subject)
		switch {
		case m == nil:
			return "", fmt.Errorf("%q since %s does not follow the convention", subject, tag)
		case m[3] == "!" || breakRe.MatchString(body):
			bump = max(bump, 3)
		case m[1] == "feat":
			bump = max(bump, 2)
		default:
			bump = max(bump, 1)
		}
	}
	if bump == 3 && v[0] == 0 {
		bump = 2
	}
	switch bump {
	case 0:
		return "", fmt.Errorf("no commits since %s", tag)
	case 1:
		v[2]++
	case 2:
		v[1], v[2] = v[1]+1, 0
	case 3:
		v[0], v[1], v[2] = v[0]+1, 0, 0
	}
	return fmt.Sprintf("%d.%d.%d", v[0], v[1], v[2]), nil
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: commits msg FILE | next | check X.Y.Z")
	os.Exit(2)
}
