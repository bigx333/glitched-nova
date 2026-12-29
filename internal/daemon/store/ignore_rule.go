package store

import (
	"errors"
	"os"
	"path"

	"github.com/google/uuid"
)

const ignoreRule = "*\n"

// WriteIgnoreRule has git ignore all that is in dir, a folder in a checkout that
// has nothing in it yet or has a wrong rule. The new file isn't untracked itself
// meanwhile.
func WriteIgnoreRule(dir *os.Root) error {
	tmp, err := stageIgnoreRule(dir)
	if err == nil {
		err = tmp.publish()
	}
	return errors.Join(err, dir.RemoveAll(tmp.folder))
}

// stagedRule is a new rule file in a folder of its own.
type stagedRule struct {
	dir          *os.Root
	folder, file string
}

// stageIgnoreRule writes the rule where git doesn't list it: git never lists
// what is named .git, nor a folder that has nothing else. If the daemon stops
// before that is removed, the rule hides it once there is one.
func stageIgnoreRule(dir *os.Root) (stagedRule, error) {
	s := stagedRule{dir: dir, folder: ".tmp-" + uuid.NewString()}
	s.file = path.Join(s.folder, ".git", "rule")
	if err := dir.MkdirAll(path.Dir(s.file), 0o700); err != nil {
		return s, err
	}
	return s, dir.WriteFile(s.file, []byte(ignoreRule), 0o600)
}

func (s stagedRule) publish() error { return s.dir.Rename(s.file, ".gitignore") }
