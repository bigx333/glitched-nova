// Package cliflags parses the flags of nova's and novad's commands with one
// set of rules: help is an answer, not an error, and a word or folder that
// isn't understood is refused instead of standing for the user's own data.
package cliflags

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// Parse parses args into fs. Asked for help, it prints the flags to stdout and
// returns flag.ErrHelp, which Done turns into success. It refuses more than
// maxWords words that are no flags, since flag.Parse stops at the first of
// them and passes over every flag behind it, and an empty --data-dir.
func Parse(fs *flag.FlagSet, args []string, stdout, stderr io.Writer, maxWords int) error {
	var out bytes.Buffer
	fs.SetOutput(&out)
	err := fs.Parse(args)
	fs.SetOutput(stderr)
	if errors.Is(err, flag.ErrHelp) {
		_, _ = stdout.Write(out.Bytes())
		return err
	}
	_, _ = stderr.Write(out.Bytes())
	if err != nil {
		return err
	}
	if fs.NArg() > maxWords {
		return fmt.Errorf("%s: unexpected argument %q", fs.Name(), fs.Arg(maxWords))
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "data-dir" {
			err = CheckDataDir(f.Value.String())
		}
	})
	return err
}

// CheckDataDir refuses a --data-dir without a folder, as an unset variable
// gives: it must not stand for the user's own data.
func CheckDataDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("--data-dir needs a folder")
	}
	return nil
}

// Done is the result of a command: asking for help is no error.
func Done(err error) error {
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	return err
}
