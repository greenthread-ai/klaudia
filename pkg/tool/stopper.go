package tool

// BackgroundStopper is a BackgroundRunner that can also stop a run it
// started, by the id Start returned ("agent_3"). KillShell uses it so the
// lead of a round can stop a sub-agent that is stuck instead of waiting on it.
// Optional: a runner without it cannot be stopped from a tool, and KillShell
// says so.
//
// A stopped run still reports, as status "stopped" with whatever it had
// produced, through the same route as a finished one — so a turn waiting for
// its sub-agents hears it ended and does not wait on it for ever.
type BackgroundStopper interface {
	// Stop cancels the running run id and reports whether one was found
	// running.
	Stop(id string) bool
}
