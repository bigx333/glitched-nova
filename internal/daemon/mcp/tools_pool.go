package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"glitched-nova/internal/protocol"
)

func (s *Server) registerPoolTools() {
	s.registerTool(
		"pool_status",
		"Read-only view of Nova's Claude/Codex account pool: per-provider routing, routing mode (sequential, weekly-reset, or load-balance), and each account's status and observed quota. Omits emails, account IDs from the provider, machine tokens, and upstream URLs.",
		objSchema(map[string]any{}),
		s.handlePoolStatus,
	)
}

type poolStatusView struct {
	Route               string                    `json:"route"`
	Accepting           bool                      `json:"accepting"`
	EnabledAccountCount int                       `json:"enabledAccountCount"`
	InFlight            int                       `json:"inFlight"`
	Routing             protocol.PoolAvailability `json:"routing"`
	RoutingMode         protocol.PoolRoutingMode  `json:"routingMode"`
	SwitchThreshold     float64                   `json:"switchThreshold"`
	Parent              *poolParentView           `json:"parent,omitempty"`
	Accounts            []poolAccountView         `json:"accounts"`
}

type poolParentView struct {
	Mode         protocol.PoolParentMode   `json:"mode"`
	Availability protocol.PoolAvailability `json:"availability"`
}

type poolAccountView struct {
	ID               string                     `json:"id"`
	Provider         protocol.PoolProvider      `json:"provider"`
	Kind             protocol.PoolAccountKind   `json:"kind"`
	Label            string                     `json:"label"`
	SubscriptionType string                     `json:"subscriptionType,omitempty"`
	Enabled          bool                       `json:"enabled"`
	Priority         int                        `json:"priority"`
	Status           protocol.PoolAccountStatus `json:"status"`
	InFlight         int                        `json:"inFlight"`
	protocol.PoolQuotaState
}

func sanitizePoolStatus(st *protocol.PoolStatus) poolStatusView {
	v := poolStatusView{
		Route:               st.Route,
		Accepting:           st.Accepting,
		EnabledAccountCount: st.EnabledAccountCount,
		InFlight:            st.InFlight,
		Routing:             st.Routing,
		RoutingMode:         st.Config.RoutingMode,
		SwitchThreshold:     st.Config.SwitchThreshold,
		Accounts:            make([]poolAccountView, 0, len(st.Accounts)),
	}
	if p := st.Parent; p != nil {
		v.Parent = &poolParentView{Mode: p.Mode, Availability: p.Availability}
	}
	for i, a := range st.Accounts {
		label := a.Label
		if (a.Email != "" && strings.EqualFold(strings.TrimSpace(label), strings.TrimSpace(a.Email))) || strings.Contains(label, "@") {
			label = fmt.Sprintf("%s #%d", a.Provider, i+1)
		}
		quota := a.PoolQuotaState
		quota.Error = ""
		v.Accounts = append(v.Accounts, poolAccountView{
			ID:               a.ID,
			Provider:         a.Provider,
			Kind:             a.Kind,
			Label:            label,
			SubscriptionType: a.SubscriptionType,
			Enabled:          a.Enabled,
			Priority:         a.Priority,
			Status:           a.Status,
			InFlight:         a.InFlight,
			PoolQuotaState:   quota,
		})
	}
	return v
}

func (s *Server) handlePoolStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	if err := s.requireClient(); err != nil {
		return nil, err
	}
	st, err := s.client.PoolStatus(ctx)
	if err != nil {
		return nil, err
	}
	return sanitizePoolStatus(st), nil
}
