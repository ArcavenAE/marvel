package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/arcavenae/marvel/internal/api"
	"github.com/arcavenae/marvel/internal/config"
	"github.com/arcavenae/marvel/internal/daemon"
	"github.com/arcavenae/marvel/internal/daemonrpc"
)

// cpTimeout bounds the whole exchange by default. The daemon waits up to 30s
// for its placement lock, and a request may carry megabytes over a slow link.
const cpTimeout = 2 * time.Minute

func cpCmd() *cobra.Command {
	var (
		workspace string
		replace   bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "cp <src> <cluster>:<dst> | cp <cluster>:<src> <dst>",
		Short: "Copy one file to or from a daemon's cp jail",
		Long: `Copy one regular file to or from the directory a daemon's owner has set
aside for cp. One side is a local path and the other is <cluster>:<path>,
with the path relative to that jail. A local path that holds a colon is
written with a slash before it, as in ./a:b.

Nothing is overwritten unless --replace is given, on either side. A pulled
file is created mode 0600.

A cluster reached over SSH needs a key you name, with --identity or the
cluster's identity in the config; the SSH agent and default keys are never
used. A bare TCP address is refused: use a unix socket, mrvl:// or ssh://.
A failure after the request was sent is reported as unknown: the daemon may
still have done the work.

cp is not for key material. Tokens, keys and credential files go through
` + "`marvel credential`" + `.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			if socketPath != "" || clusterName != "" || clusterFlagGiven {
				return errors.New("cp names its cluster in the argument (<cluster>:<path>); leave --cluster and --socket off")
			}
			srcCluster, src := splitCPArg(args[0])
			dstCluster, dst := splitCPArg(args[1])
			if workspace == "" {
				workspace = os.Getenv("MARVEL_WORKSPACE")
			}
			if workspace == "" {
				workspace = "default"
			}
			c := cpClient{workspace: workspace, replace: replace, timeout: timeout, out: cmd.ErrOrStderr()}
			switch {
			case srcCluster == "" && dstCluster != "":
				c.cluster = dstCluster
				return drawnErr(c.push(src, dst))
			case srcCluster != "" && dstCluster == "":
				c.cluster = srcCluster
				return drawnErr(c.pull(src, dst))
			}
			return errors.New("exactly one of the two paths must be <cluster>:<path>")
		},
	}
	// The default is read at run time, so the help text does not vary by seat.
	cmd.Flags().StringVar(&workspace, "workspace", "", "workspace whose jail to use (default $MARVEL_WORKSPACE, else default)")
	cmd.Flags().BoolVar(&replace, "replace", false, "replace an existing target file")
	cmd.Flags().DurationVar(&timeout, "timeout", cpTimeout, "bound on the whole exchange with the daemon")
	return cmd
}

// splitCPArg reads <cluster>:<path>. A colon after a slash belongs to a local
// path, and so does a leading colon.
func splitCPArg(arg string) (cluster, path string) {
	i := strings.IndexByte(arg, ':')
	if i <= 0 || strings.ContainsRune(arg[:i], '/') {
		return "", arg
	}
	return arg[:i], arg[i+1:]
}

type cpClient struct {
	cluster   string
	workspace string
	replace   bool
	timeout   time.Duration
	out       io.Writer
	// credential is set for a copy whose remote or local path, or the file a
	// pushed link resolves to, is a K1 name.
	// No line carries its digest, which would fingerprint a secret (U1), and
	// the daemon's answer is not needed to tell.
	credential bool
}

func credentialCopy(remote, local string) bool {
	return daemon.CPCredentialPath(remote) || daemon.CPCredentialPath(filepath.ToSlash(local))
}

// cpClientLine is the client's side of the daemon's audit line (U3).
type cpClientLine struct {
	Time      string `json:"time"`
	Cluster   string `json:"cluster"`
	Direction string `json:"direction"`
	Workspace string `json:"workspace"`
	Path      string `json:"path"`
	Actual    int64  `json:"actual"`
	SHA256    string `json:"sha256,omitempty"`
	Outcome   string `json:"outcome"`
	Rule      string `json:"rule,omitempty"`
}

func (c cpClient) line(direction, path, outcome string, size int64, sum string) {
	c.print(cpClientLine{Direction: direction, Path: path, Actual: size, SHA256: sum, Outcome: outcome})
}

func (c cpClient) print(l cpClientLine) {
	l.Time = time.Now().UTC().Format(time.RFC3339Nano)
	l.Cluster, l.Workspace = c.cluster, c.workspace
	if c.credential {
		l.SHA256 = ""
	}
	b, err := json.Marshal(l)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintln(c.out, drawn(string(b)))
}

// call sends one file request and decodes the result into out.
func (c cpClient) call(method string, params, out any) error {
	cfg, err := config.Load()
	if err != nil && !errors.Is(err, config.ErrInvalidClusterName) {
		return fmt.Errorf("cluster %q: the client config is unreadable: %w", c.cluster, err)
	}
	target, err := resolveCluster(cfg, c.cluster)
	if err != nil {
		return err
	}
	if identityPath != "" {
		target.Opts.Identity = identityPath
	}
	target.Opts.Timeout = c.timeout
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	resp, err := daemonrpc.SendRequestWith(target.Addr, daemonrpc.Request{Method: method, Params: raw}, target.Opts)
	if err != nil {
		if requestSent(err) {
			return &cpUnknown{err}
		}
		return err
	}
	noteDaemonHome(c.out, target.Addr, resp.DaemonHome, config.ClientHome())
	noteBuildMismatch(c.out, method, resp.DaemonBuild)
	if resp.Error != "" {
		return &cpDaemonError{drawn(resp.Error)}
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return &cpUnknown{fmt.Errorf("read the daemon's result: %w", err)}
	}
	return nil
}

// requestSent reports whether a failed exchange got as far as sending, so that
// the daemon may have acted on the request.
func requestSent(err error) bool {
	var (
		late  *daemonrpc.TimeoutError
		write *daemonrpc.SendError
		reply *daemonrpc.BadReplyError
	)
	return errors.As(err, &write) || errors.As(err, &reply) ||
		(errors.As(err, &late) && late.Phase == "reply")
}

// cpUnknown is a failure after the request may have reached the daemon.
type cpUnknown struct{ err error }

func (e *cpUnknown) Error() string {
	return "outcome unknown, the daemon may still have done the work: " + e.err.Error()
}

func (e *cpUnknown) Unwrap() error { return e.err }

// cpDaemonError is an error the daemon answered with.
type cpDaemonError struct{ msg string }

func (e *cpDaemonError) Error() string { return e.msg }

// failed prints the client's line for a call that did not succeed.
func (c cpClient) failed(direction, path string, size int64, sum string, err error) error {
	var (
		unknown  *cpUnknown
		answered *cpDaemonError
	)
	switch {
	case errors.As(err, &unknown):
		c.line(direction, path, "unknown", size, sum)
	case strings.HasPrefix(err.Error(), "refused:"):
		// The wire form is "refused: <rule> (<detail>)" (U4). The daemon's K1
		// is believed even if the client's list did not match the name.
		rule, _, _ := strings.Cut(strings.TrimPrefix(err.Error(), "refused: "), " ")
		if rule == "K1" {
			sum = ""
		}
		c.print(cpClientLine{Direction: direction, Path: path, Actual: size, SHA256: sum, Outcome: "refused", Rule: rule})
	case errors.As(err, &answered):
		// Only a refusal says the work was not done. Some other answers come
		// after the file was placed.
		c.line(direction, path, "unknown", size, sum)
	}
	return err
}

// cpPushStep is a test's place to change the source's directories while push
// reads it: "resolved" runs before the open, "read" after the read, and "again"
// after the second resolve and before the comparison.
var cpPushStep = func(string) {}

// readSource reads the file local names and returns the path K1 is to check.
// The bytes come from one descriptor, and after the read local must still
// resolve to that path and that path must still name the file read. Otherwise
// a directory or the file was changed meanwhile, and the path says nothing
// about the bytes.
func readSource(local string) (string, []byte, error) {
	source, err := filepath.EvalSymlinks(local)
	if err != nil {
		return "", nil, err
	}
	cpPushStep("resolved")
	// The resolved path has no links, so one found at the end of it is new.
	// O_NONBLOCK keeps a pipe put there from holding the open.
	f, err := os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if !opened.Mode().IsRegular() {
		return "", nil, fmt.Errorf("%s is not a regular file", local)
	}
	content, err := io.ReadAll(f)
	if err != nil {
		return "", nil, err
	}
	cpPushStep("read")
	again, err := filepath.EvalSymlinks(local)
	if err != nil {
		return "", nil, err
	}
	cpPushStep("again")
	named, err := os.Lstat(again)
	if err != nil {
		return "", nil, err
	}
	if again != source || !os.SameFile(opened, named) {
		return "", nil, fmt.Errorf("%s changed while it was read; nothing was sent", local)
	}
	return source, content, nil
}

func (c cpClient) push(local, remote string) error {
	fi, err := os.Stat(local)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", local)
	}
	if fi.Size() > daemonrpc.DefaultMaxRequestBytes {
		return fmt.Errorf("%s is %d bytes, more than one request can carry", local, fi.Size())
	}
	source, content, err := readSource(local)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(content)
	req := api.FilePutRequest{
		Workspace: c.workspace, Path: remote, Size: int64(len(content)),
		SHA256: hex.EncodeToString(sum[:]), Replace: c.replace, Content: content,
	}
	c.credential = credentialCopy(remote, local) || daemon.CPCredentialPath(filepath.ToSlash(source))
	var res api.FilePutResult
	if err := c.call(daemonrpc.MethodFilePut, req, &res); err != nil {
		return c.failed("put", remote, req.Size, req.SHA256, err)
	}
	if res.SHA256 != req.SHA256 {
		c.line("put", remote, "failed", res.Bytes, res.SHA256)
		if c.credential {
			return errors.New("the daemon reports another sha256 than the bytes sent")
		}
		return fmt.Errorf("the daemon reports sha256 %s for bytes sent as %s", drawn(res.SHA256), req.SHA256)
	}
	outcome := "written"
	if res.Replaced {
		outcome = "replaced"
	}
	c.line("put", remote, outcome, res.Bytes, res.SHA256)
	return nil
}

func (c cpClient) pull(remote, local string) error {
	c.credential = credentialCopy(remote, local)
	// Checked before the call so a refusal costs no budget; the placement
	// below checks again, atomically.
	if err := c.targetAllowed(local); err != nil {
		return err
	}
	var res api.FileGetResult
	if err := c.call(daemonrpc.MethodFileGet, api.FileGetRequest{Workspace: c.workspace, Path: remote}, &res); err != nil {
		return c.failed("get", remote, 0, "", err)
	}
	// The daemon has served the read from here on, so every return prints the
	// client's line, with the daemon's digest to match its read line (U3).
	sum := sha256.Sum256(res.Content)
	if int64(len(res.Content)) != res.Bytes || hex.EncodeToString(sum[:]) != res.SHA256 {
		c.line("get", remote, "failed", res.Bytes, res.SHA256)
		return fmt.Errorf("the bytes received do not match the daemon's size and sha256; %s is unchanged", local)
	}
	if err := c.place(local, res.Content); err != nil {
		c.line("get", remote, "failed", res.Bytes, res.SHA256)
		return err
	}
	if err := syncDir(filepath.Dir(local)); err != nil {
		c.line("get", remote, "unknown", res.Bytes, res.SHA256)
		return fmt.Errorf("%s was placed and its directory could not be synced: %w", local, err)
	}
	c.line("get", remote, "read", res.Bytes, res.SHA256)
	return nil
}

func (c cpClient) targetAllowed(local string) error {
	fi, err := os.Lstat(local)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !c.replace:
		return fmt.Errorf("%s already exists; give --replace to overwrite it", local)
	case !fi.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", local)
	}
	return nil
}

// place writes content to a temporary file in the target's directory and then
// links it to the name, which fails if the name exists, or with --replace
// renames it over the target (O3).
func (c cpClient) place(local string, content []byte) error {
	f, err := os.CreateTemp(filepath.Dir(local), ".marvel-cp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	// After a rename there is nothing left to remove.
	defer func() { _ = os.Remove(tmp) }()
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := c.targetAllowed(local); err != nil {
		return err
	}
	if c.replace {
		return os.Rename(tmp, local)
	}
	return os.Link(tmp, local)
}

// fsyncFile is the sync call syncDir makes, a variable so a test can see it.
var fsyncFile = (*os.File).Sync

// syncDir makes a name just placed in dir durable (O1).
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return fsyncFile(d)
}
