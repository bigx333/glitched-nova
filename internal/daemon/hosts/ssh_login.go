package hosts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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
// Its file daemon.json is readable for that user alone, and says that this is
// their novad and not somebody else's.
const pairScript = `p=%d
grep -Eq "\"pid\": *$p([^0-9]|\$)" "${NOVA_DATA_DIR:-$HOME/.glitched-nova}/daemon.json" 2>/dev/null || exit 81
exe=$(readlink "/proc/$p/exe" || ps -o comm= -p "$p")
case "$exe" in */novad | */nova | */novad\ * | */nova\ *) ;; *) exit 81 ;; esac
[ -e "/proc/$p/exe" ] && exe=/proc/$p/exe
exec "$exe" pair --ttl 1m --json </dev/null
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
		return "", fmt.Errorf("hosts: sign in to %s over ssh: %w", host.Name, err)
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
	if err != nil {
		return "", fmt.Errorf("hosts: sign in to %s: %w", host.Name, err)
	}
	if got.HostID != health.HostID {
		return "", notTheirs
	}
	return got.Token, nil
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
