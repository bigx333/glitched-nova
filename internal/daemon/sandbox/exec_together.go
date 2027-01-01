package sandbox

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

// execTogether runs steps one after another in one command, for a provider where each
// command takes long to start. It ends with the first step that fails, and returns the
// results of those that ran. Each sees only its own Env, as if it ran alone. Cwd and
// Argv aren't supported.
func execTogether(exec func(protocol.SandboxExecParams) (protocol.SandboxExecResult, error), steps []protocol.SandboxExecParams) ([]protocol.SandboxExecResult, error) {
	mark := "nova-step-" + uuid.NewString() // No step can print it by accident.
	all := protocol.SandboxExecParams{Env: make(map[string]string)}
	for _, step := range steps {
		maps.Copy(all.Env, step.Env)
		all.TimeoutSeconds += step.TimeoutSeconds
	}
	var script strings.Builder
	for _, step := range steps {
		command := step.Command
		if step.Detached {
			// A group of its own, as a provider kills that of a command whose time is up
			// or whose connection is lost.
			command = `$(command -v setsid) nohup bash -c ` + shellQuote(command) + ` </dev/null >/dev/null 2>&1 &`
		}
		var others strings.Builder
		for _, k := range slices.Sorted(maps.Keys(all.Env)) {
			if _, own := step.Env[k]; !own {
				others.WriteString("unset " + k + "\n")
			}
		}
		fmt.Fprintf(&script, "echo %[1]s\n(\n%[2]s%[3]s\n)\nc=$?; echo \"%[1]s $c\"; [ $c = 0 ] || exit 0\n", mark, others.String(), command)
	}
	all.Command = script.String()
	res, err := exec(all)
	if err != nil {
		return nil, err
	}
	var results []protocol.SandboxExecResult
	ended := regexp.MustCompile(`(?s)^\n(.*)` + mark + ` (\d+)(?:\n|$)`) // ~/.bash_logout can print after it
	for _, part := range strings.Split(res.Stdout, mark+"\n")[1:] {
		one := protocol.SandboxExecResult{Stdout: part, Stderr: res.Stderr, ExitCode: res.ExitCode, TimedOut: res.TimedOut}
		if m := ended.FindStringSubmatch("\n" + part); m != nil {
			one.Stdout, one.TimedOut = m[1], false
			one.ExitCode, _ = strconv.Atoi(m[2])
		} else if !one.TimedOut && one.ExitCode == 0 {
			return nil, errors.New("the command ended before its steps did")
		}
		results = append(results, one)
	}
	if len(results) == 0 {
		return nil, fmt.Errorf("the command didn't start (exit %d, timed out: %v): %s", res.ExitCode, res.TimedOut, strings.TrimSpace(res.Stderr))
	}
	return results, nil
}
