// Command rc drives novads with made-up data for the release check. It is
// built in the source of each version, so that its client is that version's app.
package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

var (
	ctx    = context.Background()
	failed bool
)

func fail(format string, a ...any) { failed = true; fmt.Printf("FAIL "+format+"\n", a...) }
func ok(format string, a ...any)   { fmt.Printf("ok   "+format+"\n", a...) }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func wait(what string, d time.Duration, f func() bool) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if f() {
			return true
		}
	}
	fail("timed out: %s", what)
	return false
}

func read(dir string) (*lifecycle.DaemonInfo, string) {
	info, err := lifecycle.ReadDaemonInfo(dir)
	if err != nil {
		panic(err)
	}
	return &info, must(lifecycle.ReadToken(dir + "/ipc-token"))
}

func dial(dir string) *client.Client {
	info, tok := read(dir)
	c := must(client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{HTTPURL: info.HTTPURL, WSURL: info.WSURL, Token: tok,
		Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion}}))
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := c.Connect(cctx); err != nil {
		panic(err)
	}
	return c
}

// chat reads all of a thread, page by page.
func chat(c *client.Client, id string) (msgs []protocol.Message, items map[string]protocol.TurnItem, pages int, err error) {
	items = map[string]protocol.TurnItem{}
	before, seen := "", map[string]bool{}
	for pages < 100 {
		res, err := c.MessageList(ctx, protocol.MessageListParams{ThreadID: id, BeforeID: before, Limit: 20})
		if err != nil {
			return msgs, items, pages, err
		}
		pages++
		for _, it := range res.TurnItems {
			items[it.ID] = it
		}
		var page []protocol.Message
		for _, m := range res.Messages {
			if !seen[m.ID] {
				seen[m.ID] = true
				page = append(page, m)
			}
		}
		msgs = append(page, msgs...)
		if !res.HasMore {
			return msgs, items, pages, nil
		}
		if len(page) == 0 {
			return msgs, items, pages, fmt.Errorf("a page before %q has more, but nothing new", before)
		}
		before = res.Messages[0].ID
	}
	return msgs, items, pages, fmt.Errorf("no end after %d pages", pages)
}

func say(c *client.Client, id, text string) {
	if _, err := c.MessageSend(ctx, protocol.MessageSendParams{ThreadID: id, Text: text}); err != nil {
		fail("send %q: %v", text, err)
		return
	}
	answered(c, id, text)
}

func answered(c *client.Client, id, text string) bool {
	return wait(fmt.Sprintf("the answer to %q in %s", text, id), 30*time.Second, func() bool {
		res, err := c.MessageList(ctx, protocol.MessageListParams{ThreadID: id, Limit: 20})
		if err != nil {
			return false
		}
		i := slices.IndexFunc(res.Messages, func(m protocol.Message) bool {
			return m.Role == protocol.RoleAssistant && strings.HasPrefix(m.Text, "Answer to:") && strings.Contains(m.Text, text)
		})
		if i < 0 {
			return false
		}
		th, err := c.ThreadGet(ctx, id)
		return err == nil && th.ActiveRunID == ""
	})
}

func threads(c *client.Client) []protocol.Thread {
	return must(c.ThreadList(ctx, protocol.ThreadListParams{IncludeArchived: true, IncludeSubagent: true, Limit: 1000})).Threads
}

func newThread(c *client.Client, p protocol.ThreadCreateParams) *protocol.Thread {
	p.ProviderID, p.ModelID = "claude", "claude-sonnet-5-6"
	return must(c.ThreadCreate(ctx, p))
}

func peer(c *client.Client) string {
	for _, h := range must(c.HostList(ctx, protocol.HostListParams{})).Hosts {
		if h.Name == "workshop" {
			return h.ID
		}
	}
	panic("no workshop")
}

func seed(hub, machine, repos string) {
	c, m := dial(hub), dial(machine)
	mi, _ := read(machine)
	pair := must(m.HostPairCreate(ctx, protocol.HostPairCreateParams{Label: "hub", TTLSeconds: 300})) // Its token outlives a restart.
	h, err := c.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, Address: mi.HTTPURL, PairCode: pair.Code})
	if err != nil {
		panic(err)
	}
	must(c.HostConnect(ctx, h.ID))
	alpha := must(c.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Alpha", RootPath: repos + "/alpha"}))
	must(c.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Alpha", RootPath: repos + "/alpha-copy"}))
	beta := must(c.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Beta", RootPath: repos + "/beta"}))
	must(c.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Plain", RootPath: repos + "/plain"}))
	there := must(m.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Alpha", RootPath: repos + "/alpha-there"}))
	must(m.ProjectCreate(ctx, protocol.ProjectCreateParams{Name: "Only there", RootPath: repos + "/beta-there"}))

	long := newThread(c, protocol.ThreadCreateParams{Title: "Long chat", ProjectID: alpha.ID, WorktreeMode: "checkout"})
	for i := range 45 {
		say(c, long.ID, fmt.Sprintf("Long question %d.", i))
	}
	for i, p := range []string{alpha.ID, beta.ID, "", ""} {
		th := newThread(c, protocol.ThreadCreateParams{Title: fmt.Sprintf("Chat %d", i), ProjectID: p, WorktreeMode: map[bool]string{true: "scratch", false: "checkout"}[p == ""]})
		say(c, th.ID, fmt.Sprintf("Question of chat %d.", i))
		if i == 3 {
			must(c.ThreadArchive(ctx, protocol.ThreadToggleParams{ID: th.ID, Value: true}))
		}
	}
	far := newThread(c, protocol.ThreadCreateParams{Title: "Far chat", HostID: h.ID, ProjectID: there.ID, WorktreeMode: "checkout"})
	for i := range 25 {
		say(c, far.ID, fmt.Sprintf("Far question %d.", i))
	}
	for i := range 6 {
		p := protocol.IssueCreateParams{Title: fmt.Sprintf("Issue %d", i), Description: "Made up"}
		if i > 0 {
			p.ProjectID = []string{alpha.ID, beta.ID}[i%2]
		}
		must(c.IssueCreate(ctx, p))
	}
	must(c.MemorySave(ctx, protocol.MemorySaveParams{Scope: "user", File: "made-up.md", Title: "Made up", Body: "A fact."}))
	must(c.AutomationCreate(ctx, protocol.AutomationCreateParams{Name: "Nightly", Prompt: "Nothing", CronExpr: "0 3 * * *", ProjectID: alpha.ID}))
	if failed {
		os.Exit(1)
	}
	ok("made the data")
}

// crew starts a crew thread on the hub and one on the machine, and waits until
// the Captain has heard of both.
func crew(c *client.Client, captain, tag, hostID string, projects ...string) {
	for i, host := range []string{"", hostID} {
		title := fmt.Sprintf("Crew %s %d", tag, i)
		res, err := c.CaptainCrewStart(ctx, protocol.CrewStartParams{ID: "thr_" + uuid.NewString(), CaptainID: captain, Title: title,
			Prompt: "Work of " + title + ".", ProjectID: projects[min(i, len(projects)-1)], HostID: host, WorktreeMode: "scratch", ProviderID: "claude", ModelID: "claude-sonnet-5-6"})
		if err != nil {
			fail("start %s: %v", title, err)
			continue
		}
		if !answered(c, res.Thread.ID, "Work of "+title+".") {
			continue
		}
		wait("the Captain hears of "+title, 30*time.Second, func() bool {
			page, err := c.MessageList(ctx, protocol.MessageListParams{ThreadID: captain, Limit: 20})
			return err == nil && slices.ContainsFunc(page.TurnItems, func(it protocol.TurnItem) bool {
				return it.Kind == protocol.TurnItemKindNotification && strings.Contains(it.InputSummary+it.Title+it.OutputPreview, title)
			})
		})
		list, err := c.CaptainCrewList(ctx, captain)
		if err != nil || !slices.ContainsFunc(list.Threads, func(t protocol.Thread) bool { return t.ID == res.Thread.ID }) {
			fail("%s is not in the crew list (%v)", title, err)
		}
	}
}

// snap prints what the app sees, for a comparison.
func snap(dir string) {
	c := dial(dir)
	hosts := must(c.HostList(ctx, protocol.HostListParams{})).Hosts
	names := map[string]string{}
	for _, h := range hosts {
		names[h.ID] = h.Name
	}
	for _, h := range hosts {
		if h.Name == "workshop" {
			wait("the machine is connected", 20*time.Second, func() bool {
				return slices.ContainsFunc(must(c.HostList(ctx, protocol.HostListParams{})).Hosts, func(x protocol.Host) bool { return x.ID == h.ID && x.Status == protocol.HostStatusOnline })
			})
		}
	}
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	for _, p := range must(c.ProjectList(ctx, protocol.ProjectListParams{IncludeArchived: true})).Projects {
		add("project %s %q %s %s", p.ID, p.Name, p.RootPath, p.RepoIdentity)
	}
	for _, th := range threads(c) {
		msgs, items, _, err := chat(c, th.ID)
		if err != nil {
			fail("read %q: %v", th.Title, err)
		}
		sum := sha256.New()
		for _, m := range msgs {
			fmt.Fprintln(sum, m.ID, m.Role, m.Status, m.Text)
		}
		for _, id := range slices.Sorted(keys(items)) {
			fmt.Fprintln(sum, id, items[id].Kind, items[id].Title, items[id].OutputPreview)
		}
		add("thread %s %q kind=%s project=%s captain=%s archived=%v status=%s messages=%d rows=%d %x", th.ID, th.Title, th.Kind, th.ProjectID, th.CaptainID, th.Archived, th.Status, len(msgs), len(items), sum.Sum(nil)[:6])
		if th.Kind == protocol.ThreadKindCaptain {
			for _, m := range must(c.CaptainCrewList(ctx, th.ID)).Threads {
				add("crew %s of %s %q", m.ID, th.ID, m.Title)
			}
		}
	}
	for _, i := range must(c.IssueList(ctx, protocol.IssueListParams{IncludeArchived: true})).Issues {
		add("issue %s %q project=%s state=%s", i.ID, i.Title, i.ProjectID, i.StateID)
	}
	for _, m := range must(c.MemoryList(ctx, protocol.MemoryListParams{})).Topics {
		add("memory %s %q", m.ID, m.Title)
	}
	for _, a := range must(c.AutomationList(ctx, protocol.AutomationListParams{})).Automations {
		add("automation %s %q", a.ID, a.Name)
	}
	slices.Sort(out)
	fmt.Println(strings.Join(out, "\n"))
}

// captain makes a Captain on the hub itself, whose novad is stopped. The user has
// one from before they had to run in a sandbox, and the app makes no more.
func captain(dir string) {
	st, err := store.Open(ctx, store.Options{DataDir: dir})
	if err != nil {
		panic(err)
	}
	defer func() { _ = st.Close() }()
	project := ""
	for _, p := range must(st.ListProjects(ctx, false)) {
		if strings.HasSuffix(p.RootPath, "/alpha") {
			project = p.ID
		}
	}
	must(st.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Kirk", ProjectID: project, WorktreeMode: "checkout", ProviderID: "claude", ModelID: "claude-sonnet-5-6"}))
}

func firstCrew(dir string) {
	c := dial(dir)
	byTitle := map[string]protocol.Thread{}
	for _, th := range threads(c) {
		byTitle[th.Title] = th
	}
	kirk := byTitle["Kirk"]
	must(c.HostConnect(ctx, peer(c)))
	say(c, kirk.ID, "Hello Captain.")
	crew(c, kirk.ID, "seed", peer(c), kirk.ProjectID, byTitle["Far chat"].ProjectID)
}

func keys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// appCopy checks the copy of chats that the app keeps of a hub elsewhere, in file.
// "fill" pages through both chats, as a user who scrolls up, "latest" opens them
// at their end, and "offline" asks no hub. The copy has to have all of them after.
func appCopy(dir, file, how string) {
	c := dial(dir)
	cc := must(client.OpenClientCache(ctx, file))
	defer func() { _ = cc.Close() }()
	for _, th := range threads(c) {
		if th.Title != "Long chat" && th.Title != "Far chat" {
			continue
		}
		before := ""
		for how != "offline" {
			p := protocol.MessageListParams{ThreadID: th.ID, BeforeID: before, Limit: 20}
			res := must(c.MessageList(ctx, p))
			if err := cc.SaveThreadHistory(ctx, "hub", p, *res); err != nil {
				fail("save a page of %q: %v", th.Title, err)
			}
			if how == "latest" || !res.HasMore || len(res.Messages) == 0 {
				break
			}
			before = res.Messages[0].ID
		}
		have, rows := map[string]bool{}, map[string]bool{}
		before = ""
		for range 100 {
			res, there := cc.LoadThreadHistory(ctx, "hub", protocol.MessageListParams{ThreadID: th.ID, BeforeID: before, Limit: 20})
			if !there || len(res.Messages) == 0 {
				break
			}
			for _, m := range res.Messages {
				have[m.ID] = true
			}
			for _, it := range res.TurnItems {
				rows[it.ID] = true
			}
			if before = res.Messages[0].ID; !res.HasMore {
				break
			}
		}
		msgs, items, _, err := chat(c, th.ID)
		if err != nil || len(have) != len(msgs) || len(rows) != len(items) {
			fail("the app's own copy of %q (%s) has %d of %d messages and %d of %d rows (%v)", th.Title, how, len(have), len(msgs), len(rows), len(items), err)
		} else {
			ok("the app's own copy of %q (%s) has all %d messages and %d rows", th.Title, how, len(have), len(rows))
		}
	}
}

// list prints what the lists show and how long each took.
func list(dir string) {
	c := dial(dir)
	for range 3 {
		start := time.Now()
		all := threads(c)
		took := time.Since(start)
		start = time.Now()
		captains, err := c.CaptainList(ctx)
		n := 0
		if err == nil {
			n = len(captains.Captains)
		}
		far := slices.ContainsFunc(all, func(t protocol.Thread) bool { return t.Title == "Far chat" })
		crew := slices.ContainsFunc(all, func(t protocol.Thread) bool { return t.Title == "Crew seed 1" })
		text := fmt.Sprintf("%d threads in %.1fs, the machine's chat %v, its crew %v, %d Captains in %.1fs (%v)", len(all), took.Seconds(), far, crew, n, time.Since(start).Seconds(), err)
		if !far || !crew || n != 1 || err != nil {
			fail("%s", text)
		} else {
			ok("%s", text)
		}
	}
}

// use does with the seeded data what a user does first after an update.
func use(dir, tag string) {
	c := dial(dir)
	host := peer(c)
	if h, err := c.HostConnect(ctx, host); err != nil || h.Status != protocol.HostStatusOnline {
		fail("connect to the machine: %+v, %v", h, err)
	} else {
		ok("the machine is connected, version %s", cmp.Or(h.Version, "?"))
	}
	byTitle := map[string]protocol.Thread{}
	for _, th := range threads(c) {
		byTitle[th.Title] = th
	}
	for _, title := range []string{"Long chat", "Far chat"} {
		th, there := byTitle[title]
		if !there {
			fail("%q is not listed", title)
			continue
		}
		msgs, items, pages, err := chat(c, th.ID)
		if want := map[string]int{"Long chat": 90, "Far chat": 50}[title]; err != nil || len(msgs) < want || len(items) < want/2 || pages < want/20 {
			fail("page through %q: %d messages, %d rows, %d pages, %v", title, len(msgs), len(items), pages, err)
		} else {
			ok("paged through %q: %d messages, %d rows, %d pages", title, len(msgs), len(items), pages)
		}
		say(c, th.ID, "After the update "+tag+".")
	}
	kirk, there := byTitle["Kirk"]
	if !there {
		fail("the Captain is not listed")
	} else {
		say(c, kirk.ID, "Hello again "+tag+".")
		crew(c, kirk.ID, tag, host, kirk.ProjectID, byTitle["Far chat"].ProjectID)
	}
	projects := must(c.ProjectList(ctx, protocol.ProjectListParams{})).Projects
	i := must(c.IssueCreate(ctx, protocol.IssueCreateParams{Title: "Issue " + tag, ProjectID: projects[0].ID}))
	if got, err := c.IssueGet(ctx, i.ID); err != nil || got.Title != i.Title {
		fail("a new issue: %+v, %v", got, err)
	}
	if !failed {
		ok("sent messages, started crew on both machines, made an issue")
	}
}

func main() {
	defer func() {
		if r := recover(); r != nil {
			fail("%v", r)
		}
		if failed {
			os.Exit(1)
		}
	}()
	a := os.Args[1:]
	switch a[0] {
	case "seed":
		seed(a[1], a[2], a[3])
	case "captain":
		captain(a[1])
	case "crew":
		firstCrew(a[1])
	case "snap":
		snap(a[1])
	case "copy":
		appCopy(a[1], a[2], a[3])
	case "list":
		list(a[1])
	case "use":
		use(a[1], a[2])
	case "hosts":
		b, _ := json.Marshal(must(dial(a[1]).HostList(ctx, protocol.HostListParams{})).Hosts)
		fmt.Println(string(b))
	}
}
