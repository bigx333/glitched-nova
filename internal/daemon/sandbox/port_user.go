package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"glitched-nova/internal/protocol"
)

// PortUser is what listens where novad does in a sandbox.
type PortUser struct {
	Nobody, Novad bool
	Program       string // the name of another program
}

// WhoHasPort asks a sandbox that runs who listens on port of 127.0.0.1. Boat's
// own proxy listens on the same port of other addresses. An error says that it
// isn't clear.
func WhoHasPort(port int, exec func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error)) (PortUser, error) {
	const mark = "nova-port:"
	hex := fmt.Sprintf("%04X", port)
	res, err := exec(protocol.SandboxExecParams{
		TimeoutSeconds: 10,
		// Column 2 is the local address, 4 the state and 10 the socket.
		// A socket for every IPv6 address may be for IPv4 too or not, which only a
		// connection shows, and that only if no socket for IPv4 has the port.
		Command: fmt.Sprintf(`cat /proc/net/tcp > /dev/null || exit 1; `+
			`all=$(cat /proc/net/tcp /proc/net/tcp6 2>/dev/null | while read -r _ at _ st _ _ _ _ _ i _; do `+
			`case "$st $at" in "0A 0100007F:%[1]s"|"0A 00000000:%[1]s"|"0A 0000000000000000FFFF00000100007F:%[1]s") echo "4 $i";; `+
			`"0A 00000000000000000000000000000000:%[1]s") echo "6 $i";; esac; done); s=$(echo "$all" | sed -n 's/^4 //p'); `+
			`if [ -z "$s" ] && ! LC_ALL=C timeout 3 bash -c 'exec 3<>/dev/tcp/127.0.0.1/%[3]d' 2>&1 </dev/null | grep -q 'Connection refused'; then s=$(echo "$all" | sed -n 's/^6 //p'); fi; `+
			`if [ -z "$s" ]; then echo %[2]snobody; exit 0; fi; `+
			`for i in $s; do for d in /proc/[0-9]*; do if ls -l "$d/fd" 2>/dev/null | grep -qF "socket:[$i]"; then `+
			`case "$(readlink "$d/exe")" in */novad|*"/novad (deleted)") echo %[2]snovad; exit 0;; esac; other=$(cat "$d/comm"); fi; done; done; `+
			`if [ -n "$other" ]; then echo "%[2]sother $other"; else echo %[2]sunclear; fi`, hex, mark, port),
	})
	if err != nil {
		return PortUser{}, err
	}
	switch out, marked := strings.CutPrefix(strings.TrimSpace(res.Stdout), mark); {
	case res.TimedOut || res.ExitCode != 0 || !marked:
		return PortUser{}, fmt.Errorf("no clear answer (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	case out == "nobody":
		return PortUser{Nobody: true}, nil
	case out == "novad":
		return PortUser{Novad: true}, nil
	case strings.HasPrefix(out, "other "):
		return PortUser{Program: strings.TrimSpace(strings.TrimPrefix(out, "other "))}, nil
	}
	return PortUser{}, errors.New("a process that can't be seen has the port")
}

// ErrNoAnswer says that AskNovad asked, and novad didn't answer. Any other error says
// nothing about novad.
var ErrNoAnswer = errors.New("no answer in the sandbox")

// noAnswerCodes are the ways in which curl and wget end if they asked: refused, an HTTP
// error, a timeout, and a connection that ended without an answer. For wget, 4 is the
// network and 8 an HTTP error. Others are about the program or its configuration.
var noAnswerCodes = []int{7, 22, 28, 52, 56, 4, 8}

// AskNovad asks a novad in its sandbox how it is, also if it can't be reached from
// outside. The question goes past the sandbox's proxy and the user's settings for curl.
func AskNovad(port int, exec func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error)) (health protocol.HealthStatus, err error) {
	res, err := exec(protocol.SandboxExecParams{
		TimeoutSeconds: 10,
		Command: fmt.Sprintf(`curl -q -fsS -m 4 --noproxy '*' http://127.0.0.1:%[1]d/healthz 2>/dev/null; c=$?; case $c in 0|7|22|28|52|56) exit $c;; esac; `+
			`no_proxy=127.0.0.1 WGETRC=/dev/null wget -qO- -T 4 -t 1 http://127.0.0.1:%[1]d/healthz`, port),
	})
	if err != nil {
		return health, err
	}
	switch {
	case !res.TimedOut && slices.Contains(noAnswerCodes, res.ExitCode):
		return health, fmt.Errorf("%w (exit %d)", ErrNoAnswer, res.ExitCode)
	case res.TimedOut || res.ExitCode != 0:
		return health, fmt.Errorf("novad can't be asked in the sandbox (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err = json.Unmarshal([]byte(res.Stdout), &health); err == nil && health.PID == 0 {
		err = errors.New("the answer in the sandbox isn't novad's")
	}
	return health, err
}

// NovadRuns reports whether the hub's novad runs in a sandbox, also if it doesn't
// listen yet. It is one that was started as bootstrapNovad does.
func NovadRuns(port int, exec func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error)) (bool, error) {
	out, err := printed(exec, fmt.Sprintf(`for d in /proc/[0-9]*; do case "$(readlink "$d/exe" 2>/dev/null)" in */novad|*"/novad (deleted)") `+
		`case "$(tr '\0' ' ' 2>/dev/null <"$d/cmdline")" in *" daemon --data-dir %[2]s --listen "*":%[1]d "*) echo runs; exit 0;; esac;; esac; done; echo none`, port, remoteNovadData))
	return out == "runs", err
}

// BootID is another one after each boot of a sandbox's machine.
func BootID(exec func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error)) (string, error) {
	return printed(exec, "cat /proc/sys/kernel/random/boot_id")
}

// printed returns what a command prints, which has to be something.
func printed(exec func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error), command string) (string, error) {
	res, err := exec(protocol.SandboxExecParams{TimeoutSeconds: 10, Command: command})
	out := strings.TrimSpace(res.Stdout)
	if err == nil && (res.TimedOut || res.ExitCode != 0 || out == "") {
		err = fmt.Errorf("no clear answer (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return out, err
}
