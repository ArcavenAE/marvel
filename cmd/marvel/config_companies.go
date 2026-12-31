package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/arcavenae/marvel/internal/company"
	"github.com/arcavenae/marvel/internal/config"
)

// The commands that write the client config's companies block, the host
// settings a start from a library reads (docs/design/companies.md).

const configLockNote = `

The daemon reads the file each time it checks or starts a team from a library,
so no restart is needed.
The file is replaced whole.`

var libraryHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// configGroup is a parent that refuses a verb it does not have, where cobra
// would print its help and exit 0.
func configGroup(use, short string, verbs ...*cobra.Command) *cobra.Command {
	group := &cobra.Command{
		Use:   use,
		Short: short,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
			}
			return cmd.Help()
		},
	}
	group.AddCommand(verbs...)
	return group
}

// writeVerb is a command that edits the companies block.
func writeVerb(use, short string, args int, edit func(cmd *cobra.Command, e *config.CompaniesEdit, args []string) error) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Long:  short + "." + configLockNote,
		Args:  cobra.ExactArgs(args),
		RunE: func(cmd *cobra.Command, args []string) error {
			return config.EditCompanies(func(e *config.CompaniesEdit) error { return edit(cmd, e, args) })
		},
	}
}

// listVerb is a command that shows what the config holds now.
func listVerb(short string, show func(w io.Writer, c config.Companies)) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			show(cmd.OutOrStdout(), cfg.Companies)
			return nil
		},
	}
}

func configCompaniesCmds() []*cobra.Command {
	return []*cobra.Command{
		configGroup("companies", "Set the library folders, accepted libraries and spawn log",
			companiesAddCmd(), companiesRemoveCmd(), companiesAcceptCmd(), companiesDropCmd(),
			companiesSpawnLogCmd(),
			listVerb("Show the library folders, accepted libraries and spawn log", showCompanies)),
		configGroup("tools", "Set the programs a recipe may ask for as tool:<name>",
			writeVerb("set <name> <path>", "Set a tool to an absolute path", 2,
				func(_ *cobra.Command, e *config.CompaniesEdit, args []string) error {
					if args[0] == "" || !filepath.IsAbs(args[1]) {
						return fmt.Errorf("tool %q: %q is not an absolute path", args[0], args[1])
					}
					return e.SetTool(args[0], args[1])
				}),
			listVerb("Show the tool paths", func(w io.Writer, c config.Companies) { showMap(w, c.Tools) })),
		configGroup("vars", "Set the host values behind {var:<name>} in a recipe",
			writeVerb("set <var> <value>", "Set a host value", 2,
				func(_ *cobra.Command, e *config.CompaniesEdit, args []string) error {
					if args[0] == "" {
						return fmt.Errorf("a var needs a name")
					}
					return e.SetVar(args[0], args[1])
				}),
			listVerb("Show the host values", func(w io.Writer, c config.Companies) { showMap(w, c.Vars) })),
	}
}

func showMap(w io.Writer, m map[string]string) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		_, _ = fmt.Fprintf(w, "%s\t%s\n", k, m[k])
	}
}

func showCompanies(w io.Writer, c config.Companies) {
	for _, r := range c.Roots {
		_, _ = fmt.Fprintf(w, "root\t%s\n", r)
	}
	for _, a := range c.Accepted {
		_, _ = fmt.Fprintf(w, "accepted\t%s\t%s\t%s\n", a.Name, a.Version, a.Hash)
	}
	if c.SpawnLog != "" {
		_, _ = fmt.Fprintf(w, "spawn_log\t%s\n", c.SpawnLog)
	}
}

// rootIndex finds path among the folders, comparing them cleaned.
func rootIndex(roots []string, path string) int {
	return slices.IndexFunc(roots, func(r string) bool { return filepath.Clean(r) == filepath.Clean(path) })
}

func companiesAddCmd() *cobra.Command {
	return writeVerb("add <path>", "Add a library folder", 1,
		func(_ *cobra.Command, e *config.CompaniesEdit, args []string) error {
			path := args[0]
			if !filepath.IsAbs(path) {
				return fmt.Errorf("library folder %s is not an absolute path", path)
			}
			if fi, err := os.Stat(path); err != nil {
				return fmt.Errorf("library folder: %w", err)
			} else if !fi.IsDir() {
				return fmt.Errorf("library folder %s is not a folder", path)
			}
			if rootIndex(e.Now.Roots, path) >= 0 {
				return nil
			}
			return e.AddRoot(filepath.Clean(path))
		})
}

func companiesRemoveCmd() *cobra.Command {
	return writeVerb("remove <path>", "Remove a library folder", 1,
		func(_ *cobra.Command, e *config.CompaniesEdit, args []string) error {
			i := rootIndex(e.Now.Roots, args[0])
			if i < 0 {
				return fmt.Errorf("%s is not one of the library folders", args[0])
			}
			return e.RemoveRoot(i)
		})
}

// libraryName reports whether s can be one folder under a library folder and
// one half of a name@version pin.
func libraryName(s string) bool {
	return s != "" && !strings.HasPrefix(s, ".") && !strings.ContainsAny(s, "/@")
}

// installedHash returns the tree hash of name@version, or "" when no library
// folder holds that version as a start reads it. A name held in two folders is
// refused, as a start refuses it.
func installedHash(roots []string, name, version string) (string, error) {
	var holders []string
	held := ""
	for _, root := range roots {
		versions := company.Versions(filepath.Join(root, name))
		if len(versions) == 0 {
			continue
		}
		holders = append(holders, root)
		if versions[version] {
			held = root
		}
	}
	if len(holders) > 1 {
		return "", fmt.Errorf("%s is in two library folders, %s and %s, so no start would take it", name, holders[0], holders[1])
	}
	if held == "" {
		return "", nil
	}
	hash, err := company.TreeHash(filepath.Join(held, name, version))
	if err != nil {
		return "", fmt.Errorf("hash %s@%s in %s: %w", name, version, held, err)
	}
	return hash, nil
}

// unreadCopy is the first library folder where name@version has something a
// start did not list: a company.toml it will not take, or one that cannot be
// looked at. It is "" when no folder holds any.
func unreadCopy(roots []string, name, version string) string {
	for _, root := range roots {
		if _, err := os.Lstat(filepath.Join(root, name, version, "company.toml")); !errors.Is(err, fs.ErrNotExist) {
			return root
		}
	}
	return ""
}

func companiesAcceptCmd() *cobra.Command {
	return writeVerb("accept <name> <version> <hash>", "Accept a library by name, version and tree hash", 3,
		func(cmd *cobra.Command, e *config.CompaniesEdit, args []string) error {
			name, version, hash := args[0], args[1], args[2]
			if !libraryName(name) || !libraryName(version) || version == "current" {
				return fmt.Errorf("%q version %q does not name one library version", name, version)
			}
			if !libraryHash.MatchString(hash) {
				return fmt.Errorf("%q is not a tree hash of 64 lowercase hex characters", hash)
			}
			// The exact entry first: a hand-written file can hold two hashes.
			if slices.ContainsFunc(e.Now.Accepted, func(a config.AcceptedLibrary) bool {
				return a.Name == name && a.Version == version && a.Hash == hash
			}) {
				return nil
			}
			for _, a := range e.Now.Accepted {
				if a.Name != name || a.Version != version {
					continue
				}
				return fmt.Errorf("%s@%s is already accepted with hash %s; to replace it, first run marvel config companies drop %s %s %s",
					name, version, a.Hash, name, version, a.Hash)
			}
			have, err := installedHash(e.Now.Roots, name, version)
			if err != nil {
				return err
			}
			if have != "" && have != hash {
				return fmt.Errorf("the installed %s@%s has hash %s, not %s", name, version, have, hash)
			}
			if have == "" {
				where := "is in no library folder"
				if root := unreadCopy(e.Now.Roots, name, version); root != "" {
					where = "in " + root + " could not be read as a start reads it"
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s@%s %s, so the hash was not checked\n", name, version, where)
			}
			return e.Accept(config.AcceptedLibrary{Name: name, Version: version, Hash: hash})
		})
}

func companiesDropCmd() *cobra.Command {
	return writeVerb("drop <name> <version> <hash>", "Drop a library from the accepted list", 3,
		func(_ *cobra.Command, e *config.CompaniesEdit, args []string) error {
			i := slices.IndexFunc(e.Now.Accepted, func(a config.AcceptedLibrary) bool {
				return a.Name == args[0] && a.Version == args[1] && a.Hash == args[2]
			})
			if i < 0 {
				return fmt.Errorf("%s@%s with hash %s is not on the accepted list", args[0], args[1], args[2])
			}
			return e.Drop(i)
		})
}

func companiesSpawnLogCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "spawn-log [<path>]",
		Short: "Set the spawn log file, or show it",
		Long:  "Set the spawn log file, or show it when no path is given." + configLockNote,
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				cfg, err := config.Load()
				if err != nil {
					return err
				}
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), cfg.Companies.SpawnLog)
				return nil
			}
			return config.EditCompanies(func(e *config.CompaniesEdit) error {
				if !filepath.IsAbs(args[0]) && !strings.HasPrefix(args[0], "~/") {
					return fmt.Errorf("spawn log %s is neither an absolute path nor under ~/", args[0])
				}
				return e.SetSpawnLog(args[0])
			})
		},
	}
}
