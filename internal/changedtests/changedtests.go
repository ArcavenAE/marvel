// Package changedtests picks the Go tests a change adds or edits, so CI can
// repeat only those under -race. A helper-only edit selects nothing: the
// selection is by the text of each Test function.
package changedtests

// Count is how many times CI repeats a selected test.
const Count = 20

// File is one _test.go file at both ends of a change. Base is nil for a file
// the change adds, and Head is nil for one it removes.
type File struct {
	Path       string
	Base, Head []byte
}

// Run is one go test invocation: a package directory and its selected tests.
type Run struct {
	Dir   string
	Tests []string
}

// Select returns the names of the tests in head that base lacks or words
// differently. Comment and layout edits do not count.
func Select(base, head []byte) ([]string, error) { return nil, nil }

// Plan groups the selected tests of every file by package directory.
func Plan(files []File) ([]Run, error) { return nil, nil }

// Args are the go command's arguments for the run.
func (r Run) Args() []string { return nil }
