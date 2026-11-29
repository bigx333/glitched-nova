package panes

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
)

// --- PaneSetup (Project setup scripts, execution log, Run Setup again) ---

type setupPaneState struct {
	loaded  bool
	loading bool
	running bool
	errMsg  string
	setup   protocol.ProjectSetup
}

func (m *Manager) setupStateFor(key string) *setupPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.setups[key]; ok {
		return s
	}
	s := &setupPaneState{}
	m.setups[key] = s
	return s
}

// SetSetupInfo populates a PaneSetup tab directly (useful for tests and instant updates).
func (m *Manager) SetSetupInfo(threadID, tabID string, setup protocol.ProjectSetup) {
	ss := m.setupStateFor(paneKey(threadID, tabID))
	ss.setup = setup
	ss.loaded = true
	ss.loading = false
	ss.errMsg = ""
}

func (m *Manager) loadSetupInfo(st *state.AppState, ss *setupPaneState, threadID string) {
	if ss.loading {
		return
	}
	pr := projectForThread(st, threadID)
	if pr != nil && pr.Setup != nil {
		ss.setup = *pr.Setup
	}
	ss.loading = true
	ss.errMsg = ""
	backend := st.Backend
	var projID string
	if pr != nil {
		projID = pr.ID
	}

	go func() {
		var fetched protocol.ProjectSetup
		var loadErr error
		if backend != nil && projID != "" {
			err := backend.Call(context.Background(), protocol.MethodProjectSetupGet, protocol.IDParams{ID: projID}, &fetched)
			if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
				loadErr = err
			}
		}
		m.postUI(st, func() {
			ss.loading = false
			ss.loaded = true
			if loadErr != nil {
				ss.errMsg = loadErr.Error()
				return
			}
			if fetched.ProjectID != "" || len(fetched.Hooks) > 0 || fetched.InstallScript != "" || fetched.LastLog != "" {
				ss.setup = fetched
			}
		})
	}()
}

func (m *Manager) runSetupAgain(st *state.AppState, ss *setupPaneState, threadID string) {
	if ss.running {
		return
	}
	pr := projectForThread(st, threadID)
	projID := ss.setup.ProjectID
	if projID == "" && pr != nil {
		projID = pr.ID
	}
	worktree := workspaceRootForThread(st, threadID)
	ss.running = true
	ss.setup.LastStatus = "running"
	ss.errMsg = ""
	backend := st.Backend

	go func() {
		var res protocol.ProjectSetup
		var runErr error
		if backend != nil && projID != "" {
			runErr = backend.Call(context.Background(), protocol.MethodProjectSetupRun, protocol.ProjectSetupRunParams{
				ProjectID:    projID,
				WorktreePath: worktree,
			}, &res)
		} else {
			runErr = state.ErrBackendUnavailable
		}
		m.postUI(st, func() {
			ss.running = false
			if runErr != nil {
				ss.setup.LastStatus = "failed"
				ss.errMsg = runErr.Error()
				st.PushToast(state.ToastError, "Setup run failed", runErr.Error())
				return
			}
			if res.ProjectID != "" || res.LastLog != "" || res.LastStatus != "" {
				ss.setup = res
			} else {
				ss.setup.LastStatus = "succeeded"
			}
			st.PushToast(state.ToastSuccess, "Setup completed", "Project setup finished.")
		})
	}()
}

func (m *Manager) renderSetup(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	p := theme.Current(c)
	key := paneKey(threadID, tab.ID)
	ss := m.setupStateFor(key)
	scroll := m.scrollFor(key)

	if !ss.loaded && !ss.loading {
		m.loadSetupInfo(st, ss, threadID)
	}

	root := ui.Column(c.Key("pane-setup-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		paneToolbar(c, "setup-bar-"+key, func() {
			theme.Icon(c, "wrench.and.screwdriver", 13, p.Accent)
			ui.Text(c, "Project Setup").FontSize(12).Bold().TextColor(p.Text).SingleLine()

			status := ss.setup.LastStatus
			if status == "" {
				status = "idle"
			}
			sfg, sbg := setupStatusColors(p, status)
			theme.Badge(c, status, sfg, sbg)

			ui.Spacer(c)

			runBtn := compactButton(c, "setup-run-"+key, "play", "Run Setup again", true)
			if ss.running {
				runBtn.Disabled(true)
			}
			runBtn.OnClick(func() {
				m.runSetupAgain(st, ss, threadID)
			})
		})
		theme.Divider(c)

		if ss.errMsg != "" {
			ui.Row(c).FillWidth().Padding(6, 12).Background(p.DangerSoft).Children(func() {
				ui.Text(c, ss.errMsg).FontSize(12).TextColor(p.Danger)
			})
		}

		ui.Scroll(c.Key("setup-scroll-" + key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(12).
			Gap(12).
			Children(func() {
				// Setup scripts & hooks card
				ui.Column(c.Key("setup-scripts-" + key)).
					FillWidth().
					Radius(theme.PanelRadius).
					Background(p.Surface).
					Border(1, p.BorderSubtle).
					Padding(4, 0, 10, 0).
					Children(func() {
						theme.SectionHeader(c, "SETUP SCRIPTS", func() {
							if ss.setup.Version > 0 {
								theme.Badge(c, fmt.Sprintf("v%d", ss.setup.Version), p.TextMuted, p.Panel)
							}
						})
						if len(ss.setup.Hooks) == 0 && ss.setup.InstallScript == "" && ss.setup.RunScript == "" {
							ui.Row(c).Padding(6, 12).Children(func() {
								ui.Text(c, "No setup scripts configured for this project.").FontSize(12).TextColor(p.TextMuted)
							})
						}
						for i, hook := range ss.setup.Hooks {
							ui.Column(c.Key(fmt.Sprintf("setup-hook-%s-%d", key, i))).
								FillWidth().
								Padding(6, 12).
								Gap(3).
								Children(func() {
									ui.Text(c, hook.Name).FontSize(12).Bold().TextColor(p.Text)
									ui.Row(c).FillWidth().Padding(6, 8).Radius(6).Background(p.CodeBg).Border(1, p.BorderSubtle).Children(func() {
										ui.Text(c, hook.Command).Font("monospace").FontSize(11.5).TextColor(p.TextSecondary)
									})
								})
						}
						if ss.setup.InstallScript != "" {
							ui.Column(c).FillWidth().Padding(6, 12).Gap(3).Children(func() {
								ui.Text(c, "Install Script").FontSize(12).Bold().TextColor(p.Text)
								ui.Row(c).FillWidth().Padding(6, 8).Radius(6).Background(p.CodeBg).Border(1, p.BorderSubtle).Children(func() {
									ui.Text(c, ss.setup.InstallScript).Font("monospace").FontSize(11.5).TextColor(p.TextSecondary)
								})
							})
						}
						if ss.setup.RunScript != "" {
							ui.Column(c).FillWidth().Padding(6, 12).Gap(3).Children(func() {
								ui.Text(c, "Dev Run Script").FontSize(12).Bold().TextColor(p.Text)
								ui.Row(c).FillWidth().Padding(6, 8).Radius(6).Background(p.CodeBg).Border(1, p.BorderSubtle).Children(func() {
									ui.Text(c, ss.setup.RunScript).Font("monospace").FontSize(11.5).TextColor(p.TextSecondary)
								})
							})
						}
					})

				// Live execution log output card
				ui.Column(c.Key("setup-log-" + key)).
					FillWidth().
					Radius(theme.PanelRadius).
					Background(p.Surface).
					Border(1, p.BorderSubtle).
					Padding(4, 0, 10, 0).
					Children(func() {
						theme.SectionHeader(c, "EXECUTION LOG", func() {
							if ss.running {
								theme.Spinner(c, 12, p.Accent)
							}
						})
						logText := ss.setup.LastLog
						if strings.TrimSpace(logText) == "" {
							logText = "No setup execution output recorded yet."
						}
						ui.Column(c).
							FillWidth().
							Padding(8, 12).
							Margin(4, 10, 0, 10).
							Radius(6).
							Background(p.CodeBg).
							Border(1, p.BorderSubtle).
							Children(func() {
								ui.Text(c, logText).Font("monospace").FontSize(11.5).TextColor(p.Text)
							})
					})
			})
	})

	return root
}

func setupStatusColors(p theme.Palette, status string) (fg, bg ui.Color) {
	switch status {
	case "succeeded":
		return p.Success, p.SuccessSoft
	case "running":
		return p.Accent, p.AccentSoft
	case "failed":
		return p.Danger, p.DangerSoft
	default:
		return p.TextMuted, p.SurfaceHover
	}
}

// --- Shared state for aux panes (Task, SideThread, PR, Issue, CaptainIssues) ---

type auxPaneState struct {
	draftMessage string
	draftInput   ui.Handle
}

func (m *Manager) auxStateFor(key string) *auxPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.auxPanes[key]; ok {
		return s
	}
	s := &auxPaneState{}
	m.auxPanes[key] = s
	return s
}

// --- PaneTask & PaneSideThread ---

func (m *Manager) renderTask(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	return m.renderNestedThreadPane(c, st, threadID, tab, "Subagent Task", "sparkles")
}

func (m *Manager) renderSideThread(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	return m.renderNestedThreadPane(c, st, threadID, tab, "Side Thread", "bubble.left.and.bubble.right")
}

func (m *Manager) renderNestedThreadPane(c *ui.Context, st *state.AppState, parentThreadID string, tab state.PaneTab, defaultLabel, iconName string) ui.Element {
	p := theme.Current(c)
	key := paneKey(parentThreadID, tab.ID)
	aux := m.auxStateFor(key)
	scroll := m.scrollFor(key)

	targetID := tab.ResourceID
	var th *protocol.Thread
	if targetID != "" {
		th, _ = st.FindThread(targetID)
	}
	if th == nil {
		// Fall back to first child/side thread of parentThreadID if ResourceID wasn't set.
		for i := range st.Threads {
			if st.Threads[i].ParentThreadID == parentThreadID {
				th = &st.Threads[i]
				targetID = th.ID
				break
			}
		}
	}

	title := tab.Title
	if th != nil && th.Title != "" {
		title = th.Title
	}
	if title == "" {
		title = defaultLabel
	}

	root := ui.Column(c.Key("pane-nested-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		paneToolbar(c, "nested-bar-"+key, func() {
			theme.Icon(c, iconName, 13, p.Accent)
			ui.Text(c, title).FontSize(12).Bold().TextColor(p.Text).Grow(1).SingleLine()
			if th != nil {
				fg, bg := threadStatusColors(p, th.Status)
				theme.Badge(c, string(th.Status), fg, bg)
			}
			if targetID != "" {
				compactButton(c, "nested-open-full-"+key, "arrow.up.right.square", "Open as Tab", false).
					OnClick(func() {
						st.OpenOrFocusThread(targetID)
					})
			}
		})
		theme.Divider(c)

		if targetID == "" {
			theme.EmptyState(c, iconName, defaultLabel, "No nested thread selected yet.", nil)
			return
		}

		msgs := st.MessagesFor(targetID)
		items := st.TurnItemsFor(targetID)

		ui.Scroll(c.Key("nested-scroll-" + key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(12).
			Gap(10).
			Children(func() {
				if len(msgs) == 0 && len(items) == 0 {
					theme.EmptyState(c, iconName, title, "No messages in this nested conversation yet.", nil)
					return
				}
				for _, msg := range msgs {
					isUser := msg.Role == protocol.RoleUser
					bg := p.Surface
					roleLabel := "Assistant"
					if isUser {
						bg = p.AccentSoft
						roleLabel = "User"
					}
					ui.Column(c.Key("nmsg-" + key + "-" + msg.ID)).
						FillWidth().
						Padding(8, 10).
						Gap(4).
						Radius(theme.ControlRadius).
						Background(bg).
						Border(1, p.BorderSubtle).
						Children(func() {
							ui.Text(c, roleLabel).FontSize(10.5).Bold().TextColor(p.TextMuted)
							if isUser {
								ui.Text(c, msg.Text).FontSize(12.5).TextColor(p.Text)
							} else {
								markdown.View(c.Key("nmsg-md-"+key+"-"+msg.ID), msg.Text, &m.mdOpts).FillWidth()
							}
						})
				}
				if len(items) > 0 {
					ui.Column(c.Key("nitems-" + key)).
						FillWidth().
						Gap(4).
						Children(func() {
							ui.Text(c, "TOOL ACTIVITY").FontSize(10.5).Bold().TextColor(p.TextMuted)
							for _, it := range items {
								ui.Row(c.Key("nit-"+key+"-"+it.ID)).
									FillWidth().
									Padding(5, 8).
									Radius(6).
									Background(p.Surface).
									Border(1, p.BorderSubtle).
									AlignItems(ui.Center).
									Gap(6).
									Children(func() {
										theme.Icon(c, "bolt", 11, p.Accent)
										lbl := it.Title
										if lbl == "" {
											lbl = it.ToolName
										}
										ui.Text(c, lbl).FontSize(11.5).TextColor(p.Text).Grow(1).SingleLine()
										theme.Badge(c, string(it.Phase), p.TextMuted, p.Panel)
									})
							}
						})
				}
			})

		// Compact follow-up composer footer
		theme.Divider(c)
		ui.Row(c.Key("nested-comp-" + key)).
			FillWidth().
			Padding(8, 10).
			Gap(6).
			AlignItems(ui.Center).
			Background(p.Surface).
			Shrink(0).
			Children(func() {
				inp := ui.TextInput(c.Key("nested-in-"+key), &aux.draftMessage).
					Bind(&aux.draftInput).
					Placeholder("Message " + title + "...").
					Grow(1)
				sendFn := func() {
					txt := strings.TrimSpace(aux.draftMessage)
					if txt == "" {
						return
					}
					aux.draftMessage = ""
					m.sendReviewComment(st, targetID, txt)
				}
				inp.OnSubmit(sendFn)
				compactButton(c, "nested-send-"+key, "paperplane", "Send", true).OnClick(sendFn)
			})
	})

	return root
}

// --- PanePR (Compact inline Pull Request viewer) ---

func (m *Manager) renderPR(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	p := theme.Current(c)
	key := paneKey(threadID, tab.ID)
	scroll := m.scrollFor(key)

	var pr *protocol.PullRequest
	for i := range st.Pulls {
		if tab.ResourceID != "" && st.Pulls[i].ID == tab.ResourceID {
			pr = &st.Pulls[i]
			break
		}
	}
	if pr == nil {
		for i := range st.Pulls {
			if st.Pulls[i].LinkedThreadID == threadID {
				pr = &st.Pulls[i]
				break
			}
		}
	}
	if pr == nil && len(st.Pulls) > 0 {
		pr = &st.Pulls[0]
	}

	root := ui.Column(c.Key("pane-pr-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		paneToolbar(c, "pr-bar-"+key, func() {
			theme.Icon(c, "arrow.triangle.pull", 13, p.Accent)
			hdr := "Pull Request"
			if pr != nil {
				hdr = fmt.Sprintf("#%d · %s", pr.Number, pr.Title)
			}
			ui.Text(c, hdr).FontSize(12).Bold().TextColor(p.Text).Grow(1).SingleLine()

			if pr != nil {
				if pr.URL != "" {
					theme.IconButton(c.Key("pr-gh-"+key), "arrow.up.right.square", "Open on GitHub", false).
						OnClick(func() {
							c.OpenURL(pr.URL)
						})
				}
				prID := pr.ID
				compactButton(c, "pr-full-"+key, "arrow.up.left.and.arrow.down.right", "Open Full Page", true).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: prID})
					})
			}
		})
		theme.Divider(c)

		if pr == nil {
			theme.EmptyState(c, "arrow.triangle.pull", "No Pull Request linked", "Create or link a pull request for this thread to inspect it inline.", func() {
				compactButton(c, "pr-open-list-"+key, "arrow.triangle.pull", "View All Pull Requests", false).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RoutePulls})
					})
			})
			return
		}

		ui.Scroll(c.Key("pr-scroll-" + key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(14).
			Gap(12).
			Children(func() {
				// Metadata strip
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
					theme.Pill(c, "arrow.triangle.pull", string(pr.State), pullStateColor(p, pr.State), pullStateBg(p, pr.State))
					if pr.HeadBranch != "" && pr.BaseBranch != "" {
						theme.Pill(c, "", pr.HeadBranch+" → "+pr.BaseBranch, p.TextSecondary, p.Surface)
					}
					theme.Badge(c, fmt.Sprintf("+%d", pr.Additions), p.DiffAdd, p.DiffAddBg)
					theme.Badge(c, fmt.Sprintf("-%d", pr.Deletions), p.DiffDel, p.DiffDelBg)
					if pr.Author != "" {
						theme.Pill(c, "person.crop.circle", pr.Author, p.TextMuted, p.Surface)
					}
				})

				// CI Checks compact rows
				if len(pr.Checks) > 0 {
					ui.Column(c).
						FillWidth().
						Radius(theme.PanelRadius).
						Background(p.Surface).
						Border(1, p.BorderSubtle).
						Padding(4, 0, 8, 0).
						Children(func() {
							theme.SectionHeader(c, "CI CHECKS", func() {
								theme.Badge(c, fmt.Sprintf("%d", len(pr.Checks)), p.TextMuted, p.Panel)
							})
							for i, chk := range pr.Checks {
								fg, bg := p.TextMuted, p.Panel
								switch chk.Conclusion {
								case "success":
									fg, bg = p.Success, p.SuccessSoft
								case "failure":
									fg, bg = p.Danger, p.DangerSoft
								default:
									if chk.Status == "in_progress" {
										fg, bg = p.Warning, p.WarningSoft
									}
								}
								ui.Row(c.Key(fmt.Sprintf("pr-chk-%s-%d", key, i))).
									FillWidth().
									Padding(4, 10).
									AlignItems(ui.Center).
									Gap(8).
									Children(func() {
										ui.Text(c, chk.Name).FontSize(12).TextColor(p.Text).Grow(1).SingleLine()
										val := chk.Conclusion
										if val == "" {
											val = chk.Status
										}
										theme.Badge(c, val, fg, bg)
									})
							}
						})
				}

				// PR Description / Guide
				body := pr.Body
				if body == "" {
					body = pr.GuideSummary
				}
				if body != "" {
					ui.Column(c).
						FillWidth().
						Padding(10, 12).
						Radius(theme.PanelRadius).
						Background(p.Surface).
						Border(1, p.BorderSubtle).
						Children(func() {
							markdown.View(c.Key("pr-md-"+key), body, &m.mdOpts).FillWidth()
						})
				}
			})
	})

	return root
}

// --- PaneIssue (Compact inline Issue viewer) ---

func (m *Manager) renderIssue(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	p := theme.Current(c)
	key := paneKey(threadID, tab.ID)
	scroll := m.scrollFor(key)

	var issue *protocol.Issue
	for i := range st.Issues {
		if tab.ResourceID != "" && (st.Issues[i].ID == tab.ResourceID || st.Issues[i].Code == tab.ResourceID) {
			issue = &st.Issues[i]
			break
		}
	}
	if issue == nil {
		for i := range st.Issues {
			for _, lt := range st.Issues[i].LinkedThreadIDs {
				if lt == threadID {
					issue = &st.Issues[i]
					break
				}
			}
			if issue != nil {
				break
			}
		}
	}
	if issue == nil && len(st.Issues) > 0 {
		issue = &st.Issues[0]
	}

	root := ui.Column(c.Key("pane-issue-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		paneToolbar(c, "issue-bar-"+key, func() {
			theme.Icon(c, "circle.inset.filled", 13, p.Accent)
			hdr := "Issue"
			if issue != nil {
				hdr = issue.Code + " · " + issue.Title
			}
			ui.Text(c, hdr).FontSize(12).Bold().TextColor(p.Text).Grow(1).SingleLine()

			if issue != nil {
				issueID := issue.ID
				compactButton(c, "issue-full-"+key, "arrow.up.left.and.arrow.down.right", "Open Full Page", true).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: issueID})
					})
			}
		})
		theme.Divider(c)

		if issue == nil {
			theme.EmptyState(c, "circle.inset.filled", "No Issue linked", "Link an issue to this thread to view and track it inline.", func() {
				compactButton(c, "issue-open-all-"+key, "circle.inset.filled", "Open Issues", false).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteIssues})
					})
			})
			return
		}

		stateName := issueStateName(st, issue.StateID)

		ui.Scroll(c.Key("issue-scroll-" + key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(14).
			Gap(12).
			Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
					theme.Pill(c, "circle.inset.filled", stateName, p.Accent, p.AccentSoft)
					theme.Pill(c, "", priorityLabel(issue.Priority), p.TextSecondary, p.Surface)
					if issue.Assignee != "" {
						theme.Pill(c, "person.crop.circle", issue.Assignee, p.TextMuted, p.Surface)
					}
				})

				if issue.Description != "" {
					ui.Column(c).
						FillWidth().
						Padding(10, 12).
						Radius(theme.PanelRadius).
						Background(p.Surface).
						Border(1, p.BorderSubtle).
						Children(func() {
							markdown.View(c.Key("issue-md-"+key), issue.Description, &m.mdOpts).FillWidth()
						})
				} else {
					ui.Text(c, "No description provided.").FontSize(12).TextColor(p.TextMuted)
				}
			})
	})

	return root
}

// --- PaneCaptainIssues (Captain's inline issues list) ---

func (m *Manager) renderCaptainIssues(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, leafID string, _ bool) ui.Element {
	p := theme.Current(c)
	key := paneKey(threadID, tab.ID)
	scroll := m.scrollFor(key)

	captainID := tab.ResourceID
	if captainID == "" {
		captainID = threadID
	}

	var list []protocol.Issue
	for _, is := range st.Issues {
		if is.CaptainID == captainID {
			list = append(list, is)
		}
	}
	if len(list) == 0 {
		list = st.Issues
	}

	root := ui.Column(c.Key("pane-cap-issues-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		paneToolbar(c, "cap-iss-bar-"+key, func() {
			theme.Icon(c, "circle.inset.filled", 13, p.Accent)
			ui.Text(c, "Captain Issues").FontSize(12).Bold().TextColor(p.Text).SingleLine()
			theme.Badge(c, fmt.Sprintf("%d", len(list)), p.TextSecondary, p.Panel)
			ui.Spacer(c)
			compactButton(c, "cap-iss-full-"+key, "arrow.up.left.and.arrow.down.right", "Open Full Page", true).
				OnClick(func() {
					st.Navigate(state.Route{Kind: state.RouteIssues})
				})
		})
		theme.Divider(c)

		if len(list) == 0 {
			theme.EmptyState(c, "circle.inset.filled", "No Captain issues", "Issues assigned to this Captain appear here.", nil)
			return
		}

		ui.Scroll(c.Key("cap-iss-scroll-" + key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(8).
			Gap(4).
			Children(func() {
				for _, item := range list {
					is := item
					row := ui.Row(c.Key("cap-is-" + key + "-" + is.ID)).
						FillWidth().
						Padding(7, 10).
						AlignItems(ui.Center).
						Gap(8).
						Radius(theme.ControlRadius).
						Background(p.Surface).
						Border(1, p.BorderSubtle)
					if row.Hovered() {
						row.Background(p.SurfaceHover)
					}
					row.OnClick(func() {
						st.OpenPaneTab(threadID, leafID, state.PaneTab{
							Kind:       state.PaneIssue,
							Title:      is.Code,
							ResourceID: is.ID,
							Closable:   true,
						})
					})
					row.Children(func() {
						theme.Icon(c, "circle.inset.filled", 12, p.Accent)
						ui.Text(c, is.Code).Font("monospace").FontSize(11.5).TextColor(p.TextMuted).SingleLine()
						ui.Text(c, is.Title).FontSize(12.5).TextColor(p.Text).Grow(1).SingleLine()
						theme.Badge(c, issueStateName(st, is.StateID), p.TextSecondary, p.Panel)
					})
				}
			})
	})

	return root
}

func issueStateName(st *state.AppState, stateID string) string {
	for _, s := range st.IssueStates {
		if s.ID == stateID {
			return s.Name
		}
	}
	if stateID != "" {
		return stateID
	}
	return "Open"
}

func priorityLabel(p protocol.IssuePriority) string {
	switch p {
	case protocol.IssuePriorityUrgent:
		return "Urgent"
	case protocol.IssuePriorityHigh:
		return "High"
	case protocol.IssuePriorityMedium:
		return "Medium"
	case protocol.IssuePriorityLow:
		return "Low"
	default:
		return "No priority"
	}
}
