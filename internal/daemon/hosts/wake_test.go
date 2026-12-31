package hosts_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"glitched-nova/internal/daemon/hosts"
)

// Check the wire names independently of the manager's switch. Any new
// protocol method must stay quiet unless it is deliberately added here.
func TestRemoteWakePolicy(t *testing.T) {
	want := map[string]bool{}
	for _, method := range strings.Fields(`
		crew.peer subagent.peer
		project.create project.update project.setFolder project.delete project.restore project.clone
		project.setupUpdate project.setupRun
		worktree.ensure worktree.archive worktree.restore worktree.delete worktree.installRift
		thread.create thread.update thread.delete thread.archive thread.pin thread.settle thread.fork
		thread.createSide thread.stop thread.compact thread.atLimitReset thread.regenerateTitle
		thread.rollbackTo thread.rollbackUndo thread.notify
		subagent.draft subagent.start subagent.message subagent.stop subagent.openPR
		message.send message.steer message.edit message.retry message.switchVersion message.queueCancel
		message.queueSendNow message.queueEdit message.interruptSteer
		reply_action.press
		request.create request.resolve request.dismiss
		captain.create captain.update captain.promoteThread captain.demote captain.crewAdd
		captain.crewRemove captain.crewMove captain.crewStart
		provider.updateCLI
		terminal.create terminal.write terminal.close
		git.checkout git.commit git.commitFiles git.push git.revertChange
		fs.write fs.delete fs.mkdir fs.rename
		pr.autopilot.set pr.autopilot.trigger pr.create pr.pushCreate pr.draft
		drive.syncMount drive.volumeCreate drive.write drive.delete drive.restore
		artifact.save artifact.delete artifact.attachPR
	`) {
		want[method] = true
	}
	check := func(method string) {
		if wakes := !hosts.IsPassiveRemoteMethod(method); wakes != want[method] {
			t.Errorf("%s: may wake = %t", method, wakes)
		}
		delete(want, method)
	}
	for _, m := range []string{hosts.MethodCrewCollect, hosts.MethodCrewPeer, hosts.MethodSubagentPeer, "thread.future", "unknown", ""} {
		check(m)
	}
	files, err := filepath.Glob("../../protocol/*.go")
	if err != nil {
		t.Fatal(err)
	}
	method := regexp.MustCompile(`\bMethod\w+\s*=\s*"([^"]+)"`)
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range method.FindAllSubmatch(src, -1) {
			check(string(match[1]))
		}
	}
	if len(want) != 0 {
		t.Errorf("missing wake methods: %v", want)
	}
}
