package server_test

import (
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/protocol"
)

// The error of a failed start says why, but not how the hub reaches the machine:
// neither in the launch, nor in the news to the Captain, the thread or the crew list.
func TestAFailedStartHidesTheAddress(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	f.adapter.refusal = errors.New(`start the VM: Post "https://8080-abc.example.dev/v1?token=s3cret": dial tcp 10.1.2.3:443: connect: connection refused`)
	res, err := f.agent.CaptainCrewStart(ctx, crewParams("Painter"))
	if err != nil {
		t.Fatal(err)
	}
	launch := waitLaunch(t, f.app, "crew_Painter", protocol.LaunchFailed)
	f.waitKirkTold(t, "Painter", "connection refused")
	th, err := f.agent.ThreadGet(ctx, res.Thread.ID)
	if err != nil {
		t.Fatal(err)
	}
	crew, err := f.agent.CaptainCrewList(ctx, f.kirk.ID)
	if err != nil {
		t.Fatal(err)
	}
	items, err := f.vms[0].Store().ListTurnItems(ctx, f.kirk.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	for what, v := range map[string]any{"launch": launch, "thread": th, "crew list": crew, "chat of the Captain": items} {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "connection refused") {
			t.Errorf("the %s doesn't say why: %s", what, raw)
		}
		for _, secret := range []string{"example.dev", "10.1.2.3", "s3cret"} {
			if strings.Contains(string(raw), secret) {
				t.Errorf("the %s has %q: %s", what, secret, raw)
			}
		}
	}
}

// The VM of a failed start is gone before the error is stored, and with it what the
// hub knows of its address.
func TestAFailedStartHidesTheAddressOfItsDeletedVM(t *testing.T) {
	ctx := t.Context()
	f := newVMCaptainFixture(t, 1)
	address := f.adapter.edgeEndpoint(f.vms[1].URL()).HTTPURL
	if _, err := f.vms[1].Store().WriteTx(ctx, []sqlite.Statement{{SQL: `CREATE TRIGGER fail BEFORE INSERT ON projects BEGIN SELECT RAISE(ABORT, 'no room at ` + address + `'); END`}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.agent.CaptainCrewStart(ctx, crewParams("Painter")); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(waitLaunch(t, f.app, "crew_Painter", protocol.LaunchFailed))
	if err != nil || !strings.Contains(string(raw), "no room at the machine") || strings.Contains(string(raw), strings.TrimPrefix(address, "http://")) {
		t.Errorf("the launch = %s, %v; the address is %s", raw, err, address)
	}
}

func TestErrorsOfALaunchWithoutAddresses(t *testing.T) {
	f := newCrewFixture(t, 1)
	close(f.adapter.gate)
	painter := f.spawn(t, crewParams("Painter"))
	var host *protocol.Host
	eventually(t, 10*time.Second, func() (ok bool) {
		var err error
		host, err = f.app.HostGet(t.Context(), protocol.HostGetParams{ID: painter.HostID})
		return err == nil && host.HTTPURL != ""
	}, "the VM has no address")
	u, err := url.Parse(host.HTTPURL)
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		`dial tcp: lookup a.example.dev on 127.0.0.53:53: no such host`:                   `no such host`,
		`read tcp 10.0.0.1:5000->10.1.2.3:443: connection reset by peer`:                  `connection reset by peer`,
		`dial a.example.dev: failed to send handshake request: Get "https://a.b/ws": EOF`: `failed to send handshake request: EOF`,
		`HTTP 502 from https://a.example.dev/healthz`:                                     `HTTP 502`,
		`certificate is valid for b, not ` + u.Hostname():                                 `certificate is valid for b, not the machine`,
		`"` + u.Hostname() + `" refused, as did ` + u.Hostname() + `.`:                    `"the machine" refused, as did the machine.`,
		`fatal: unable to access 'http://` + u.Hostname() + `:1/acme/app.git/': refused`:  `fatal: unable to access 'http://` + u.Hostname() + `:1/acme/app.git/': refused`,
		`https://a.b redirects to https://c.d, which is another address. Nova doesn't.`:   `The machine redirects to another address. Nova doesn't.`,
		host.HTTPURL + "/x redirects to " + u.Host:                                        `the machine/x redirects to the machine`,
		`fatal: unable to access 'https://github.com/acme/app.git/': error 403`:           `fatal: unable to access 'https://github.com/acme/app.git/': error 403`,
		`Out of credits. Add some at https://boat.dev/billing: then try again.`:           `Out of credits. Add some at https://boat.dev/billing: then try again.`,
		`Branch "dial" isn't on the Git remote. Push it: git push origin dial`:            `Branch "dial" isn't on the Git remote. Push it: git push origin dial`,
	} {
		if got := f.hub.WithoutAddresses(painter.HostID, text); got != want {
			t.Errorf("%s\n got %s\nwant %s", text, got, want)
		}
	}
}
