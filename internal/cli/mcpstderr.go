package cli

// forwardMCPStderr reports whether stdio MCP servers' stderr is forwarded to
// Klaudia's own stderr.
//
// An embedder drains our stderr as a diagnostics channel, so embedded runs
// always forward. A plain headless -p or --loop run is read by a person or a
// script that wants only the answer: a server's routine logging there (a
// Python SDK listing every pydantic mismatch while declining the SEP-2575
// server/discover probe, before the client falls back to initialize) buried
// the result, though the TUI showed none of it. Those runs forward only with
// --verbose. The TUI owns the terminal and never forwards. Neither the
// KLAUDIA_MCP_STDERR log nor the stderr tail on a failed connect depends on
// this.
func forwardMCPStderr(interactive, embedded, verbose bool) bool {
	if interactive {
		return false
	}
	return embedded || verbose
}
