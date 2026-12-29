package server_test

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// attachedTo returns the files, as name=content, of the message with text in a
// thread on srv.
func attachedTo(t *testing.T, srv *server.Server, threadID, text string) []string {
	t.Helper()
	cli := newConnectedClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)
	var files []string
	eventually(t, 10*time.Second, func() bool {
		msgs, err := cli.MessageList(t.Context(), protocol.MessageListParams{ThreadID: threadID})
		if err != nil {
			return false
		}
		i := slices.IndexFunc(msgs.Messages, func(m protocol.Message) bool { return m.Role == protocol.RoleUser && m.Text == text })
		if i < 0 {
			return false
		}
		files = nil
		for _, a := range msgs.Messages[i].Attachments {
			body, _, err := cli.DownloadAttachment(t.Context(), a.ID)
			if err != nil {
				t.Fatalf("the file %s isn't with the thread: %v", a.Filename, err)
			}
			data, err := io.ReadAll(body)
			_ = body.Close()
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, a.Filename+"="+string(data))
		}
		return true
	}, "the message "+text+" never arrived")
	return files
}

func attach(t *testing.T, cli *client.Client, threadID, name, content string) string {
	t.Helper()
	att, err := cli.UploadAttachment(t.Context(), threadID, name, "text/plain", strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	return att.ID
}

// Files reach crew on every kind of machine, or the call fails.
func TestAttachmentsReachCrewOnOtherMachines(t *testing.T) {
	f := newVMCaptainFixture(t, 2)
	ctx := t.Context()
	machine, there, workshop := f.connectMachine(t, "workshop")
	repo := t.TempDir()
	vmGit(t, repo, "clone", "-q", "https://example.com/acme/app.git", ".")
	if _, err := there.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "app there", RootPath: repo}); err != nil {
		t.Fatal(err)
	}

	onHub := f.crewFixture.agent(t, f.captain.ID)
	var painter protocol.Thread
	for _, c := range []struct {
		title, host string
		captain     *protocol.Thread
		agent       *client.Client
		srv         *server.Server
	}{
		{"Painter", "", f.kirk, f.agent, f.vms[1]},
		{"Builder", workshop.ID, f.kirk, f.agent, machine},
		{"Homebody", "local", f.kirk, f.agent, f.hub},
		{"Scout", "", f.captain, onHub, f.vms[2]},
		{"Neighbor", "local", f.captain, onHub, f.hub},
	} {
		t.Run(c.title, func(t *testing.T) {
			p := crewParams(c.title)
			p.HostID, p.AttachmentIDs = c.host, []string{attach(t, c.agent, c.captain.ID, "plan.txt", "plan of "+c.title)}
			res, err := c.agent.CaptainCrewStart(ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			if res.Starting {
				waitLaunch(t, f.app, p.ID, protocol.LaunchDone)
			}
			if got := attachedTo(t, c.srv, res.Thread.ID, p.Prompt); !slices.Equal(got, []string{"plan.txt=plan of " + c.title}) {
				t.Errorf("the prompt came with %q", got)
			}
			if _, err := c.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: res.Thread.ID, Text: "Look", AttachmentIDs: []string{
				attach(t, c.agent, c.captain.ID, "a.txt", "one"), attach(t, c.agent, c.captain.ID, "b.txt", "two"),
			}}); err != nil {
				t.Fatal(err)
			}
			if got := attachedTo(t, c.srv, res.Thread.ID, "Look"); !slices.Equal(got, []string{"a.txt=one", "b.txt=two"}) {
				t.Errorf("the message came with %q", got)
			}
			if c.title == "Painter" {
				painter = res.Thread
			}
		})
	}
	if painter.ID == "" {
		t.FailNow()
	}

	// A file that can't be had stops the call.
	lost := attach(t, f.agent, f.kirk.ID, "lost.txt", "gone soon")
	if att, err := f.vms[0].Store().GetAttachment(ctx, lost); err != nil {
		t.Fatal(err)
	} else if err := os.Remove(att.LocalPath); err != nil {
		t.Fatal(err)
	}
	p := crewParams("Never")
	p.AttachmentIDs = []string{lost}
	if _, err := f.agent.CaptainCrewStart(ctx, p); err == nil || !strings.Contains(err.Error(), `"lost.txt"`) {
		t.Errorf("a start with a lost file: %v", err)
	}
	if _, err := f.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: painter.ID, Text: "Never", AttachmentIDs: []string{lost}}); err == nil || !strings.Contains(err.Error(), `"lost.txt"`) {
		t.Errorf("a message with a lost file: %v", err)
	}
	mate := crewParams("Never")
	mate.ShareWith, mate.AttachmentIDs = painter.ID, []string{"att_unknown"}
	if _, err := newAgentClient(t, f.vms[1], painter.ID).CaptainCrewStart(ctx, mate); err == nil || !strings.Contains(err.Error(), "att_unknown") {
		t.Errorf("crew start crew beside them with a lost file: %v", err)
	}
	// Nor does the hub hand out its own files, or drop those it isn't told of.
	hubs := attach(t, f.app, "", "secret.txt", "of the hub")
	wantRefusal(t, "a file of the hub", f.vms[0].SendToCrewWith(ctx, *f.kirk, painter.ID, hubs, protocol.Attachment{ID: hubs, Filename: "secret.txt"}), protocol.ErrCodeUnavailable, "secret.txt")
	wantRefusal(t, "a file that only has an ID", f.vms[0].SendToCrewWith(ctx, *f.kirk, painter.ID, lost), protocol.ErrCodeUnsupported, "older version")
	crew, err := f.agent.CaptainCrewList(ctx, f.kirk.ID)
	if err != nil || slices.ContainsFunc(crew.Threads, func(th protocol.Thread) bool { return th.Title == "Never" }) {
		t.Errorf("crew after the refusals = %+v, %v", crew, err)
	}
	msgs, err := f.agent.MessageList(ctx, protocol.MessageListParams{ThreadID: painter.ID})
	if err != nil || slices.ContainsFunc(msgs.Messages, func(m protocol.Message) bool { return m.Text == "Never" }) {
		t.Errorf("messages after the refusals = %+v, %v", msgs, err)
	}

	// The tools take paths in the workspace.
	if err := os.WriteFile(filepath.Join(f.kirk.WorktreePath, "notes.md"), []byte("# Notes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if text, failed := f.tool(t, "crew_message", map[string]any{"thread_id": painter.ID, "text": "Read this", "attachments": []string{"notes.md"}}); failed {
		t.Fatal(text)
	}
	if got := attachedTo(t, f.vms[1], painter.ID, "Read this"); !slices.Equal(got, []string{"notes.md=# Notes"}) {
		t.Errorf("crew_message sent %q", got)
	}
	if text, failed := f.tool(t, "crew_message", map[string]any{"thread_id": painter.ID, "text": "Never", "attachments": []string{"missing.md"}}); !failed || !strings.Contains(text, "missing.md") {
		t.Errorf("a file that isn't there: %s", text)
	}
	if text, failed := f.tool(t, "crew_spawn", map[string]any{"title": "Reader", "prompt": "Read that", "share_with": painter.ID, "attachments": []string{"notes.md"}}); failed {
		t.Fatal(text)
	}
	var reader string
	eventually(t, 20*time.Second, func() bool {
		crew, err := f.agent.CaptainCrewList(ctx, f.kirk.ID)
		if err != nil {
			return false
		}
		for _, th := range crew.Threads {
			if th.Title == "Reader" {
				reader = th.ID
			}
		}
		_, err = f.vms[1].Store().GetThread(ctx, reader)
		return reader != "" && err == nil
	}, "the reader never started")
	if got := attachedTo(t, f.vms[1], reader, "Read that"); !slices.Equal(got, []string{"notes.md=# Notes"}) {
		t.Errorf("crew_spawn sent %q", got)
	}
}
