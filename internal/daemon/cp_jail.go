package daemon

import "os"

// cpRoot is a directory a cp jail may not be, hold or sit inside (C12).
type cpRoot struct {
	Class     string
	Path      string
	MustExist bool
}

// cpJailEnv holds the jail's seams to the host.
type cpJailEnv struct {
	Roots   func() []cpRoot
	UID     func() int
	OwnerOf func(fi os.FileInfo) int
	Hook    func(stage string)
}

type cpJail struct{}

func openCPJail(path string, listed []string, env cpJailEnv) (*cpJail, error) { return &cpJail{}, nil }

func (j *cpJail) Close() error { return nil }

func (j *cpJail) CheckParents(rel string) error { return nil }

func (j *cpJail) OpenRead(rel string) (*os.File, os.FileInfo, error) { return nil, nil, nil }

func (j *cpJail) StatTarget(rel string) (os.FileInfo, bool, error) { return nil, false, nil }

func (j *cpJail) Reserved() (*os.File, error) { return nil, nil }

func cpMarvelRoots(home, runDir, companyStore string, workdirs []string) []cpRoot { return nil }
