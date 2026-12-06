package panes

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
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
			theme.Icon(c, "wrench.and.screwdriver", theme.IconControl, p.TextMuted)
			theme.Label(c, theme.BodyStrong, "Project Setup", p.Text).SingleLine()

			status := ss.setup.LastStatus
			if status == "" {
				status = "idle"
			}
			theme.TonalChip(c, setupStatusTone(status), status)

			ui.Spacer(c)

			runBtn := paneButton(c, "setup-run-"+key, theme.ButtonPrimary, "play", "Run Setup again", false)
			if ss.running {
				runBtn.Disabled(true)
			}
			runBtn.OnClick(func() {
				m.runSetupAgain(st, ss, threadID)
			})
		})
		theme.Divider(c)

		if ss.errMsg != "" {
			ui.Row(c).FillWidth().Padding(theme.Space6, theme.Space12).Background(p.DangerSoft).Children(func() {
				theme.Label(c, theme.Small, ss.errMsg, p.DangerInk)
			})
		}

		ui.Scroll(c.Key("setup-scroll-"+key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(theme.Space12, theme.Space8).
			Gap(theme.Space12).
			Children(func() {
				// Setup scripts & hooks card
				ui.Column(c.Key("setup-scripts-" + key)).FillWidth().
					Gap(theme.Space2).
					Children(func() {
						version := ""
						if ss.setup.Version > 0 {
							version = fmt.Sprintf("v%d", ss.setup.Version)
						}
						theme.SectionLabel(c, theme.SectionLabelSpec{Title: "Setup scripts", Count: version})
						if len(ss.setup.Hooks) == 0 && ss.setup.InstallScript == "" && ss.setup.RunScript == "" {
							theme.Label(c, theme.Small, "No setup scripts configured for this project.", p.TextMuted).Padding(0, theme.Space8)
						}
						for i, hook := range ss.setup.Hooks {
							ui.Column(c.Key(fmt.Sprintf("setup-hook-%s-%d", key, i))).
								FillWidth().
								Padding(theme.Space4, theme.Space8).
								Gap(theme.Space4).
								Children(func() {
									theme.Label(c, theme.BodyStrong, hook.Name, p.Text)
									commandWell(c, hook.Command)
								})
						}
						if ss.setup.InstallScript != "" {
							ui.Column(c).FillWidth().Padding(theme.Space4, theme.Space8).Gap(theme.Space4).Children(func() {
								theme.Label(c, theme.BodyStrong, "Install script", p.Text)
								commandWell(c, ss.setup.InstallScript)
							})
						}
						if ss.setup.RunScript != "" {
							ui.Column(c).FillWidth().Padding(theme.Space4, theme.Space8).Gap(theme.Space4).Children(func() {
								theme.Label(c, theme.BodyStrong, "Dev run script", p.Text)
								commandWell(c, ss.setup.RunScript)
							})
						}
					})

				theme.Divider(c)
				ui.Column(c.Key("setup-log-" + key)).FillWidth().
					Gap(theme.Space2).
					Children(func() {
						theme.SectionHeader(c, "Execution log", func() {
							if ss.running {
								theme.Spinner(c, 12, p.Accent)
							}
						})
						logText := ss.setup.LastLog
						if strings.TrimSpace(logText) == "" {
							logText = "No setup execution output recorded yet."
						}
						ui.Box(c).FillWidth().Padding(0, theme.Space8).Children(func() {
							commandWell(c, logText)
						})
					})
			})
	})

	return root
}

func setupStatusTone(status string) theme.Tone {
	switch status {
	case "succeeded":
		return theme.ToneSuccess
	case "running":
		return theme.ToneAccent
	case "failed":
		return theme.ToneDanger
	}
	return theme.ToneNeutral
}

// commandWell shows a command or log in monospace on the code surface.
func commandWell(c *ui.Context, text string) ui.Element {
	p := theme.Current(c)
	return ui.Column(c).FillWidth().Padding(theme.Space6, theme.Space8).Radius(theme.ControlRadius).Background(p.CodeBg).Children(func() {
		theme.Label(c, theme.Mono, text, p.TextSecondary)
	})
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
			theme.Icon(c, iconName, theme.IconControl, p.TextMuted)
			theme.Label(c, theme.BodyStrong, title, p.Text).Grow(1).SingleLine()
			if th != nil {
				theme.TonalChip(c, threadStatusTone(th.Status), string(th.Status))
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

		ui.Scroll(c.Key("nested-scroll-"+key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(theme.Space12, theme.Space16).
			Gap(10).
			Children(func() {
				if len(msgs) == 0 && len(items) == 0 {
					theme.EmptyState(c, iconName, title, "No messages in this nested conversation yet.", nil)
					return
				}
				for _, msg := range msgs {
					if msg.Role == protocol.RoleUser {
						ui.Column(c.Key("nmsg-" + key + "-" + msg.ID)).
							FillWidth().
							AlignItems(ui.End).
							Children(func() {
								ui.Column(c).
									MaxWidthPercent(80).
									Padding(theme.Space8, theme.Space12).
									Radius(theme.CardRadius).
									Background(p.Card).
									Children(func() {
										theme.Label(c, theme.Body, msg.Text, p.Text)
									})
							})
					} else {
						ui.Column(c.Key("nmsg-"+key+"-"+msg.ID)).
							FillWidth().
							Padding(theme.Space4, 0).
							Children(func() {
								markdown.View(c.Key("nmsg-md-"+key+"-"+msg.ID), msg.Text, &m.mdOpts).FillWidth()
							})
					}
				}
				if len(items) > 0 {
					ui.Column(c.Key("nitems-" + key)).
						FillWidth().
						Gap(4).
						Children(func() {
							theme.Label(c, theme.SmallStrong, "Tool activity", p.TextMuted)
							for _, it := range items {
								ui.Row(c.Key("nit-"+key+"-"+it.ID)).
									FillWidth().
									Height(theme.RowHeight).
									Padding(0, theme.Space8).
									AlignItems(ui.Center).
									Gap(theme.Space8).
									Children(func() {
										theme.Icon(c, "bolt", theme.IconControl, p.TextMuted)
										lbl := it.Title
										if lbl == "" {
											lbl = it.ToolName
										}
										theme.Label(c, theme.SmallStrong, lbl, p.Text).Grow(1).SingleLine()
										theme.NeutralChip(c, string(it.Phase))
									})
							}
						})
				}
			})

		// Compact follow-up composer footer
		theme.Divider(c)
		ui.Row(c.Key("nested-comp-" + key)).
			FillWidth().
			Padding(theme.Space8).
			Gap(theme.Space6).
			AlignItems(ui.Center).
			Shrink(0).
			Children(func() {
				inp := theme.Field(c.Key("nested-in-"+key), &aux.draftMessage, theme.FieldSpec{}).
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
				paneButton(c, "nested-send-"+key, theme.ButtonPrimary, "paperplane", "Send", false).OnClick(sendFn)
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
			theme.Icon(c, "arrow.triangle.pull", theme.IconControl, p.TextMuted)
			hdr := "Pull Request"
			if pr != nil {
				hdr = fmt.Sprintf("#%d · %s", pr.Number, pr.Title)
			}
			theme.Label(c, theme.BodyStrong, hdr, p.Text).Grow(1).SingleLine()

			if pr != nil {
				if pr.URL != "" {
					paneIconButton(c, "pr-gh-"+key, "arrow.up.right.square", "Open on GitHub", false).
						OnClick(func() {
							c.OpenURL(pr.URL)
						})
				}
				prID := pr.ID
				paneButton(c, "pr-full-"+key, theme.ButtonSecondary, "arrow.up.left.and.arrow.down.right", "Open Full Page", false).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: prID})
					})
			}
		})
		theme.Divider(c)

		if pr == nil {
			theme.EmptyState(c, "arrow.triangle.pull", "No Pull Request linked", "Create or link a pull request for this thread to inspect it inline.", func() {
				paneButton(c, "pr-open-list-"+key, theme.ButtonSecondary, "arrow.triangle.pull", "View All Pull Requests", false).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RoutePulls})
					})
			})
			return
		}

		ui.Scroll(c.Key("pr-scroll-"+key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(theme.Space12, theme.Space16).
			Gap(theme.Space12).
			Children(func() {
				// Metadata strip
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
					pullStateChip(c, pr.State)
					if pr.HeadBranch != "" && pr.BaseBranch != "" {
						theme.Chip(c, theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "arrow.triangle.branch", Label: pr.HeadBranch + " → " + pr.BaseBranch})
					}
					if pr.Author != "" {
						theme.Chip(c, theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "person.crop.circle", Label: pr.Author})
					}
					diffStat(c, pr.Additions, pr.Deletions)
				})

				// CI Checks compact rows
				if len(pr.Checks) > 0 {
					theme.Divider(c)
					ui.Column(c.Key("pr-checks-" + key)).FillWidth().
						Gap(theme.Space2).
						Children(func() {
							theme.SectionLabel(c, theme.SectionLabelSpec{Title: "CI checks", Count: fmt.Sprintf("%d", len(pr.Checks))})
							for i, chk := range pr.Checks {
								tone := theme.ToneNeutral
								switch chk.Conclusion {
								case "success":
									tone = theme.ToneSuccess
								case "failure":
									tone = theme.ToneDanger
								default:
									if chk.Status == "in_progress" {
										tone = theme.ToneWarning
									}
								}
								ui.Row(c.Key(fmt.Sprintf("pr-chk-%s-%d", key, i))).
									FillWidth().
									Height(theme.RowHeight).
									Padding(0, theme.Space8).
									AlignItems(ui.Center).
									Gap(theme.Space8).
									Children(func() {
										theme.Label(c, theme.Body, chk.Name, p.Text).Grow(1).SingleLine()
										val := chk.Conclusion
										if val == "" {
											val = chk.Status
										}
										theme.TonalChip(c, tone, val)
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
					theme.Divider(c)
					ui.Column(c.Key("pr-body-"+key)).FillWidth().
						Padding(0, theme.Space4).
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
			theme.Icon(c, "circle.inset.filled", theme.IconControl, p.TextMuted)
			hdr := "Issue"
			if issue != nil {
				hdr = issue.Code + " · " + issue.Title
			}
			theme.Label(c, theme.BodyStrong, hdr, p.Text).Grow(1).SingleLine()

			if issue != nil {
				issueID := issue.ID
				paneButton(c, "issue-full-"+key, theme.ButtonSecondary, "arrow.up.left.and.arrow.down.right", "Open Full Page", false).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: issueID})
					})
			}
		})
		theme.Divider(c)

		if issue == nil {
			theme.EmptyState(c, "circle.inset.filled", "No Issue linked", "Link an issue to this thread to view and track it inline.", func() {
				paneButton(c, "issue-open-all-"+key, theme.ButtonSecondary, "circle.inset.filled", "Open Issues", false).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteIssues})
					})
			})
			return
		}

		stateName := issueStateName(st, issue.StateID)

		ui.Scroll(c.Key("issue-scroll-"+key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(theme.Space12, theme.Space16).
			Gap(theme.Space12).
			Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
					theme.TonalChip(c, theme.ToneInfo, stateName)
					theme.NeutralChip(c, priorityLabel(issue.Priority))
					if issue.Assignee != "" {
						theme.Chip(c, theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "person.crop.circle", Label: issue.Assignee})
					}
				})

				if issue.Description != "" {
					ui.Column(c.Key("issue-desc-"+key)).FillWidth().
						Padding(0, theme.Space4).
						Children(func() {
							markdown.View(c.Key("issue-md-"+key), issue.Description, &m.mdOpts).FillWidth()
						})
				} else {
					theme.Label(c, theme.Small, "No description provided.", p.TextMuted)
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
			theme.Icon(c, "circle.inset.filled", theme.IconControl, p.TextMuted)
			theme.Label(c, theme.BodyStrong, "Captain Issues", p.Text).SingleLine()
			theme.CountChip(c, len(list))
			ui.Spacer(c)
			paneButton(c, "cap-iss-full-"+key, theme.ButtonSecondary, "arrow.up.left.and.arrow.down.right", "Open Full Page", false).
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
			Padding(theme.Space8).
			Gap(1).
			Children(func() {
				for _, item := range list {
					is := item
					row := theme.ListRow(c, "cap-is-"+key+"-"+is.ID, theme.ListRowSpec{Height: theme.RowHeightPage})
					row.OnClick(func() {
						st.OpenPaneTab(threadID, leafID, state.PaneTab{
							Kind:       state.PaneIssue,
							Title:      is.Code,
							ResourceID: is.ID,
							Closable:   true,
						})
					})
					row.Children(func() {
						theme.Icon(c, "circle.inset.filled", theme.IconControl, p.TextMuted)
						theme.Label(c, theme.Mono, is.Code, p.TextMuted).SingleLine()
						theme.Label(c, theme.BodyStrong, is.Title, p.Text).Grow(1).SingleLine()
						theme.NeutralChip(c, issueStateName(st, is.StateID))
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
