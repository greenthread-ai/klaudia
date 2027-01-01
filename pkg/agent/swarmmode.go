package agent

import (
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
)

// Swarm mode is a standing request to split work between sub-agents, until it
// is turned off. Like the permission mode (mode.go) it is told in the
// conversation when it changes, never in the system prompt, and the
// conversation is the record: a resume reads it back (SwarmMode), and after a
// compaction or /clear it is told again.

const (
	swarmHeader = "# Swarm mode: "

	swarmOnNote = swarmHeader + "on\n" +
		"The user wants work split between sub-agents wherever it divides, from now until they turn this off. " +
		"When a request has independent parts, give each to its own sub-agent without being asked:\n" +
		"- Launch them together, as several Agent calls in one reply, each with a short description that names its part. " +
		"Any past the limit wait their turn by themselves.\n" +
		"- Each prompt must be complete in itself, and say what to return.\n" +
		"- Reading and research: Explore or Plan, without run_in_background. Changes: general-purpose with " +
		"run_in_background, split so that no two touch the same files. Where there are no worktrees, make the changes " +
		"yourself unless a part is large.\n" +
		"- Check what comes back, account for all of it, and give one answer.\n" +
		"- In plan mode, research the areas the plan touches this way, then write the one plan yourself and mark which " +
		"of its steps are independent.\n" +
		"Each sub-agent costs tokens of its own, so do a small request, a quick lookup, or work whose steps follow from " +
		"each other yourself, and do not remark on it. Without an Agent tool, ignore this."

	swarmOffNote = swarmHeader + "off\n" +
		"Swarm mode is off. Use sub-agents only as you would have without it."
)

// SwarmMode reports whether the conversation was last told swarm mode is on.
func SwarmMode(messages []anthropic.BetaMessageParam) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role != anthropic.BetaMessageParamRoleUser {
			continue
		}
		for j := len(messages[i].Content) - 1; j >= 0; j-- {
			if b := messages[i].Content[j].OfText; b != nil && strings.HasPrefix(b.Text, swarmHeader) {
				return strings.HasPrefix(b.Text, swarmHeader+"on\n")
			}
		}
	}
	return false
}

// tellSwarm adds a note to msg, a user message about to be sent and recorded,
// when swarm mode differs from what the conversation was last told. A nil on is
// a frontend without the setting, which leaves the conversation as it is.
func tellSwarm(history []anthropic.BetaMessageParam, msg *anthropic.BetaMessageParam, on func() bool) {
	if on == nil {
		return
	}
	now := on()
	if now == SwarmMode(history) {
		return
	}
	note := swarmOffNote
	if now {
		note = swarmOnNote
	}
	msg.Content = append(msg.Content, anthropic.NewBetaTextBlock(note))
}
