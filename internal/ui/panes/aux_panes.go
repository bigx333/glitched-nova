package panes

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// --- PaneSetup (Project setup scripts, execution log, Run Setup again) ---

type setupPaneState struct {
	loaded  bool
	loading bool
	setup   *ui.Signal[protocol.ProjectSetup]
	running *ui.Signal[bool]
	errMsg  *ui.Signal[string]
}

func (m *Manager) setupStateFor(key string) *setupPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.setups[key]; ok {
		return s
	}
	s := &setupPaneState{
		setup:   ui.NewSignalFunc(protocol.ProjectSetup{}, nil),
		running: ui.NewSignal(false),
		errMsg:  ui.NewSignal(""),
	}
	m.setups[key] = s
	return s
}

// SetSetupInfo populates a PaneSetup tab directly (useful for tests and instant updates).
func (m *Manager) SetSetupInfo(threadID, tabID string, setup protocol.ProjectSetup) {
	ss := m.setupStateFor(paneKey(threadID, tabID))
	ss.setup.Set(setup)
	ss.loaded = true
	ss.loading = false
	ss.errMsg.Set("")
}

func (m *Manager) loadSetupInfo(c *ui.Context, st *state.AppState, ss *setupPaneState, threadID string) {
	if ss.loading {
		return
	}
	pr := projectForThread(st, threadID)
	if pr != nil && pr.Setup != nil {
		ss.setup.Set(*pr.Setup)
	}
	ss.loading = true
	ss.errMsg.Set("")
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
		m.postUICtx(c, st, func() {
			ss.loading = false
			ss.loaded = true
			if loadErr != nil {
				ss.errMsg.Set(loadErr.Error())
				return
			}
			if fetched.ProjectID != "" || len(fetched.Hooks) > 0 || fetched.InstallScript != "" || fetched.LastLog != "" {
				ss.setup.Set(fetched)
			}
		})
	}()
}

func (m *Manager) runSetupAgain(c *ui.Context, st *state.AppState, ss *setupPaneState, threadID string) {
	if ss.running.Peek() {
		return
	}
	pr := projectForThread(st, threadID)
	cur := ss.setup.Peek()
	projID := cur.ProjectID
	if projID == "" && pr != nil {
		projID = pr.ID
	}
	worktree := workspaceRootForThread(st, threadID)
	ss.running.Set(true)
	cur.LastStatus = "running"
	ss.setup.Set(cur)
	ss.errMsg.Set("")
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
		m.postUICtx(c, st, func() {
			ss.running.Set(false)
			if runErr != nil {
				next := ss.setup.Peek()
				next.LastStatus = "failed"
				ss.setup.Set(next)
				ss.errMsg.Set(runErr.Error())
				st.PushToast(state.ToastError, "Setup run failed", runErr.Error())
				return
			}
			if res.ProjectID != "" || res.LastLog != "" || res.LastStatus != "" {
				ss.setup.Set(res)
			} else {
				next := ss.setup.Peek()
				next.LastStatus = "succeeded"
				ss.setup.Set(next)
			}
			if ss.setup.Peek().LastStatus == "failed" {
				st.PushToast(state.ToastError, "Setup failed", "A setup script ended with an error. Its log says why.")
				return
			}
			st.PushToast(state.ToastSuccess, "Setup completed", "Project setup finished.")
		})
	}()
}

func (m *Manager) renderSetup(st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	ss := m.setupStateFor(key)
	scroll := m.scrollFor(key)

	if !ss.loaded && !ss.loading {
		m.loadSetupInfo(c, st, ss, threadID)
	}

	root := ui.Column().Key("pane-setup-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	root.Children(func() {
		paneToolbar("setup-bar-"+key, func() {
			theme.Icon("wrench.and.screwdriver", theme.IconControl, style.Palette.TextMuted)
			theme.Label(theme.BodyStrong, "Project Setup", style.Color{}).Style(style.SingleLine(true))

			ui.DynamicOn(func() string {
				status := ss.setup.Get().LastStatus
				if status == "" {
					return "idle"
				}
				return status
			}, func(status string) {
				theme.TonalChip(setupStatusTone(status), status)
			})

			ui.Spacer()

			paneButton("setup-run-"+key, theme.ButtonPrimary, "play", "Run Setup again", false).
				Disabled(ss.running).
				OnClick(func() {
					m.runSetupAgain(c, st, ss, threadID)
				})
		})
		theme.Divider()

		ui.Show(func() bool { return ss.errMsg.Get() != "" }, func() {
			paneErrorBanner(ss.errMsg)
		})

		ui.ScrollView().Key("setup-scroll-"+key).
			TrackScroll(scroll).
			Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space8), style.Gap(theme.Space12)).
			Children(func() {
				// Setup scripts & hooks card
				ui.Dynamic(func() {
					setup := ss.setup.Get()
					ui.Column().Key("setup-scripts-"+key).Style(style.Width(style.Fill), style.Gap(theme.Space2)).
						Children(func() {
							version := ""
							if setup.Version > 0 {
								version = fmt.Sprintf("v%d", setup.Version)
							}
							theme.SectionLabel(theme.SectionLabelSpec{Title: "Setup scripts", Count: version})
							if len(setup.Hooks) == 0 && setup.InstallScript == "" && setup.RunScript == "" {
								theme.Label(theme.Small, "No setup scripts configured for this project.", style.Color{}).Style(style.Padding(0, theme.Space8))
							}
							for i, hook := range setup.Hooks {
								ui.Column().Key(fmt.Sprintf("setup-hook-%s-%d", key, i)).
									Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Gap(theme.Space4)).
									Children(func() {
										theme.Label(theme.BodyStrong, hook.Name, style.Color{})
										commandWell(hook.Command)
									})
							}
							if setup.InstallScript != "" {
								ui.Column().Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Gap(theme.Space4)).Children(func() {
									theme.Label(theme.BodyStrong, "Install script", style.Color{})
									commandWell(setup.InstallScript)
								})
							}
							if setup.RunScript != "" {
								ui.Column().Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Gap(theme.Space4)).Children(func() {
									theme.Label(theme.BodyStrong, "Dev run script", style.Color{})
									commandWell(setup.RunScript)
								})
							}
						})
				})

				theme.Divider()
				ui.Column().Key("setup-log-"+key).Style(style.Width(style.Fill), style.Gap(theme.Space2)).
					Children(func() {
						theme.SectionHeader("Execution log", func() {
							ui.Show(ss.running, func() {
								theme.Spinner(12, style.Palette.Accent)
							})
						})
						ui.Box().Style(style.Width(style.Fill), style.Padding(0, theme.Space8)).Children(func() {
							commandWell(func() string {
								logText := ss.setup.Get().LastLog
								if strings.TrimSpace(logText) == "" {
									return "No setup execution output recorded yet."
								}
								return logText
							})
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
func commandWell[V ui.StringValue](text V) ui.Element {
	return ui.Column().Style(
		style.Width(style.Fill),
		style.Padding(theme.Space6, theme.Space8),
		style.Radius(theme.ControlRadius),
		style.Background(func() style.Color { return theme.Current().CodeBg }),
	).Children(func() {
		dynLabel(theme.Mono, text, func(p theme.Palette) style.Color { return p.TextSecondary })
	})
}

// --- Shared state for aux panes (Task, SideThread, PR, Issue, CaptainIssues) ---

type auxPaneState struct {
	draftMessage *ui.Signal[string]
	draftInput   ui.Element
}

func (m *Manager) auxStateFor(key string) *auxPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.auxPanes[key]; ok {
		return s
	}
	s := &auxPaneState{
		draftMessage: ui.NewSignal(""),
	}
	m.auxPanes[key] = s
	return s
}

// --- PaneTask & PaneSideThread ---

func (m *Manager) renderTask(st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	return m.renderNestedThreadPane(st, threadID, tab, "Subagent Task", "sparkles")
}

func (m *Manager) renderSideThread(st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	return m.renderNestedThreadPane(st, threadID, tab, "Side Thread", "bubble.left.and.bubble.right")
}

func (m *Manager) renderNestedThreadPane(st *state.AppState, parentThreadID string, tab state.PaneTab, defaultLabel, iconName string) ui.Element {
	m.ensureMarkdownOpts(st)
	key := paneKey(parentThreadID, tab.ID)
	aux := m.auxStateFor(key)
	scroll := m.scrollFor(key)

	resolveTarget := func() (targetID string, th *protocol.Thread, title string) {
		targetID = tab.ResourceID
		if targetID != "" {
			th, _ = st.FindThread(targetID)
		}
		if targetID == "" {
			// Fall back to first child/side thread of parentThreadID if ResourceID wasn't set.
			for i := range st.Threads {
				if st.Threads[i].ParentThreadID == parentThreadID {
					th = &st.Threads[i]
					targetID = th.ID
					break
				}
			}
		}
		title = tab.Title
		if th != nil && th.Title != "" {
			title = th.Title
		}
		if title == "" {
			title = defaultLabel
		}
		return targetID, th, title
	}

	targetMemo := ui.NewMemo(func() string {
		_ = st.Track(state.DomainThreads)
		tid, _, _ := resolveTarget()
		return tid
	})

	history := m.loadNestedHistory(st, targetMemo.Get)

	root := ui.Column().Key("pane-nested-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	root.Children(func() {
		paneToolbar("nested-bar-"+key, func() {
			theme.Icon(iconName, theme.IconControl, style.Palette.TextMuted)
			ui.Dynamic(func() {
				_ = st.Track(state.DomainThreads)
				targetID, th, title := resolveTarget()
				theme.Label(theme.BodyStrong, title, style.Color{}).Style(style.Grow(1), style.SingleLine(true))
				if th != nil {
					theme.TonalChip(threadStatusTone(th.Status), state.StatusLabel(th.Status))
				}
				if targetID != "" {
					compactButton("nested-open-full-"+key, "arrow.up.right.square", "Open as Tab", false).
						OnClick(func() {
							st.OpenOrFocusThread(targetID)
						})
				}
			})
		})
		theme.Divider()

		ui.Show(func() bool { return targetMemo.Get() == "" }, func() {
			theme.EmptyState(iconName, defaultLabel, "No nested thread selected yet.", nil)
		}, func() {
			ui.ScrollView().Key("nested-scroll-"+key).
				TrackScroll(scroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Gap(10)).
				Children(func() {
					ui.Dynamic(func() {
						targetID := targetMemo.Get()
						_ = st.TrackThreadMessages(targetID)
						msgs := st.MessagesFor(targetID)
						items := st.TurnItemsFor(targetID)
						if len(msgs) == 0 && len(items) == 0 {
							_ = st.Track(state.DomainThreads)
							_, _, title := resolveTarget()
							history.empty(st, targetID, key, iconName, title)
							return
						}
						if why := history.failed.Get(); why != "" {
							crewErrorRow("nested-history-retry-"+key, "Couldn't load the latest messages: "+why, history.reload)
						}
						if history.hasMore.Get() || st.HasEarlierMessages(targetID) {
							dynLabel(theme.Small, "Only the latest messages are shown. Open as Tab to see earlier ones.", func(p theme.Palette) style.Color { return p.TextMuted })
						}
						for _, msg := range msgs {
							if msg.Role == protocol.RoleUser {
								ui.Column().Key("nmsg-"+key+"-"+msg.ID).
									Style(style.Width(style.Fill), style.Align(style.End)).
									Children(func() {
										ui.Column().
											Style(
												style.MaxWidth(style.Percent(80)),
												style.Padding(theme.Space8, theme.Space12),
												style.Radius(theme.CardRadius),
												style.Background(func() style.Color { return theme.Current().Card }),
											).
											Children(func() {
												dynLabel(theme.Body, msg.Text, func(p theme.Palette) style.Color { return p.Text })
											})
									})
							} else {
								ui.Column().Key("nmsg-"+key+"-"+msg.ID).
									Style(style.Width(style.Fill), style.Padding(theme.Space4, 0)).
									Children(func() {
										markdown.View(msg.Text, &m.mdOpts).Key("nmsg-md-"+key+"-"+msg.ID).Style(style.Width(style.Fill))
									})
							}
						}
						if len(items) > 0 {
							ui.Column().Key("nitems-"+key).
								Style(style.Width(style.Fill), style.Gap(4)).
								Children(func() {
									theme.Label(theme.SmallStrong, "Tool activity", style.Color{})
									for _, it := range items {
										ui.Row().Key("nit-"+key+"-"+it.ID).
											Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space8)).
											Children(func() {
												theme.Icon("bolt", theme.IconControl, style.Palette.TextMuted)
												lbl := it.Title
												if lbl == "" {
													lbl = it.ToolName
												}
												theme.Label(theme.SmallStrong, lbl, style.Color{}).Style(style.Grow(1), style.SingleLine(true))
												theme.NeutralChip(string(it.Phase))
											})
									}
								})
						}
					})
				})

			// Compact follow-up composer footer
			theme.Divider()
			m.renderNestedUnsent(st, targetMemo.Get, key)
			ui.Row().Key("nested-comp-"+key).
				Style(style.Width(style.Fill), style.Padding(theme.Space8), style.Gap(theme.Space6), style.Align(style.Center), style.NoShrink(true)).
				Children(func() {
					title := ui.Untrack(func() string { _, _, t := resolveTarget(); return t })
					sendFn := func() {
						txt := strings.TrimSpace(aux.draftMessage.Peek())
						if txt == "" {
							return
						}
						aux.draftMessage.Set("")
						m.sendMessage(st, targetMemo.Peek(), state.UnsentMessage{Text: txt}, nil, nil)
					}
					inp := theme.Field(aux.draftMessage, theme.FieldSpec{}).
						Placeholder("Message " + title + "...").
						OnSubmit(sendFn)
					inp.Key("nested-in-"+key).
						Ref(&aux.draftInput).
						Style(style.Grow(1))
					paneButton("nested-send-"+key, theme.ButtonPrimary, "paperplane", "Send", false).OnClick(sendFn)
				})
		})
	})

	return root
}

// renderNestedUnsent lists the messages to the nested thread that the hub
// didn't take, each to send again or discard.
func (m *Manager) renderNestedUnsent(st *state.AppState, target func() string, key string) {
	unsent := func() []state.UnsentMessage {
		_ = st.TrackThreadMessages(target())
		return st.Unsent(target())
	}
	ui.Show(func() bool { return len(unsent()) > 0 }, func() {
		ui.Column().Key("nested-unsent-"+key).
			Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space8, 0, theme.Space8), style.NoShrink(true)).
			Children(func() {
				theme.SmallStrong.Apply(ui.Text(func() string { return state.UnsentTitle(unsent()) })).Style(style.SingleLine(true))
				ui.For(unsent, func(msg state.UnsentMessage) string { return msg.CommandID }, func(msg state.UnsentMessage) {
					ui.Row().Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
						_, text := protocol.SplitMessageLinkedThreads(msg.Text)
						dynLabel(theme.Body, cmp.Or(strings.TrimSpace(text), "Attachments"), func(p theme.Palette) style.Color { return p.Text }).
							Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true))
						paneButton("nested-again-"+msg.CommandID, theme.ButtonGhost, "", "Send again", false).OnClick(func() {
							id := target()
							if msg, ok := st.TakeUnsentMessage(id, msg.CommandID); ok {
								m.sendMessage(st, id, msg, nil, nil)
							}
						})
						paneButton("nested-discard-"+msg.CommandID, theme.ButtonGhost, "", "Discard", false).OnClick(func() {
							st.TakeUnsentMessage(target(), msg.CommandID)
						})
					})
				})
			})
	})
}

// --- PanePR (Compact inline Pull Request viewer) ---

func (m *Manager) renderPR(st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	m.ensureMarkdownOpts(st)
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	scroll := m.scrollFor(key)

	findPR := func() *protocol.PullRequest {
		for i := range st.Pulls {
			if tab.ResourceID != "" && st.Pulls[i].ID == tab.ResourceID {
				return &st.Pulls[i]
			}
		}
		if tab.ResourceID != "" {
			return nil // The one that the tab names is gone, or not here yet.
		}
		for i := range st.Pulls {
			if st.Pulls[i].LinkedThreadID == threadID {
				return &st.Pulls[i]
			}
		}
		return nil
	}

	root := ui.Column().Key("pane-pr-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	root.Children(func() {
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData)
			pr := findPR()

			paneToolbar("pr-bar-"+key, func() {
				theme.Icon("arrow.triangle.pull", theme.IconControl, style.Palette.TextMuted)
				hdr := "Pull Request"
				if pr != nil {
					hdr = fmt.Sprintf("#%d · %s", pr.Number, pr.Title)
				}
				theme.Label(theme.BodyStrong, hdr, style.Color{}).Style(style.Grow(1), style.SingleLine(true))

				if pr != nil {
					if pr.URL != "" {
						prURL := pr.URL
						paneIconButton("pr-gh-"+key, "arrow.up.right.square", "Open on GitHub", false).
							OnClick(func() {
								c.OpenURL(prURL)
							})
					}
					prID := pr.ID
					paneButton("pr-full-"+key, theme.ButtonSecondary, "arrow.up.left.and.arrow.down.right", "Open Full Page", false).
						OnClick(func() {
							st.Navigate(state.Route{Kind: state.RoutePullDetail, ID: prID})
						})
				}
			})
			theme.Divider()

			if pr == nil {
				theme.EmptyState("arrow.triangle.pull", "No Pull Request linked", "Create or link a pull request for this thread to inspect it inline.", func() {
					paneButton("pr-open-list-"+key, theme.ButtonSecondary, "arrow.triangle.pull", "View All Pull Requests", false).
						OnClick(func() {
							st.Navigate(state.Route{Kind: state.RoutePulls})
						})
				})
				return
			}

			ui.ScrollView().Key("pr-scroll-"+key).
				TrackScroll(scroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Gap(theme.Space12)).
				Children(func() {
					// Metadata strip
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
						pullStateChip(pr.State)
						if pr.HeadBranch != "" && pr.BaseBranch != "" {
							theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "arrow.triangle.branch", Label: pr.HeadBranch + " → " + pr.BaseBranch})
						}
						if pr.Author != "" {
							theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "person.crop.circle", Label: pr.Author})
						}
						diffStat(pr.Additions, pr.Deletions)
					})

					// CI Checks compact rows
					if len(pr.Checks) > 0 {
						theme.Divider()
						ui.Column().Key("pr-checks-"+key).Style(style.Width(style.Fill), style.Gap(theme.Space2)).
							Children(func() {
								theme.SectionLabel(theme.SectionLabelSpec{Title: "CI checks", Count: fmt.Sprintf("%d", len(pr.Checks))})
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
									ui.Row().Key(fmt.Sprintf("pr-chk-%s-%d", key, i)).
										Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space8), style.Align(style.Center), style.Gap(theme.Space8)).
										Children(func() {
											dynLabel(theme.Body, chk.Name, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.SingleLine(true))
											val := chk.Conclusion
											if val == "" {
												val = chk.Status
											}
											theme.TonalChip(tone, val)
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
						theme.Divider()
						ui.Column().Key("pr-body-"+key).Style(style.Width(style.Fill), style.Padding(0, theme.Space4)).
							Children(func() {
								markdown.View(body, &m.mdOpts).Key("pr-md-"+key).Style(style.Width(style.Fill))
							})
					}
				})
		})
	})

	return root
}

// --- PaneIssue (Compact inline Issue viewer) ---

func (m *Manager) renderIssue(st *state.AppState, threadID string, tab state.PaneTab, _ string, _ bool) ui.Element {
	m.ensureMarkdownOpts(st)
	key := paneKey(threadID, tab.ID)
	scroll := m.scrollFor(key)

	findIssue := func() *protocol.Issue {
		for i := range st.Issues {
			if tab.ResourceID != "" && (st.Issues[i].ID == tab.ResourceID || st.Issues[i].Code == tab.ResourceID) {
				return &st.Issues[i]
			}
		}
		if tab.ResourceID != "" {
			return nil
		}
		for i := range st.Issues {
			for _, lt := range st.Issues[i].LinkedThreadIDs {
				if lt == threadID {
					return &st.Issues[i]
				}
			}
		}
		return nil
	}

	root := ui.Column().Key("pane-issue-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	root.Children(func() {
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData)
			issue := findIssue()

			paneToolbar("issue-bar-"+key, func() {
				theme.Icon("circle.inset.filled", theme.IconControl, style.Palette.TextMuted)
				hdr := "Issue"
				if issue != nil {
					hdr = issue.Code + " · " + issue.Title
				}
				theme.Label(theme.BodyStrong, hdr, style.Color{}).Style(style.Grow(1), style.SingleLine(true))

				if issue != nil {
					issueID := issue.ID
					paneButton("issue-full-"+key, theme.ButtonSecondary, "arrow.up.left.and.arrow.down.right", "Open Full Page", false).
						OnClick(func() {
							st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: issueID})
						})
				}
			})
			theme.Divider()

			if issue == nil {
				theme.EmptyState("circle.inset.filled", "No Issue linked", "Link an issue to this thread to view and track it inline.", func() {
					paneButton("issue-open-all-"+key, theme.ButtonSecondary, "circle.inset.filled", "Open Issues", false).
						OnClick(func() {
							st.Navigate(state.Route{Kind: state.RouteIssues})
						})
				})
				return
			}

			stateName := issueStateName(st, issue.StateID)

			ui.ScrollView().Key("issue-scroll-"+key).
				TrackScroll(scroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space16), style.Gap(theme.Space12)).
				Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
						theme.TonalChip(theme.ToneInfo, stateName)
						theme.NeutralChip(priorityLabel(issue.Priority))
						if issue.Assignee != "" {
							theme.Chip(theme.ChipSpec{Kind: theme.ChipNeutral, Icon: "person.crop.circle", Label: issue.Assignee})
						}
					})

					if issue.Description != "" {
						ui.Column().Key("issue-desc-"+key).Style(style.Width(style.Fill), style.Padding(0, theme.Space4)).
							Children(func() {
								markdown.View(issue.Description, &m.mdOpts).Key("issue-md-"+key).Style(style.Width(style.Fill))
							})
					} else {
						theme.Label(theme.Small, "No description provided.", style.Color{})
					}
				})
		})
	})

	return root
}

// --- PaneCaptainIssues (Captain's inline issues list) ---

// NoCaptainIssues is what a Captain without issues shows.
var NoCaptainIssues = theme.EmptyStateSpec{Icon: "circle.inset.filled", Title: "No Captain issues", Body: "Issues assigned to this Captain appear here."}

func (m *Manager) renderCaptainIssues(st *state.AppState, threadID string, tab state.PaneTab, leafID string, _ bool) ui.Element {
	key := paneKey(threadID, tab.ID)
	scroll := m.scrollFor(key)

	captainID := tab.ResourceID
	if captainID == "" {
		captainID = threadID
	}

	root := ui.Column().Key("pane-cap-issues-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill), panelBg())

	root.Children(func() {
		ui.Dynamic(func() {
			_ = st.Track(state.DomainData)
			list := state.CaptainIssues(captainID).Of(st.Issues)
			paneToolbar("cap-iss-bar-"+key, func() {
				theme.Icon("circle.inset.filled", theme.IconControl, style.Palette.TextMuted)
				theme.Label(theme.BodyStrong, "Captain Issues", style.Color{}).Style(style.SingleLine(true))
				theme.CountChip(len(list))
				ui.Spacer()
				paneButton("cap-iss-full-"+key, theme.ButtonSecondary, "arrow.up.left.and.arrow.down.right", "Open Full Page", false).
					OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteIssues})
					})
			})
			theme.Divider()

			if len(list) == 0 {
				theme.EmptyState(NoCaptainIssues.Icon, NoCaptainIssues.Title, NoCaptainIssues.Body, nil)
				return
			}

			ui.ScrollView().Key("cap-iss-scroll-"+key).
				TrackScroll(scroll).
				Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space8), style.Gap(1)).
				Children(func() {
					for _, item := range list {
						is := item
						row := theme.ListRow("cap-is-"+key+"-"+is.ID, theme.ListRowSpec{Height: theme.RowHeightPage})
						row.OnClick(func() {
							st.OpenPaneTab(threadID, leafID, state.PaneTab{
								Kind:       state.PaneIssue,
								Title:      is.Code,
								ResourceID: is.ID,
								Closable:   true,
							})
						})
						row.Children(func() {
							theme.Icon("circle.inset.filled", theme.IconControl, style.Palette.TextMuted)
							theme.Label(theme.Mono, is.Code, style.Color{}).Style(style.SingleLine(true))
							theme.Label(theme.BodyStrong, is.Title, style.Color{}).Style(style.Grow(1), style.SingleLine(true))
							theme.NeutralChip(issueStateName(st, is.StateID))
						})
					}
				})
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
