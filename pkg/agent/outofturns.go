package agent

import (
	"fmt"

	"github.com/anthropics/anthropic-sdk-go"
)

const outOfTurnsHeader = "# Turn limit reached"

// tellOutOfTurns asks a sub-agent that has used its last turn for its report,
// in the message carrying its last tool results. The loop then allows one more
// request, and runs no tools it asks for.
//
// Only a sub-agent's final reply reaches anyone. One stopped straight after a
// batch of tools had usually said nothing yet, so everything it had read was
// lost: measured in a live swarm, 50 turns and 1.43M input tokens for an empty
// result. The main loop needs none of this, as its work is on the screen.
func tellOutOfTurns(msg *anthropic.BetaMessageParam, limit int) {
	msg.Content = append(msg.Content, anthropic.NewBetaTextBlock(fmt.Sprintf(
		"%s\nAn automatic note. You have used all %d of your turns, and any further tool call will not "+
			"run. Reply now with your final report: what you found or finished, with the detail you were "+
			"asked for, and what you did not get to.", outOfTurnsHeader, limit)))
}
