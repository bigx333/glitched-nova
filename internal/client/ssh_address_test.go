package client

import (
	"errors"
	"net/url"
	"testing"
)

func TestMessagesNameTheMachineOfATunnel(t *testing.T) {
	for target, want := range map[string]string{
		"me@box.test": "ssh://box.test", "my-vps": "ssh://my-vps", "Box": "ssh://Box", "ssh://me@box:22": "ssh://box-22", "my_box": "ssh://my-box",
	} {
		host := "0123abcd." + SSHAddress(target)
		if !IsSSHAddress(host) {
			t.Errorf("%s isn't a tunnel's", host)
		}
		err := HubRequestError(&url.Error{Op: "Get", URL: "http://" + host + "/api?secret=1", Err: errors.New("no")})
		if got := err.Error(); got != `Get "`+want+`": no` {
			t.Errorf("for %s the message is %s", target, got)
		}
	}
	if !IsSSHAddress("A.BOX.SSH.INVALID") || IsSSHAddress("box.test") || IsSSHAddress("ssh.invalid.test") {
		t.Error("only names in the domain are tunnels, in any case")
	}
	from, to := &url.URL{Scheme: "http", Host: "0123abcd." + SSHAddress("box")}, &url.URL{Scheme: "http", Host: "other.test"}
	if refused, ok := errors.AsType[*HubRedirectError](checkHubRedirect(from, to)); !ok || refused.From != "ssh://box" {
		t.Errorf("the redirect is %+v", refused)
	}
}
