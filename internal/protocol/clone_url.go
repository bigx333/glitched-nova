package protocol

import "strings"

// ProjectCloneURL extracts a cloneable Git URL from proj, checking linked
// project repos first and then proj.RepoIdentity. It accepts http://, https://,
// ssh://, and git@ URLs, and normalizes shorthand "owner/repo" (and
// "remote:owner/repo") to "https://github.com/owner/repo.git". Returns "" when
// proj has no cloneable remote URL (for example local-only "root:<sha>" repos).
func ProjectCloneURL(proj Project) string {
	for _, r := range proj.Repos {
		if u := normalizeProjectCloneURL(r.RemoteURL); u != "" {
			return u
		}
		if u := normalizeProjectCloneURL(r.RepoFullName); u != "" {
			return u
		}
	}
	return normalizeProjectCloneURL(proj.RepoIdentity)
}

func normalizeProjectCloneURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "root:") || strings.HasPrefix(lower, "gitdir:") {
		return ""
	}
	if strings.HasPrefix(lower, "remote:") {
		trimmed = strings.TrimSpace(trimmed[len("remote:"):])
		lower = strings.ToLower(trimmed)
	}
	if strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "ssh://") ||
		strings.HasPrefix(lower, "git@") {
		return trimmed
	}
	if !strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, ".") && !strings.ContainsAny(trimmed, " \t\n\r:\\") {
		parts := strings.Split(trimmed, "/")
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" && parts[0] != "." && parts[0] != ".." && parts[1] != "." && parts[1] != ".." {
			repo := strings.TrimSuffix(parts[1], ".git")
			if repo != "" {
				return "https://github.com/" + parts[0] + "/" + repo + ".git"
			}
		}
	}
	return ""
}
