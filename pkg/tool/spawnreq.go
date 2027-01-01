package tool

import "context"

// SpawnRequest is what the Agent tool knows about a sub-agent launch that the
// Spawner interface's arguments do not carry: the tool call that asked for
// it, the short description the model gave, and — when the model is picking
// up a run an earlier process never finished — that run's id. It travels on
// the context so the Spawner signature, which other products implement,
// stays as it is.
type SpawnRequest struct {
	ToolUseID   string
	Description string
	// Resume names an earlier run to continue: its worktree, baseline, type
	// and task are reused instead of starting over.
	Resume string
	// Session is the launching conversation's session id (Context.Session).
	Session string
}

type spawnRequestKey struct{}

// WithSpawnRequest attaches r to ctx for the Spawner to read.
func WithSpawnRequest(ctx context.Context, r SpawnRequest) context.Context {
	return context.WithValue(ctx, spawnRequestKey{}, r)
}

// SpawnRequestFrom returns the request attached with WithSpawnRequest, or
// the zero value.
func SpawnRequestFrom(ctx context.Context) SpawnRequest {
	r, _ := ctx.Value(spawnRequestKey{}).(SpawnRequest)
	return r
}
