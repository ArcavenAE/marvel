// Command changed-tests repeats under -race the Go tests a change adds or
// edits, against the merge base with -base. Run it at the repository root.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/arcavenae/marvel/internal/changedtests"
)

func main() {
	base := flag.String("base", "", "the commit the change is compared against")
	flag.Parse()
	if err := run(*base); err != nil {
		fmt.Fprintln(os.Stderr, "changed-tests:", err)
		os.Exit(1)
	}
}

func run(base string) error {
	if base == "" {
		return fmt.Errorf("-base is required")
	}
	out, err := git("merge-base", base, "HEAD")
	if err != nil {
		return err
	}
	from := strings.TrimSpace(string(out))
	files, err := changed(from)
	if err != nil {
		return err
	}
	runs, skipped, err := changedtests.Plan(files)
	if err != nil {
		return err
	}
	for _, r := range runs {
		fmt.Println("changed-tests: picked", r.Dir, strings.Join(r.Tests, " "))
	}
	for _, s := range skipped {
		fmt.Printf("changed-tests: skipped (%s): %s\n", s.Reason, strings.TrimSpace(s.Path+" "+s.Test))
	}
	fmt.Println("changed-tests: not looked at: helpers, fixtures, package-level tables, TestMain, fuzz and example functions, and tests in renamed or moved files that did not change. A picked test may skip on this runner, for want of a tool for example, and the job still passes")
	if len(runs) == 0 {
		fmt.Println("changed-tests: no new or edited test function")
		return nil
	}
	failed := 0
	for _, r := range runs {
		fmt.Println("go", strings.Join(r.Args(), " "))
		cmd := exec.Command("go", r.Args()...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Printf("changed-tests: %s: %v\n", r.Dir, err)
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d package(s) failed", failed)
	}
	return nil
}

// changed reads both ends of every _test.go file the change adds, edits or
// renames. A testdata file is not a test of this module.
func changed(from string) ([]changedtests.File, error) {
	out, err := git("diff", "--name-status", "-z", "-M", "--diff-filter=AMR", from, "HEAD", "--", "*_test.go")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var files []changedtests.File
	for i := 0; i+1 < len(fields); i += 2 {
		status, old := fields[i], fields[i+1]
		path := old
		if strings.HasPrefix(status, "R") {
			i++
			path = fields[i+1]
		}
		if strings.Contains("/"+path, "/testdata/") {
			continue
		}
		f := changedtests.File{Path: path}
		if f.Head, err = git("show", "HEAD:"+path); err != nil {
			return nil, err
		}
		if status != "A" {
			if f.Base, err = git("show", from+":"+old); err != nil {
				return nil, err
			}
		}
		files = append(files, f)
	}
	return files, nil
}

func git(args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
