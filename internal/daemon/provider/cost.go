package provider

import "sync"

// sessionTotals remembers what each conversation had cost by its agent's last
// word on it, for a process that takes it up again.
var sessionTotals sync.Map // "driver/session ID" -> float64

// costMeter turns the running total that an agent tells into the cost of each
// turn. A new process of a new conversation counts from zero. One that resumed
// a conversation may go on from its old total or start anew, which only the
// last total known tells.
type costMeter struct {
	base, last float64
	unsure     bool // no telling what the first turn of a resumed session costs
}

func newCostMeter(driver, resumed string) costMeter {
	if resumed == "" {
		return costMeter{}
	}
	if known, ok := sessionTotals.Load(driver + "/" + resumed); ok {
		return costMeter{base: known.(float64), last: known.(float64)}
	}
	return costMeter{unsure: true}
}

// turn gives what the turn in progress has cost by now, or 0 if that can't be
// told.
func (m *costMeter) turn(driver, session string, total float64) float64 {
	if total <= 0 {
		return 0
	}
	if total < m.last {
		m.base = 0 // it counts anew
	}
	m.last = total
	if session != "" {
		sessionTotals.Store(driver+"/"+session, total)
	}
	if m.unsure {
		return 0
	}
	return total - m.base
}

// next begins another turn.
func (m *costMeter) next() {
	if m.last > 0 {
		m.unsure = false
	}
	m.base = m.last
}
