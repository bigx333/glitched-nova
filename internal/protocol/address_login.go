package protocol

import "regexp"

var (
	// The second form is a password with a "/" in it, which isn't a port.
	webLogin    = regexp.MustCompile(`(?i)^((?:remote:)?https?://)(?:[^/?#]*@|[^/?#:@]*:\d*[^\d/?#@].*@)`)
	otherSecret = regexp.MustCompile(`(?i)^((?:remote:)?[a-z][a-z0-9+.-]*://[^/?#:@]*):(?:[^/?#]*@|\d*[^\d/?#@].*@)`)
)

// WithoutLogin returns the address of a repository without the user name and
// password or token in it. The user of an ssh address stays: git needs it, and
// it is no secret.
func WithoutLogin(address string) string {
	return otherSecret.ReplaceAllString(webLogin.ReplaceAllString(address, "$1"), "$1@")
}

// DropLogins takes the logins out of the addresses in the result of a project.*
// call, such as one of a machine with an older novad.
func DropLogins(result any) {
	switch r := result.(type) {
	case *Project:
		r.RepoIdentity = WithoutLogin(r.RepoIdentity)
		for i := range r.Repos {
			r.Repos[i].RemoteURL = WithoutLogin(r.Repos[i].RemoteURL)
		}
	case *ProjectListResult:
		for i := range r.Projects {
			DropLogins(&r.Projects[i])
		}
	case *CheckoutInfo:
		r.RemoteURL, r.RepoIdentity = WithoutLogin(r.RemoteURL), WithoutLogin(r.RepoIdentity)
	case *ProjectFindCheckoutsResult:
		for i := range r.Checkouts {
			DropLogins(&r.Checkouts[i])
		}
	case *ProjectCloneResult:
		DropLogins(&r.Checkout)
		if r.Project != nil {
			DropLogins(r.Project)
		}
	case *ProjectInspectDirResult:
		r.RemoteURL = WithoutLogin(r.RemoteURL)
	}
}
