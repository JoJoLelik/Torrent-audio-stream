// Command licenses writes the licenses of everything linked into tas: the Go
// standard library and each module a build for the given platforms imports.
// A module with no license file fails it, so a release never ships one
// unaccounted for.
//
//	go run ./tools/licenses -o THIRD_PARTY_LICENSES.txt windows linux
package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type module struct{ path, version, dir string }

var licenseRe = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice)([.-].*)?$`)

func main() {
	out := flag.String("o", "THIRD_PARTY_LICENSES.txt", "the file to write")
	pkg := flag.String("pkg", "./cmd/tas", "the program")
	flag.Parse()
	goos := flag.Args()
	if len(goos) == 0 {
		goos = []string{""}
	}

	mods := map[string]module{}
	for _, g := range goos {
		if err := deps(*pkg, g, mods); err != nil {
			fail(err)
		}
	}
	keys := make([]string, 0, len(mods))
	for k := range mods {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var b bytes.Buffer
	b.WriteString("Third-party software in tas, with its licenses.\n")
	b.WriteString("Modules under the Mozilla Public License 2.0 are used unmodified;\n")
	b.WriteString("their source is at the address given with each.\n")

	goroot, err := exec.CommandContext(context.Background(), "go", "env", "GOROOT").Output()
	if err != nil {
		fail(err)
	}
	ver, _ := exec.CommandContext(context.Background(), "go", "env", "GOVERSION").Output()
	if err := section(&b, module{"Go standard library", strings.TrimSpace(string(ver)), strings.TrimSpace(string(goroot))}); err != nil {
		fail(err)
	}
	var missing []string
	for _, k := range keys {
		if err := section(&b, mods[k]); err != nil {
			missing = append(missing, err.Error())
		}
	}
	if len(missing) > 0 {
		fail(fmt.Errorf("no license:\n  %s", strings.Join(missing, "\n  ")))
	}
	if err := os.WriteFile(*out, b.Bytes(), 0o644); err != nil {
		fail(err)
	}
	fmt.Printf("%s: %d modules\n", *out, len(keys))
}

// deps adds the modules a build of pkg for goos imports, the main one aside.
func deps(pkg, goos string, mods map[string]module) error {
	cmd := exec.CommandContext(context.Background(), "go", "list", "-deps", "-f",
		`{{with .Module}}{{if not .Main}}{{with .Replace}}{{.Path}} {{.Version}} {{.Dir}}{{else}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}{{end}}`, pkg)
	cmd.Env = os.Environ()
	if goos != "" {
		cmd.Env = append(cmd.Env, "GOOS="+goos, "CGO_ENABLED=0")
	}
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go list %s: %w", goos, err)
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		f := strings.SplitN(sc.Text(), " ", 3)
		if len(f) == 3 {
			mods[f[0]] = module{f[0], f[1], f[2]}
		}
	}
	return sc.Err()
}

func section(b *bytes.Buffer, m module) error {
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		return fmt.Errorf("%s: %w", m.path, err)
	}
	var files []string
	for _, e := range ents {
		if !e.IsDir() && licenseRe.MatchString(e.Name()) {
			files = append(files, e.Name())
		}
	}
	if len(files) == 0 {
		return fmt.Errorf("%s %s", m.path, m.version)
	}
	fmt.Fprintf(b, "\n%s\n%s %s\n", strings.Repeat("=", 78), m.path, m.version)
	for _, f := range files {
		text, err := os.ReadFile(filepath.Join(m.dir, f))
		if err != nil {
			return err
		}
		text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
		if bytes.Contains(text, []byte("Mozilla Public License Version 2.0")) || bytes.Contains(text, []byte("Mozilla Public License, version 2.0")) {
			fmt.Fprintf(b, "Source: https://pkg.go.dev/%s@%s\n", m.path, m.version)
		}
		fmt.Fprintf(b, "--- %s\n\n%s\n", f, bytes.TrimRight(text, "\n"))
	}
	return nil
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "licenses:", err)
	os.Exit(1)
}
