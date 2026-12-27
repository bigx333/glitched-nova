package protocol

import (
	"errors"
	"strings"
)

// CheckBranchPrefix says what keeps prefix from beginning the names of git's
// branches, or nil. "" stands for the usual prefix.
func CheckBranchPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if len(prefix) > 100 {
		return errors.New("the branch prefix is too long")
	}
	for _, r := range prefix {
		if r <= ' ' || r == 0x7f || strings.ContainsRune(`~^:?*[\`, r) {
			return errors.New("a branch prefix can't have spaces or any of ~ ^ : ? * [ \\")
		}
	}
	name := prefix + "x" // What comes after it is a plain word.
	if strings.HasPrefix(name, "-") || strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return errors.New("a branch prefix can't begin with - or have .. or @{ in it")
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return errors.New("no part of a branch prefix between slashes can be empty, begin or end with a dot, or end with .lock")
		}
	}
	return nil
}
