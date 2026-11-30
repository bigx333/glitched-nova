package thread

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// takeoverUIState stores ephemeral user input state for pending RuntimeRequest cards.
// Strictly plain Go values and ui.Handle — zero transient ui.* values.
type takeoverUIState struct {
	ActiveIndex int

	// ClarifyTakeover per-request state (keyed by requestID)
	ClarifyStep     map[string]int
	ClarifySelected map[string]map[string][]string // reqID -> questionID -> optionIDs
	ClarifyOther    map[string]map[string]string   // reqID -> questionID -> custom text
	ClarifyUseOther map[string]map[string]bool     // reqID -> questionID -> using other

	// EnvironmentRequestTakeover per-request field values (reqID -> key -> value)
	EnvValues  map[string]map[string]string
	EnvReveals map[string]map[string]bool

	// Non-transient handle to guard 1-9 hotkeys when typing in "Other" field
	OtherInputHandle ui.Handle
}

type takeoverStateKey struct{}

func newTakeoverUIState() takeoverUIState {
	return takeoverUIState{
		ClarifyStep:     make(map[string]int),
		ClarifySelected: make(map[string]map[string][]string),
		ClarifyOther:    make(map[string]map[string]string),
		ClarifyUseOther: make(map[string]map[string]bool),
		EnvValues:       make(map[string]map[string]string),
		EnvReveals:      make(map[string]map[string]bool),
	}
}

// renderTakeoverStack renders inline takeover cards above the composer when
// st.PendingRequestsFor(threadID) has one or more pending RuntimeRequests.
func renderTakeoverStack(c *ui.Context, st *state.AppState, threadID string) ui.Element {
	if st == nil || threadID == "" {
		return ui.Element{}
	}
	pending := st.PendingRequestsFor(threadID)
	if len(pending) == 0 {
		return ui.Element{}
	}
	p := theme.Current(c)
	tk := novaStyle(p)

	container := ui.Column(c.Key("takeover-stack-"+threadID)).
		FillWidth().
		Gap(6).
		Shrink(0)

	ts := ui.Local(container, takeoverStateKey{}, newTakeoverUIState)
	if ts.ActiveIndex >= len(pending) {
		ts.ActiveIndex = 0
	}
	if ts.ActiveIndex < 0 {
		ts.ActiveIndex = 0
	}

	container.Children(func() {
		// Multi-request switcher pills when >1 pending request is queued.
		if len(pending) > 1 {
			ui.Row(c.Key("takeover-tabs-"+threadID)).
				FillWidth().
				AlignItems(ui.Center).
				Gap(6).
				Wrap().
				Children(func() {
					theme.Badge(c, fmt.Sprintf("%d pending", len(pending)), tk.WarningFg, p.WarningSoft)
					for i, req := range pending {
						idx := i
						r := req
						active := idx == ts.ActiveIndex
						pill := ui.ButtonBase(c.Key("tk-tab-"+r.ID)).
							Height(24).
							Padding(0, 8).
							Radius(novaRadiusControl).
							AlignItems(ui.Center).
							Gap(5).
							Label(takeoverShortLabel(r, idx))
						if active {
							pill.Background(tk.Secondary).Border(0.5, tk.Border2)
						} else if pill.Hovered() {
							pill.Background(tk.Secondary)
						} else {
							pill.Background(ui.Transparent).Border(0.5, tk.Border1)
						}
						pill.OnClick(func() {
							ts.ActiveIndex = idx
						})
						pill.Children(func() {
							fg := tk.Muted1
							if active {
								fg = p.Text
							}
							ui.Text(c, takeoverShortLabel(r, idx)).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
						})
					}
				})
		}

		activeReq := pending[ts.ActiveIndex]
		switch activeReq.Kind {
		case protocol.RequestKindClarify:
			renderClarifyTakeover(c, st, ts, threadID, activeReq)
		case protocol.RequestKindPermission:
			renderPermissionTakeover(c, st, threadID, activeReq)
		case protocol.RequestKindEnvRequest:
			renderEnvRequestTakeover(c, st, ts, threadID, activeReq)
		default:
			renderPermissionTakeover(c, st, threadID, activeReq)
		}
	})

	return container
}

func takeoverShortLabel(req protocol.RuntimeRequest, idx int) string {
	if req.Title != "" {
		return req.Title
	}
	switch req.Kind {
	case protocol.RequestKindClarify:
		return fmt.Sprintf("Clarify #%d", idx+1)
	case protocol.RequestKindPermission:
		return fmt.Sprintf("Permission #%d", idx+1)
	case protocol.RequestKindEnvRequest:
		return fmt.Sprintf("Env vars #%d", idx+1)
	default:
		return fmt.Sprintf("Request #%d", idx+1)
	}
}

// renderClarifyTakeover renders step-by-step radio/multi-select questions with
// 1-9 number hotkeys, custom "Other" text input, and Submit.
func renderClarifyTakeover(c *ui.Context, st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest) {
	p := theme.Current(c)
	questions := req.Questions
	if len(questions) == 0 {
		questions = []protocol.ClarifyQuestion{
			{
				ID:         "q-default",
				Prompt:     req.Description,
				AllowOther: true,
			},
		}
	}

	step := ts.ClarifyStep[req.ID]
	if step < 0 {
		step = 0
	}
	if step >= len(questions) {
		step = len(questions) - 1
	}
	q := questions[step]

	if ts.ClarifySelected[req.ID] == nil {
		ts.ClarifySelected[req.ID] = make(map[string][]string)
	}
	if ts.ClarifyOther[req.ID] == nil {
		ts.ClarifyOther[req.ID] = make(map[string]string)
	}
	if ts.ClarifyUseOther[req.ID] == nil {
		ts.ClarifyUseOther[req.ID] = make(map[string]bool)
	}

	selected := ts.ClarifySelected[req.ID][q.ID]
	toggleOption := func(optID string) {
		if q.MultiSelect {
			if slices.Contains(selected, optID) {
				selected = slices.DeleteFunc(selected, func(id string) bool { return id == optID })
			} else {
				selected = append(selected, optID)
			}
		} else {
			selected = []string{optID}
			ts.ClarifyUseOther[req.ID][q.ID] = false
		}
		ts.ClarifySelected[req.ID][q.ID] = selected
	}

	// Register 1-9 hotkeys when not typing into the custom "Other" text input.
	digitKeys := [9]ui.Key{
		ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5,
		ui.Key6, ui.Key7, ui.Key8, ui.Key9,
	}
	if !ts.OtherInputHandle.Focused(c) {
		for i := 0; i < len(q.Options) && i < len(digitKeys); i++ {
			optID := q.Options[i].ID
			if optID == "" {
				optID = q.Options[i].Label
			}
			c.OnWindowShortcut(0, digitKeys[i], func() {
				toggleOption(optID)
			})
		}
	}

	submitClarify := func() {
		answers := make(map[string][]string, len(questions))
		for _, qq := range questions {
			vals := slices.Clone(ts.ClarifySelected[req.ID][qq.ID])
			otherTxt := strings.TrimSpace(ts.ClarifyOther[req.ID][qq.ID])
			if otherTxt != "" && (ts.ClarifyUseOther[req.ID][qq.ID] || len(vals) == 0) {
				vals = append(vals, otherTxt)
			}
			answers[qq.ID] = vals
		}
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision: "submit",
			Answers:  answers,
		})
	}

	tk := novaStyle(p)
	card := applyCardChrome(
		ui.Column(c.Key("clarify-card-"+req.ID)).
			FillWidth().
			Padding(12, 14).
			Gap(10),
		tk,
	).Border(0.5, tk.Border2)

	card.Children(func() {
		// Header
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
				theme.Icon(c, "sparkles", 14, tk.PrimaryInk)
				title := req.Title
				if title == "" {
					title = "Agent needs clarification"
				}
				ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
			})
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				if len(questions) > 1 {
					theme.Badge(c, fmt.Sprintf("Step %d/%d", step+1, len(questions)), tk.PrimaryInk, p.AccentSoft)
				}
				if len(q.Options) > 0 {
					theme.Keycap(c, fmt.Sprintf("1-%d", min(len(q.Options), 9)))
				}
			})
		})

		// Question prompt
		if q.Prompt != "" {
			ui.Text(c, q.Prompt).FontSize(13).TextColor(p.Text)
		}
		if q.MultiSelect {
			ui.Text(c, "Select one or more options").FontSize(11.5).TextColor(tk.Muted2)
		}

		// Options list (1-9 hotkey badges + radio/checkbox state)
		if len(q.Options) > 0 {
			ui.Column(c.Key("clarify-opts-"+req.ID+"-"+q.ID)).FillWidth().Gap(5).Children(func() {
				for i, opt := range q.Options {
					o := opt
					idx := i
					optID := o.ID
					if optID == "" {
						optID = o.Label
					}
					isChosen := slices.Contains(ts.ClarifySelected[req.ID][q.ID], optID)

					row := ui.ButtonBase(c.Key(fmt.Sprintf("clarify-opt-%s-%s-%d", req.ID, q.ID, idx))).
						FillWidth().
						Padding(8, 10).
						Radius(novaRadiusControl).
						AlignItems(ui.Center).
						Justify(ui.SpaceBetween).
						Gap(8).
						Label(o.Label)

					switch {
					case isChosen:
						row.Background(p.AccentSoft).Border(0.5, p.Accent.Alpha(0.65))
					case row.Hovered():
						row.Background(tk.CardHover).Border(0.5, tk.Border2)
					default:
						row.Background(p.Panel).Border(0.5, tk.Border1)
					}

					row.OnClick(func() {
						toggleOption(optID)
					})

					row.Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Children(func() {
							// Selection indicator
							if isChosen {
								ui.Row(c).Size(16, 16).Center().Radius(8).Background(p.Accent).Shrink(0).Children(func() {
									theme.Icon(c, "checkmark", 10, p.AccentText)
								})
							} else {
								r := float32(8)
								if q.MultiSelect {
									r = 4
								}
								ui.Box(c).Size(16, 16).Radius(r).Border(1, tk.Border3).Shrink(0)
							}

							ui.Column(c).Grow(1).Gap(2).Children(func() {
								ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
									ui.Text(c, o.Label).FontSize(13).FontWeight(500).TextColor(p.Text)
									if o.Recommended {
										theme.Badge(c, "Recommended", tk.Success, p.SuccessSoft)
									}
								})
								if o.Description != "" {
									ui.Text(c, o.Description).FontSize(12).TextColor(tk.Muted1)
								}
							})
						})

						if idx < 9 {
							theme.Keycap(c, fmt.Sprintf("%d", idx+1))
						}
					})
				}
			})
		}

		// Custom "Other" input
		if q.AllowOther || len(q.Options) == 0 {
			otherVal := ts.ClarifyOther[req.ID][q.ID]
			ui.Row(c.Key("clarify-other-row-"+req.ID+"-"+q.ID)).
				FillWidth().
				AlignItems(ui.Center).
				Gap(8).
				Children(func() {
					ui.Text(c, "Other:").FontSize(12).TextColor(tk.Muted1).Shrink(0)
					inp := ui.TextInput(c.Key("clarify-other-input-"+req.ID+"-"+q.ID), &otherVal).
						Bind(&ts.OtherInputHandle).
						Grow(1).
						Height(30).
						Padding(0, 10).
						Radius(novaRadiusControl).
						Placeholder("Type a custom answer...").
						FontSize(12.5)
					if inp.Changed() || otherVal != ts.ClarifyOther[req.ID][q.ID] {
						ts.ClarifyOther[req.ID][q.ID] = otherVal
						ts.ClarifyUseOther[req.ID][q.ID] = strings.TrimSpace(otherVal) != ""
						if !q.MultiSelect && strings.TrimSpace(otherVal) != "" {
							ts.ClarifySelected[req.ID][q.ID] = nil
						}
					}
				})
		}

		// Footer controls: Later/Dismiss | Prev / Next / Submit
		ui.Row(c.Key("clarify-footer-"+req.ID)).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(8).
			Children(func() {
				ui.Button(c.Key("clarify-dismiss-"+req.ID), "Later").
					Height(28).
					Radius(novaRadiusControl).
					FontSize(12).
					OnClick(func() {
						resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
							Decision: "later",
						})
					})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					if step > 0 {
						ui.Button(c.Key("clarify-prev-"+req.ID), "Back").
							Height(28).
							Radius(novaRadiusControl).
							FontSize(12).
							OnClick(func() {
								ts.ClarifyStep[req.ID] = step - 1
							})
					}
					if step < len(questions)-1 {
						ui.PrimaryButton(c.Key("clarify-next-"+req.ID), "Next").
							Height(28).
							Padding(0, 12).
							Radius(novaRadiusControl).
							FontSize(12).
							OnClick(func() {
								ts.ClarifyStep[req.ID] = step + 1
							})
					} else {
						ui.PrimaryButton(c.Key("clarify-submit-"+req.ID), "Submit").
							Height(28).
							Padding(0, 12).
							Radius(novaRadiusControl).
							FontSize(12).
							OnClick(submitClarify)
					}
				})
			})
	})
}

// renderPermissionTakeover renders tool/command permission approval with Allow
// (Cmd+Enter shortcut), Always allow, Deny, and Later actions.
func renderPermissionTakeover(c *ui.Context, st *state.AppState, threadID string, req protocol.RuntimeRequest) {
	p := theme.Current(c)

	allowNow := func() {
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision: "allow",
		})
	}
	alwaysAllow := func() {
		pattern := req.ToolName
		if pattern == "" {
			pattern = req.Command
		}
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision:    "always",
			RulePattern: pattern,
		})
	}
	denyNow := func() {
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision: "deny",
		})
	}
	deferLater := func() {
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
			Decision: "later",
		})
	}

	// Cmd+Enter approves the active permission request.
	c.OnWindowShortcut(ui.Cmd, ui.KeyEnter, allowNow)

	tk := novaStyle(p)
	card := applyCardChrome(
		ui.Column(c.Key("perm-card-"+req.ID)).
			FillWidth().
			Padding(12, 14).
			Gap(10),
		tk,
	).Border(0.5, tk.Border2)

	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
				theme.Icon(c, "shield", 14, tk.WarningFg)
				title := req.Title
				if title == "" {
					title = "Permission requested"
				}
				ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
			})
			if req.ToolName != "" {
				theme.Badge(c, req.ToolName, tk.WarningFg, p.WarningSoft)
			}
		})

		if req.Description != "" {
			ui.Text(c, req.Description).FontSize(12.5).TextColor(tk.Muted1)
		}

		// Command / TargetPath summary box
		if req.Command != "" || req.TargetPath != "" {
			ui.Column(c.Key("perm-cmd-"+req.ID)).
				FillWidth().
				Padding(8, 10).
				Gap(4).
				Radius(novaRadiusControl).
				Background(p.Panel).
				Border(0.5, tk.Border1).
				Children(func() {
					if req.Command != "" {
						ui.Text(c, "$ "+req.Command).Font("monospace").FontSize(12.5).TextColor(p.Text)
					}
					if req.TargetPath != "" {
						ui.Text(c, "Target: "+req.TargetPath).Font("monospace").FontSize(11.5).TextColor(tk.Muted1)
					}
				})
		}

		// Action buttons: Allow (Cmd+Enter), Always allow, Deny, Later
		ui.Row(c.Key("perm-actions-"+req.ID)).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Wrap().
			Gap(8).
			Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					denyBtn := ui.ButtonBase(c.Key("perm-deny-"+req.ID)).
						Height(28).
						Padding(0, 10).
						Radius(novaRadiusControl).
						Background(p.DangerSoft).
						Border(0.5, tk.Destructive.Alpha(0.32)).
						AlignItems(ui.Center).
						Label("Deny")
					if denyBtn.Hovered() {
						denyBtn.Background(tk.Destructive.Alpha(0.24))
					}
					denyBtn.OnClick(denyNow)
					denyBtn.Children(func() {
						ui.Text(c, "Deny").FontSize(12).FontWeight(500).TextColor(tk.Destructive).SingleLine()
					})

					ui.Button(c.Key("perm-later-"+req.ID), "Later").
						Height(28).
						Radius(novaRadiusControl).
						FontSize(12).
						OnClick(deferLater)
				})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Button(c.Key("perm-always-"+req.ID), "Always allow").
						Height(28).
						Radius(novaRadiusControl).
						FontSize(12).
						OnClick(alwaysAllow)

					allowBtn := ui.ButtonBase(c.Key("perm-allow-"+req.ID)).
						Height(28).
						Padding(0, 12).
						Radius(novaRadiusControl).
						Background(p.Accent).
						Border(0.5, tk.PrimarySolidBorder).
						InsetShadow(0, 1, 0, 0, ui.RGBA(255, 255, 255, 0.14)).
						AlignItems(ui.Center).
						Gap(6).
						Label("Allow")
					if allowBtn.Hovered() {
						allowBtn.Background(tk.PrimarySolidHover)
					}
					allowBtn.OnClick(allowNow)
					allowBtn.Children(func() {
						ui.Text(c, "Allow").FontSize(12).FontWeight(500).TextColor(p.AccentText).SingleLine()
						ui.Text(c, "⌘↵").Font("monospace").FontSize(10.5).TextColor(p.AccentText.Alpha(0.82)).SingleLine()
					})
				})
			})
	})
}

// renderEnvRequestTakeover prompts for missing environment variables with
// "Save to Thread" and "Save to Project" actions.
func renderEnvRequestTakeover(c *ui.Context, st *state.AppState, ts *takeoverUIState, threadID string, req protocol.RuntimeRequest) {
	p := theme.Current(c)
	if ts.EnvValues[req.ID] == nil {
		ts.EnvValues[req.ID] = make(map[string]string)
		for _, f := range req.EnvFields {
			ts.EnvValues[req.ID][f.Key] = f.DefaultVal
		}
	}
	if ts.EnvReveals[req.ID] == nil {
		ts.EnvReveals[req.ID] = make(map[string]bool)
	}

	saveEnv := func(scope protocol.EnvVarScope) {
		vals := make(map[string]string, len(req.EnvFields))
		for _, f := range req.EnvFields {
			vals[f.Key] = ts.EnvValues[req.ID][f.Key]
		}
		resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusResolved, protocol.RuntimeRequestResolution{
			Decision:  "submit",
			EnvValues: vals,
			EnvScope:  scope,
		})
	}

	tk := novaStyle(p)
	card := applyCardChrome(
		ui.Column(c.Key("env-card-"+req.ID)).
			FillWidth().
			Padding(12, 14).
			Gap(10),
		tk,
	).Border(0.5, tk.Border2)

	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
				theme.Icon(c, "bolt", 14, tk.Info)
				title := req.Title
				if title == "" {
					title = "Environment variables required"
				}
				ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
			})
			theme.Badge(c, fmt.Sprintf("%d vars", len(req.EnvFields)), tk.Info, p.InfoSoft)
		})

		if req.Description != "" {
			ui.Text(c, req.Description).FontSize(12.5).TextColor(tk.Muted1)
		}
		if req.EnvFile != "" {
			ui.Row(c.Key("env-file-note-"+req.ID)).
				FillWidth().
				Padding(6, 8).
				Radius(novaRadiusControl).
				Background(p.InfoSoft).
				AlignItems(ui.Center).
				Gap(6).
				Children(func() {
					theme.Icon(c, "doc.text", 12, tk.Info)
					ui.Text(c, fmt.Sprintf("Also writes to git-ignored %s", req.EnvFile)).
						FontSize(11.5).
						FontWeight(500).
						TextColor(tk.Info)
				})
		}

		for _, field := range req.EnvFields {
			f := field
			val := ts.EnvValues[req.ID][f.Key]
			revealed := ts.EnvReveals[req.ID][f.Key]

			ui.Column(c.Key("env-field-"+req.ID+"-"+f.Key)).FillWidth().Gap(3).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
					label := f.Key
					if f.Required {
						label += " *"
					}
					ui.Text(c, label).Font("monospace").FontSize(12).FontWeight(500).TextColor(p.Text).Shrink(0)
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						desc := f.Description
						if f.URL != "" {
							desc = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(desc), "("+f.URL+")"))
							if desc == f.URL {
								desc = ""
							}
						}
						if desc != "" {
							ui.Text(c, desc).FontSize(11.5).TextColor(tk.Muted2)
						}
						if f.URL != "" {
							urlTarget := f.URL
							linkBtn := ui.ButtonBase(c.Key("env-url-"+req.ID+"-"+f.Key)).
								Height(20).
								Padding(0, 6).
								Radius(novaRadiusControl).
								AlignItems(ui.Center).
								Gap(3).
								Label(urlTarget)
							if linkBtn.Hovered() {
								linkBtn.Background(p.AccentSoft)
							}
							linkBtn.OnClick(func() {
								c.OpenURL(urlTarget)
							})
							linkBtn.Children(func() {
								ui.Text(c, urlTarget).FontSize(11).TextColor(p.Accent).SingleLine()
								theme.Icon(c, "arrow.up.right.square", 10, p.Accent)
							})
						}
					})
				})
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
					inp := ui.TextInput(c.Key("env-in-"+req.ID+"-"+f.Key), &val).
						Grow(1).
						Height(30).
						Padding(0, 10).
						Radius(novaRadiusControl).
						Placeholder("Enter " + f.Key).
						FontSize(12.5)
					if f.Secret && !revealed {
						inp.Password()
					}
					if inp.Changed() || val != ts.EnvValues[req.ID][f.Key] {
						ts.EnvValues[req.ID][f.Key] = val
					}
					if f.Secret {
						lbl := "Show"
						if revealed {
							lbl = "Hide"
						}
						ui.Button(c.Key("env-rev-"+req.ID+"-"+f.Key), lbl).
							Height(28).
							Radius(novaRadiusControl).
							FontSize(11.5).
							OnClick(func() {
								ts.EnvReveals[req.ID][f.Key] = !revealed
							})
					}
				})
			})
		}

		ui.Row(c.Key("env-actions-"+req.ID)).
			FillWidth().
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Wrap().
			Gap(8).
			Children(func() {
				ui.Button(c.Key("env-later-"+req.ID), "Later").
					Height(28).
					Radius(novaRadiusControl).
					FontSize(12).
					OnClick(func() {
						resolveRuntimeRequest(st, threadID, req.ID, protocol.RequestStatusDismissed, protocol.RuntimeRequestResolution{
							Decision: "later",
						})
					})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Button(c.Key("env-save-project-"+req.ID), "Save to Project").
						Height(28).
						Radius(novaRadiusControl).
						FontSize(12).
						OnClick(func() {
							saveEnv(protocol.EnvScopeProject)
						})

					ui.PrimaryButton(c.Key("env-save-thread-"+req.ID), "Save to Thread").
						Height(28).
						Padding(0, 12).
						Radius(novaRadiusControl).
						FontSize(12).
						OnClick(func() {
							saveEnv(protocol.EnvScopeThread)
						})
				})
			})
	})
}

func resolveRuntimeRequest(
	st *state.AppState,
	threadID, reqID string,
	newStatus protocol.RuntimeRequestStatus,
	res protocol.RuntimeRequestResolution,
) {
	if st == nil {
		return
	}
	now := time.Now()
	reqs := st.ActiveRequests[threadID]
	for i := range reqs {
		if reqs[i].ID == reqID {
			reqs[i].Status = newStatus
			resCopy := res
			resCopy.EnvValues = nil
			reqs[i].Resolution = &resCopy
			reqs[i].ResolvedAt = &now
			break
		}
	}
	st.ActiveRequests[threadID] = reqs

	if th, ok := st.FindThread(threadID); ok {
		hasPending := len(st.PendingRequestsFor(threadID)) > 0
		th.NeedsAttention = hasPending
		if !hasPending && th.Status == protocol.ThreadStatusWaiting {
			th.Status = protocol.ThreadStatusWorking
		}
	}

	params := protocol.RequestResolveParams{
		ID:         reqID,
		Resolution: res,
	}
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.ResolveRequest(ctx, params)
	}, nil)
}
