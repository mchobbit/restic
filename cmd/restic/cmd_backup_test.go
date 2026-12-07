package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/restic/restic/internal/errors"
	"github.com/restic/restic/internal/fs"
	"github.com/restic/restic/internal/global"
	rtest "github.com/restic/restic/internal/test"
	"github.com/spf13/pflag"
)

func TestCollectTargets(t *testing.T) {
	dir := rtest.TempDir(t)

	fooSpace := "foo "
	barStar := "bar*"              // Must sort before the others, below.
	if runtime.GOOS == "windows" { // Doesn't allow "*" or trailing space.
		fooSpace = "foo"
		barStar = "bar"
	}

	var expect []string
	for _, filename := range []string{
		barStar, "baz", "cmdline arg", fooSpace,
		"fromfile", "fromfile-raw", "fromfile-verbatim", "quux",
	} {
		// All mentioned files must exist for collectTargets.
		f, err := os.Create(filepath.Join(dir, filename))
		rtest.OK(t, err)
		rtest.OK(t, f.Close())

		expect = append(expect, f.Name())
	}

	f1, err := os.Create(filepath.Join(dir, "fromfile"))
	rtest.OK(t, err)
	// Empty lines should be ignored. A line starting with '#' is a comment.
	_, err = fmt.Fprintf(f1, "\n%s*\n # here's a comment\n", f1.Name())
	rtest.OK(t, err)
	rtest.OK(t, f1.Close())

	f2, err := os.Create(filepath.Join(dir, "fromfile-verbatim"))
	rtest.OK(t, err)
	for _, filename := range []string{fooSpace, barStar} {
		// Empty lines should be ignored. CR+LF is allowed.
		_, err = fmt.Fprintf(f2, "%s\r\n\n", filepath.Join(dir, filename))
		rtest.OK(t, err)
	}
	rtest.OK(t, f2.Close())

	f3, err := os.Create(filepath.Join(dir, "fromfile-raw"))
	rtest.OK(t, err)
	for _, filename := range []string{"baz", "quux"} {
		_, err = fmt.Fprintf(f3, "%s\x00", filepath.Join(dir, filename))
		rtest.OK(t, err)
	}
	rtest.OK(t, err)
	rtest.OK(t, f3.Close())

	opts := BackupOptions{
		FilesFrom:         []string{f1.Name()},
		FilesFromVerbatim: []string{f2.Name()},
		FilesFromRaw:      []string{f3.Name()},
	}

	targets, err := collectTargets(opts, []string{filepath.Join(dir, "cmdline arg")}, t.Logf, nil)
	rtest.OK(t, err)
	sort.Strings(targets)
	rtest.Equals(t, expect, targets)

	_, err = collectTargets(opts, []string{filepath.Join(dir, "cmdline arg"), filepath.Join(dir, "non-existing-file")}, t.Logf, nil)
	rtest.Assert(t, err == ErrInvalidSourceData, "expected error when not all targets exist")
}

func TestFilterExistingUnreadable(t *testing.T) {
	dir := rtest.TempDir(t)

	existing := filepath.Join(dir, "existing")
	rtest.OK(t, os.Mkdir(existing, 0755))

	file := filepath.Join(dir, "file")
	rtest.OK(t, os.WriteFile(file, []byte("x"), 0600))

	// Regression test for #5667. A target whose Lstat fails with an error other
	// than ErrNotExist must be skipped (ENOTDIR on unix, NUL byte everywhere).
	for _, unreadable := range []string{filepath.Join(file, "child"), "invalid\x00path"} {
		result, err := filterExisting([]string{unreadable}, t.Logf)
		rtest.Assert(t, errors.Is(err, ErrNoSourceData), "input %q: expected ErrNoSourceData; got %v", unreadable, err)
		rtest.Assert(t, len(result) == 0, "input %q: expected no targets; got %v", unreadable, result)

		result, err = filterExisting([]string{existing, unreadable}, t.Logf)
		rtest.Assert(t, errors.Is(err, ErrInvalidSourceData), "input %q: expected ErrInvalidSourceData; got %v", unreadable, err)
		rtest.Equals(t, []string{existing}, result)
	}
}

func TestReadFilenamesRaw(t *testing.T) {
	// These should all be returned exactly as-is.
	expected := []string{
		"\xef\xbb\xbf/utf-8-bom",
		"/absolute",
		"../.././relative",
		"\t\t leading and trailing space   \t\t",
		"newline\nin filename",
		"not UTF-8: \x80\xff/simple",
		` / *[]* \ `,
	}

	var buf bytes.Buffer
	for _, name := range expected {
		buf.WriteString(name)
		buf.WriteByte(0)
	}

	got, err := readFilenamesRaw(&buf)
	rtest.OK(t, err)
	rtest.Equals(t, expected, got)

	// Empty input is ok.
	got, err = readFilenamesRaw(strings.NewReader(""))
	rtest.OK(t, err)
	rtest.Equals(t, 0, len(got))

	// An empty filename is an error.
	_, err = readFilenamesRaw(strings.NewReader("foo\x00\x00"))
	rtest.Assert(t, err != nil, "no error for zero byte")
	rtest.Assert(t, strings.Contains(err.Error(), "empty filename"),
		"wrong error message: %v", err.Error())

	// No trailing NUL byte is an error, because it likely means we're
	// reading a line-oriented text file (someone forgot -print0).
	_, err = readFilenamesRaw(strings.NewReader("simple.txt"))
	rtest.Assert(t, err != nil, "no error for zero byte")
	rtest.Assert(t, strings.Contains(err.Error(), "zero byte"),
		"wrong error message: %v", err.Error())
}

// --with-atime is off by default, as in stock restic (BackOtter passes it).
// "--with-atime=false" turns it off again; "--with-atime false" makes
// "false" a path.
func TestBackupWithAtimeDefault(t *testing.T) {
	for _, test := range []struct {
		args []string
		want bool
		rest []string
	}{
		{nil, false, []string{}},
		{[]string{"--with-atime"}, true, []string{}},
		{[]string{"--with-atime=true"}, true, []string{}},
		{[]string{"--with-atime=false"}, false, []string{}},
		{[]string{"--with-atime", "false"}, true, []string{"false"}},
	} {
		set := pflag.NewFlagSet("backup", pflag.ContinueOnError)
		var opts BackupOptions
		opts.AddFlags(set)
		rtest.OK(t, set.Parse(test.args))
		rtest.Equals(t, test.want, opts.WithAtime)
		rtest.Equals(t, test.rest, set.Args())
	}
}

// The size scan runs unless --no-scan, as in stock restic, on every OS;
// only --with-atime skips it where listing a directory moves its atime.
func TestBackupSizeScan(t *testing.T) {
	rtest.Assert(t, sizeScan(BackupOptions{}), "no scan by default")
	rtest.Assert(t, !sizeScan(BackupOptions{NoScan: true}), "scan with --no-scan")
	rtest.Assert(t, !sizeScan(BackupOptions{NoScan: true, WithAtime: true}), "scan with --no-scan --with-atime")
	rtest.Equals(t, fs.ListingKeepsAtimes, sizeScan(BackupOptions{WithAtime: true}))
}

// BackOtter: --add-file's checks before anything is backed up.
func TestBackupCheckAddFile(t *testing.T) {
	gopts := global.Options{Password: "pw"}
	ok := BackupOptions{AddFiles: []string{"/.bko-holt/system.json=/run/bko/system.json", "/a=b=c"}}
	rtest.OK(t, ok.Check(gopts, []string{"/"}))
	adds, err := ok.addFiles()
	rtest.OK(t, err)
	rtest.Equals(t, 2, len(adds))
	rtest.Equals(t, "b=c", adds[1].File)

	for _, test := range []struct {
		opts BackupOptions
		want string
	}{
		{BackupOptions{AddFiles: []string{"/a"}}, "not PATH=FILE"},
		{BackupOptions{AddFiles: []string{"a=b"}}, "PATH must be absolute"},
		{BackupOptions{AddFiles: []string{"/a="}}, "no FILE"},
		{BackupOptions{Stdin: true, AddFiles: []string{"/a=b"}}, "can't be used with --stdin"},
		{BackupOptions{StdinCommand: true, AddFiles: []string{"/a=b"}}, "can't be used with --stdin"},
	} {
		err := test.opts.Check(gopts, nil)
		rtest.Assert(t, err != nil, "%v: no error", test.opts.AddFiles)
		rtest.Assert(t, errors.IsFatal(err), "%v: not fatal: %v", test.opts.AddFiles, err)
		rtest.Assert(t, strings.Contains(err.Error(), test.want), "%v: error %q, want %q", test.opts.AddFiles, err, test.want)
	}
}
