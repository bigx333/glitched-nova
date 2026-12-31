package hosts

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
)

type signInKey struct{}

// MaySignIn marks a request of somebody who may add machines. Only that gets the
// hub a login on a machine over SSH.
func MaySignIn(ctx context.Context) context.Context {
	return context.WithValue(ctx, signInKey{}, true)
}

// pairScript has the user's own novad, which is process %d, make a pairing code.
// That process has to be the one in daemon.json, and to have the lock of the data
// folder open, as only that user's novad can: the number may be an old one, which
// is somebody else's process by now.
const pairScript = `p=%d dir=${NOVA_DATA_DIR:-$HOME/.glitched-nova} exe=
grep -Eq "\"pid\": *$p([^0-9]|\$)" "$dir/daemon.json" 2>/dev/null || exit 81
if [ -e /proc/self ]; then
	for f in "/proc/$p/fd"/*; do [ "$f" -ef "$dir/daemon.lock" ] && exe=/proc/$p/exe; done
elif PATH=$PATH:/usr/sbin lsof -a -p "$p" -- "$dir/daemon.lock" >/dev/null 2>&1; then
	exe=$(ps -o comm= -p "$p")
fi
[ -n "$exe" ] || exit 81
exec "$exe" pair --ttl 15s --json </dev/null
`

var pairingCode = regexp.MustCompile(`^NOVA-[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}$`)

// signIn gets a token for the novad at httpURL, the tunnel to host, which said
// health: over SSH it makes a pairing code, as the user of that novad could.
// Until then, health can be from anybody on the machine who took the port.
func (m *Manager) signIn(ctx context.Context, host protocol.Host, httpURL string, health protocol.HealthStatus) (string, error) {
	port := host.SSH.RemotePort
	if port <= 0 {
		port = DefaultRemoteNovadPort
	}
	notTheirs := fmt.Errorf("hosts: the Nova on port %d of %s isn't the one that %s runs there, or has a data folder of its own. Use the SSH user that runs Nova", port, host.Name, host.SSH.Target)
	if health.PID <= 0 || health.HostID == "" {
		return "", notTheirs
	}
	out, code, err := m.sshTunnels.run(ctx, *host.SSH, fmt.Sprintf(pairScript, health.PID))
	if code == 81 {
		return "", notTheirs
	}
	if err != nil {
		return "", fmt.Errorf("hosts: Nova on %s made no pairing code over ssh: %w", host.Name, err)
	}
	var pair struct{ Code, HostID, LocalAddress string }
	// A login script can say something first. No error may show what came: it has the code.
	if json.Unmarshal([]byte(out[max(0, strings.LastIndex(out, "{")):]), &pair) != nil || !pairingCode.MatchString(pair.Code) {
		return "", fmt.Errorf("hosts: the Nova on %s made no pairing code", host.Name)
	}
	// The code is only for the novad that made it, so that has to be the one here.
	at, err := url.Parse(pair.LocalAddress)
	if err != nil || pair.HostID != health.HostID || at.Port() != strconv.Itoa(port) || at.Hostname() != "127.0.0.1" && at.Hostname() != "0.0.0.0" && at.Hostname() != "::" {
		return "", notTheirs
	}
	got, _, err := client.RedeemPairingCode(ctx, m.httpClient, httpURL, pair.Code, m.localHostName)
	if err != nil { // It can have what the other side said, and so the code.
		status := "no answer"
		if refused := (*client.HubHTTPError)(nil); errors.As(err, &refused) {
			status = fmt.Sprintf("status %d", refused.StatusCode)
		}
		return "", errors.Join(fmt.Errorf("hosts: Nova on %s didn't take its pairing code (%s)", host.Name, status), ctx.Err())
	}
	if got.HostID != health.HostID {
		return "", notTheirs
	}
	return got.Token, nil
}

// saveLogin saves which machine host is, and the token for it, if there is a new
// one: both or none, and not if the record leads elsewhere or has a token by now.
func (m *Manager) saveLogin(ctx context.Context, host protocol.Host, machineID, token string) error {
	_, err := m.tryChangeHost(ctx, host.ID, func(h *protocol.Host) (func() error, error) {
		if !reflect.DeepEqual(h.SSH, host.SSH) || h.Address != host.Address || h.HTTPURL != host.HTTPURL || h.HasToken != host.HasToken {
			return nil, fmt.Errorf("hosts: the settings of %s changed in the meantime. Connect again", host.Name)
		}
		h.MachineID = cmp.Or(h.MachineID, machineID)
		if token == "" {
			return nil, nil
		}
		h.HasToken = true
		return m.changeToken(h.ID, token)
	})
	return err
}

const madeUpID = "host_" // before the IDs that the hub makes up. No novad has such an ID.

// isMadeUp reports whether the ID of host says nothing about the machine. Its
// MachineID does, from the first connection on.
func isMadeUp(host protocol.Host) bool {
	return host.Kind != protocol.HostKindSandbox && strings.HasPrefix(host.ID, madeUpID)
}

// checkNew returns an error if the machine that host now leads to is known already.
func (m *Manager) checkNew(ctx context.Context, host protocol.Host, machineID string) error {
	if machineID == m.localHostID {
		return errors.New("hosts: this is the computer that your hub runs on. It is in the list already")
	}
	all, err := m.loadHosts(ctx, true)
	for _, h := range all {
		if h.ID != host.ID && (h.ID == machineID || h.MachineID == machineID) {
			return fmt.Errorf("hosts: this machine is in the list already, as %q", h.Name)
		}
	}
	return err
}

const sshCommandTimeout = 30 * time.Second // with the time to answer a question for a key
