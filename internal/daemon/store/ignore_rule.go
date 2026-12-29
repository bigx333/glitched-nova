package store

import (
	"errors"
	"os"
	"path"
	"slices"

	"github.com/google/uuid"
)

const ignoreRule = "*\n"

// WriteIgnoreRule has git ignore all that is in dir, a folder in a checkout that
// has nothing in it yet or has a wrong rule. The new file isn't untracked itself
// meanwhile.
func WriteIgnoreRule(dir *os.Root) error {
	tmp, err := stageIgnoreRule(dir)
	if err != nil {
		return err
	}
	defer tmp.remove()
	return tmp.publish()
}

// stagedRule is a new rule file in a folder of its own.
type stagedRule struct {
	dir  *os.Root
	made []string // The folders and the file in the last of them.
}

// stageIgnoreRule writes the rule where git doesn't list it: git never lists
// what is named .git, nor a folder that has nothing else. If the daemon stops
// before that is removed, the rule hides it once there is one.
func stageIgnoreRule(dir *os.Root) (stagedRule, error) {
	s := stagedRule{dir: dir}
	name := ".tmp-" + uuid.NewString()
	for _, folder := range []string{name, path.Join(name, ".git")} {
		if err := dir.Mkdir(folder, 0o700); err != nil {
			s.remove()
			return s, err
		}
		s.made = append(s.made, folder)
	}
	file := path.Join(name, ".git", "rule")
	f, err := dir.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		s.remove()
		return s, err
	}
	s.made = append(s.made, file)
	_, err = f.WriteString(ignoreRule)
	if err = errors.Join(err, f.Close()); err != nil {
		s.remove()
	}
	return s, err
}

func (s stagedRule) publish() error {
	return s.dir.Rename(s.made[len(s.made)-1], ".gitignore")
}

// remove removes what is left of the staged rule, if it can: the rule hides it.
func (s stagedRule) remove() {
	for _, name := range slices.Backward(s.made) {
		_ = s.dir.Remove(name)
	}
}
