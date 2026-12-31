package state

import (
	"fmt"

	"glitched-nova/internal/protocol"
)

// TodoProgress counts the finished items of todos and all that count: a
// canceled one is no longer to be done.
func TodoProgress(todos []protocol.TodoItem) (done, total int) {
	for _, td := range todos {
		switch td.Status {
		case "completed":
			done++
			total++
		case "canceled":
		default:
			total++
		}
	}
	return done, total
}

// TodoLine says in a line where the agent's list stands: the item it works on,
// else the next one. When the agent is not at work it names none, as the list
// may stay as it is, and says how many are left.
func TodoLine(todos []protocol.TodoItem, atWork bool) string {
	if !atWork {
		done, total := TodoProgress(todos)
		return fmt.Sprintf("%d left", total-done)
	}
	next := ""
	for _, td := range todos {
		if td.Status == "in_progress" {
			return td.Title
		}
		if td.Status == "pending" && next == "" {
			next = td.Title
		}
	}
	return next
}

// TodosLeft reports whether something is left to do. The line shows only then.
func TodosLeft(todos []protocol.TodoItem) bool {
	done, total := TodoProgress(todos)
	return total > done
}

// TodoMark returns the icon and the word for an item's status. An item is only
// in progress while the agent is at work.
func TodoMark(status string, atWork bool) (icon, word string) {
	switch {
	case status == "completed":
		return "checkmark.circle.fill", "Done"
	case status == "canceled":
		return "xmark.circle", "Canceled"
	case status == "in_progress" && atWork:
		return "circle.inset.filled", "In progress"
	}
	return "circle", "Open"
}
