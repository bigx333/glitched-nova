package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"

	"github.com/google/uuid"
)

// WriteIgnoreRule has git ignore all that is in the folder dir of nova, which is
// the .nova folder of a checkout. Git doesn't show anything of .nova meanwhile.
func WriteIgnoreRule(nova *os.Root, dir string) error {
	tmp, err := stageIgnoreRule(nova)
	if err != nil {
		return err
	}
	err = nova.Rename(tmp, path.Join(dir, ".gitignore"))
	if err != nil {
		_ = nova.Remove(tmp)
	}
	_ = nova.Remove(path.Dir(tmp)) // Fails if another thread uses it.
	return err
}

// stageIgnoreRule writes the rule to a new file, in a folder that git never
// lists because of its name. Elsewhere, the new file itself would be untracked.
func stageIgnoreRule(nova *os.Root) (string, error) {
	const folder = ".git"
	for try := 0; ; try++ {
		if err := nova.Mkdir(folder, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		tmp := path.Join(folder, "nova-"+uuid.NewString())
		f, err := nova.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, fs.ErrNotExist) && try < 100 {
			continue // Another thread was done and removed the folder.
		}
		if err != nil {
			return "", fmt.Errorf("write the ignore rule of .nova: %w", err)
		}
		_, err = f.WriteString("*\n")
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = nova.Remove(tmp)
			return "", err
		}
		return tmp, nil
	}
}
