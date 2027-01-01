// Package agentrun keeps the record of sub-agent runs: one append-only JSON
// lines file per session under ~/.klaudia/agents, written as each run starts
// and as it ends, so a run the process never saw finish — killed, crashed,
// ended by an API failure, conflicted — can be found on the next start and
// its work picked up, merged or thrown away.
//
// The record holds the model's prompts, so it is private: the directory is
// 0700 and every file 0600, and Open tightens ones it finds looser. It does
// not grow without limit: Prune drops runs that are resolved and old, and
// unfinished ones whose work is gone.
//
// A session's file is owned by the process running that session, shown by an
// exclusive lock on <session>.lock held for the process's lifetime (flock
// where there is one, a pid file elsewhere). Unfinished skips a session
// another live process owns: its runs are not unfinished, they are running.
package agentrun

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/greenthread-ai/klaudia/internal/worktree"
	"github.com/greenthread-ai/klaudia/pkg/agent"
)

// Action is what the user (or a later run) did about an unfinished run.
type Action string

const (
	// Merged: its changes were adopted into the working tree.
	Merged Action = "merged"
	// Discarded: its worktree was removed.
	Discarded Action = "discarded"
	// Continued: a later run resumed it (the Agent tool's resume). The new
	// run is recorded in its own right.
	Continued Action = "continued"
	// Dismissed: a run with nothing to merge (read-only) the user let go.
	Dismissed Action = "dismissed"
	// Left: the user chose to leave it for now. It stays unfinished, but the
	// startup list no longer shows it — only a one-line count does.
	Left Action = "left"
	// Released: a continuation claimed the run (ClaimRun) and never
	// started, so the claim was given back. It settles nothing.
	Released Action = "released"
)

// resolves reports whether an action settles a run for good.
func (a Action) resolves() bool { return a != "" && a != Left && a != Released }

// How long a resolved run is kept, and how long an unfinished one with no
// worktree (a read-only run whose answer never came) is still offered.
const (
	keepResolved     = 7 * 24 * time.Hour
	keepWorktreeless = 30 * 24 * time.Hour
)

// entry is one line of a session file.
type entry struct {
	Kind   string          `json:"kind"` // "start", "end", "action"
	Run    string          `json:"run"`
	Start  *agent.RunStart `json:"start,omitempty"`
	End    *agent.RunEnd   `json:"end,omitempty"`
	Action Action          `json:"action,omitempty"`
	// AtExit: the run was interrupted because Klaudia was exiting.
	AtExit bool `json:"at_exit,omitempty"`
	// By is, on a Continued action, the session that claimed the run: a
	// claim whose continuation never recorded its start is void once that
	// session has no live owner.
	By   string    `json:"by,omitempty"`
	PID  int       `json:"pid,omitempty"`
	Time time.Time `json:"time"`
}

// Run is a recorded run as a scan found it.
type Run struct {
	agent.RunStart
	// Session is the session whose file holds the run.
	Session string
	// End is how it ended; nil when it never did (the process died).
	End *agent.RunEnd
	// AtExit: it was interrupted because Klaudia exited.
	AtExit bool
	// Action is the last thing done about it, "" for nothing.
	Action Action
	// claimedBy is the session whose claim set Action to Continued.
	claimedBy string
	// last is the time of the run's latest entry.
	last time.Time
}

// Unfinished reports whether the user lacks the run's work or answer: it
// never ended, or ended in a way that left them in its worktree, and
// nothing has resolved it since. Left runs are unfinished.
func (r Run) Unfinished() bool {
	if r.Action.resolves() {
		return false
	}
	return r.End == nil || r.End.Status.Unfinished()
}

// Left reports whether the user chose to leave it.
func (r Run) Left() bool { return r.Action == Left }

// HasWorktree reports whether the run has a checkout to merge or discard.
func (r Run) HasWorktree() bool { return r.Worktree != "" }

// How words how the run ended, for the user and the model.
func (r Run) How() string {
	if r.End == nil {
		return "crashed (Klaudia was killed or crashed while it ran)"
	}
	switch r.End.Status {
	case agent.RunError:
		return "failed: " + oneLine(r.End.Error)
	case agent.RunInterrupted:
		if r.AtExit {
			return "interrupted (Klaudia exited)"
		}
		return "stopped before it finished, with work in its worktree"
	case agent.RunStopped:
		return "stopped, with nothing to keep"
	case agent.RunConflicted:
		return "conflicted (some of its changes could not be applied)"
	case agent.RunAdoptFailed:
		return "merge failed: " + oneLine(r.End.Error)
	case agent.RunPanicked:
		return "crashed: " + oneLine(r.End.Error)
	}
	return string(r.End.Status)
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return clip(s, 160)
}

// clip caps s at n bytes on a rune boundary, marking the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - 3
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

// Store is the run record. It implements agent.RunRecorder and
// agent.RunClaimer. The zero value is not usable; call Open.
type Store struct {
	dir string
	// def is the session a run with no RunStart.Session is filed under.
	def string

	mu       sync.Mutex
	sessions map[string]string         // run id -> session, for Ended
	starts   map[string]agent.RunStart // runs in flight, for Ended to look in
	live     map[string]bool           // runs in flight in this process
	locks    map[string]*lock          // sessions this process owns
	// claimed holds runs ClaimRun took whose continuation has not started,
	// with the action they had before, for UnclaimRun to put back.
	claimed map[string]Action
	// releasing holds sessions Release was asked to drop while one of their
	// runs was still in flight; the last one's Ended drops the lock.
	releasing map[string]bool
	closing   bool
	idle      *sync.Cond // signalled when live empties
}

// Open opens the record in dir (~/.klaudia/agents), creating it 0700, and
// claims session as this process's. A failure to claim is returned with a
// usable Store: the record still works, it is just not protected from a
// second process scanning it.
func Open(dir, session string) (*Store, error) {
	s := &Store{dir: dir, def: session, sessions: map[string]string{},
		starts: map[string]agent.RunStart{}, claimed: map[string]Action{},
		live: map[string]bool{}, locks: map[string]*lock{}, releasing: map[string]bool{}}
	s.idle = sync.NewCond(&s.mu)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return s, err
	}
	tighten(dir)
	if session == "" {
		return s, nil
	}
	return s, s.Claim(session)
}

// tighten makes the directory 0700 and its files 0600 if they are looser.
func tighten(dir string) {
	if fi, err := os.Stat(dir); err == nil && fi.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(dir, 0o700)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o077 != 0 {
			_ = os.Chmod(filepath.Join(dir, e.Name()), 0o600)
		}
	}
}

// Claim takes session's lock for the rest of this process (or until Close).
// Claiming a session this process already owns does nothing. It fails when
// another live process owns it.
func (s *Store) Claim(session string) error {
	if session == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locks[session] != nil {
		return nil
	}
	l, err := acquire(s.lockPath(session))
	if err != nil {
		return fmt.Errorf("sub-agent record for session %s: %w", session, err)
	}
	s.locks[session] = l
	return nil
}

// Release gives up this process's claim on session before the process ends,
// so another Klaudia's scan sees its unfinished runs again (an ACP thread the
// editor closed). While one of the session's runs is still in flight the lock
// is kept until that run records its end: a live run must never read as a
// crashed one elsewhere. The Store's own session (Open's) is never released —
// it is where runs without a session are filed — nor is anything after Close.
func (s *Store) Release(session string) {
	if s == nil || session == "" || session == s.def {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.live {
		if s.sessions[id] == session {
			s.releasing[session] = true
			return
		}
	}
	s.releaseLocked(session)
}

// releaseLocked drops session's lock. The caller holds s.mu.
func (s *Store) releaseLocked(session string) {
	delete(s.releasing, session)
	if l := s.locks[session]; l != nil {
		l.release()
		delete(s.locks, session)
	}
}

// Close waits up to wait for runs still in flight to record their end — the
// background ones are cancelled as the process exits, and their end is what
// tells the next start they were interrupted — then releases every lock.
// Ends that arrive after Close starts are marked as interrupted at exit.
func (s *Store) Close(wait time.Duration) {
	s.mu.Lock()
	s.closing = true
	if len(s.live) > 0 && wait > 0 {
		timer := time.AfterFunc(wait, func() {
			s.mu.Lock()
			s.idle.Broadcast()
			s.mu.Unlock()
		})
		deadline := time.Now().Add(wait)
		for len(s.live) > 0 && time.Now().Before(deadline) {
			s.idle.Wait()
		}
		timer.Stop()
	}
	for id, l := range s.locks {
		l.release()
		delete(s.locks, id)
	}
	s.mu.Unlock()
}

// Closing marks the process as exiting: runs that end from now on were
// interrupted by the exit, and are recorded so. Close implies it; call this
// earlier, before cancelling the runs, so the mark is not raced.
func (s *Store) Closing() {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
}

// Exiting reports whether Closing was called (agent.ExitAware): a run the
// exit cuts off is offered for recovery, so the spawner keeps its checkout
// even when it is empty.
func (s *Store) Exiting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closing
}

func (s *Store) path(session string) string {
	return filepath.Join(s.dir, session+".jsonl")
}

func (s *Store) lockPath(session string) string {
	return filepath.Join(s.dir, session+".lock")
}

// append writes one entry to session's file. The caller holds s.mu.
func (s *Store) append(session string, e entry) error {
	if session == "" {
		return errors.New("no session to record the run under")
	}
	e.PID = os.Getpid()
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path(session), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	// Written straight through: Started is meant to be on disk before the
	// child does any work, and a kill -9 leaves no buffer to flush.
	serr := f.Sync()
	cerr := f.Close()
	return errors.Join(werr, serr, cerr)
}

// Started records a run as it begins (agent.RunRecorder).
func (s *Store) Started(r agent.RunStart) {
	session := r.Session
	if session == "" {
		session = s.def
		r.Session = session
	}
	if r.Worktree != "" {
		_ = worktree.MarkRecorded(r.Worktree, r.ID)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[r.ID] = session
	s.starts[r.ID] = r
	s.live[r.ID] = true
	_ = s.append(session, entry{Kind: "start", Run: r.ID, Start: &r, Time: r.Time})
	if r.ResumedFrom != "" {
		// The earlier run is settled by this one, which carries its work
		// on and is recorded in its own right. ClaimRun has written that
		// already when it took the run; a continuation that was not claimed
		// (a recorder used without one) is written here.
		if _, ok := s.claimed[r.ResumedFrom]; ok {
			delete(s.claimed, r.ResumedFrom)
		} else if prev, ok := s.findLocked(r.ResumedFrom); ok {
			_ = s.append(prev.Session, entry{Kind: "action", Run: prev.ID, Action: Continued, By: session})
		}
	}
}

// Ended records how a run ended (agent.RunRecorder).
//
// A run stopped on purpose — Esc, /stopjob, the lead's KillShell; anything
// but Klaudia exiting — that left nothing to keep is recorded as
// agent.RunStopped, which is finished: nothing to merge, and no answer the
// user was still owed. One with changes or commits in its checkout stays
// interrupted and is offered, and so is any run an exit cut off.
func (s *Store) Ended(id string, end agent.RunEnd) {
	s.mu.Lock()
	st, known := s.starts[id]
	deliberate := end.Status == agent.RunInterrupted && !s.closing
	s.mu.Unlock()
	if deliberate && known && nothingToKeep(st) {
		end.Status = agent.RunStopped
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.starts, id)
	session := s.sessions[id]
	if session == "" {
		session = s.def
	}
	atExit := s.closing && end.Status == agent.RunInterrupted
	_ = s.append(session, entry{Kind: "end", Run: id, End: &end, AtExit: atExit, Time: end.Time})
	delete(s.live, id)
	if s.releasing[session] {
		busy := false
		for other := range s.live {
			if s.sessions[other] == session {
				busy = true
				break
			}
		}
		if !busy {
			s.releaseLocked(session)
		}
	}
	if len(s.live) == 0 {
		s.idle.Broadcast()
	}
}

// Record notes what the user did about a run. It is written to the file of
// the session that holds the run.
func (s *Store) Record(r Run, a Action) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := r.Session
	if session == "" {
		session = s.def
	}
	return s.append(session, entry{Kind: "action", Run: r.ID, Action: a})
}

// Find returns a recorded run by id, from any session: a run continued in a
// new session was recorded under the old one.
func (s *Store) Find(id string) (Run, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findLocked(id)
}

func (s *Store) findLocked(id string) (Run, bool) {
	if session, ok := s.sessions[id]; ok {
		if r, ok := readRuns(s.path(session))[id]; ok {
			return *r, true
		}
	}
	for _, session := range s.sessionFiles() {
		if r, ok := readRuns(s.path(session))[id]; ok {
			return *r, true
		}
	}
	return Run{}, false
}

// sessionFiles lists the sessions with a file in the record.
func (s *Store) sessionFiles() []string {
	ents, _ := os.ReadDir(s.dir)
	var out []string
	for _, e := range ents {
		if name, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok && e.Type().IsRegular() {
			out = append(out, name)
		}
	}
	return out
}

// ownedElsewhere reports whether another live process owns session. The
// caller holds s.mu.
func (s *Store) ownedElsewhere(session string) bool {
	if s.locks[session] != nil {
		return false
	}
	return heldElsewhere(s.lockPath(session))
}

// Unfinished lists the unfinished runs started from projectRoot, in every
// session no other live Klaudia owns, oldest first. Left runs are included
// (Run.Left says so); a run in flight in this process is not.
func (s *Store) Unfinished(projectRoot string) []Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := s.allRunsLocked()
	var out []Run
	for _, session := range s.sessionFiles() {
		if s.ownedElsewhere(session) {
			continue
		}
		for _, r := range readRuns(s.path(session)) {
			s.voidStaleClaimLocked(r, all)
			if s.live[r.ID] || !r.Unfinished() || !sameDir(r.Dir, projectRoot) {
				continue
			}
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out
}

// Session lists session's unfinished runs, left ones included, oldest first —
// what a resumed conversation's model is told about.
func (s *Store) Session(session string) []Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := s.allRunsLocked()
	var out []Run
	for _, r := range readRuns(s.path(session)) {
		s.voidStaleClaimLocked(r, all)
		if !s.live[r.ID] && r.Unfinished() {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out
}

// allRunsLocked reads every session's runs.
func (s *Store) allRunsLocked() []*Run {
	var all []*Run
	for _, session := range s.sessionFiles() {
		for _, r := range readRuns(s.path(session)) {
			all = append(all, r)
		}
	}
	return all
}

// continuer is the latest recorded run that continues id.
func continuer(all []*Run, id string) (*Run, bool) {
	var c *Run
	for _, r := range all {
		if r.ResumedFrom == id && (c == nil || r.Time.After(c.Time)) {
			c = r
		}
	}
	return c, c != nil
}

// voidStaleClaimLocked undoes, in r, a Continued that settles nothing: a
// claim (ClaimRun) whose continuation never recorded its start, made by a
// session with no live owner now — the process that claimed it died while
// the continuation waited for a slot. Without this the run would be hidden
// for good with its work still in its checkout.
func (s *Store) voidStaleClaimLocked(r *Run, all []*Run) {
	if r.Action != Continued || r.claimedBy == "" {
		return
	}
	if _, ok := continuer(all, r.ID); ok {
		return
	}
	if _, ok := s.claimed[r.ID]; ok || s.locks[r.claimedBy] != nil || s.ownedElsewhere(r.claimedBy) {
		return
	}
	r.Action = ""
}

// liveLocked reports whether a recorded run may still be running: in flight
// in this process, or never ended in a session another live process owns.
func (s *Store) liveLocked(r *Run) bool {
	if s.live[r.ID] {
		return true
	}
	return r.End == nil && s.ownedElsewhere(r.Session)
}

func sameDir(a, b string) bool {
	if b == "" {
		return true
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// readRuns folds a session file into its runs. A line that does not parse —
// the torn last line of a killed process — is skipped.
func readRuns(path string) map[string]*Run {
	runs := map[string]*Run{}
	f, err := os.Open(path)
	if err != nil {
		return runs
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var e entry
		if json.Unmarshal(line, &e) != nil || e.Run == "" {
			continue
		}
		r := runs[e.Run]
		switch e.Kind {
		case "start":
			if e.Start == nil {
				continue
			}
			r = &Run{RunStart: *e.Start, Session: strings.TrimSuffix(filepath.Base(path), ".jsonl")}
			runs[e.Run] = r
		case "end":
			// A line with no end object (torn, or hand-edited) is skipped:
			// this runs at startup, and one bad line must not stop it.
			if r == nil || e.End == nil {
				continue
			}
			end := *e.End
			r.End, r.AtExit = &end, e.AtExit
		case "action":
			if r == nil {
				continue
			}
			r.Action, r.claimedBy = e.Action, e.By
		default:
			continue
		}
		if e.Time.After(r.last) {
			r.last = e.Time
		}
	}
	return runs
}

// Prune keeps the record bounded. In every session file no other live
// process owns, it drops a run that is resolved and older than a week, one
// that is unfinished but whose worktree is gone, and one with no worktree
// that is unfinished and older than 30 days; a file left with no runs is
// deleted (with its lock file), and one with fewer is rewritten.
func (s *Store) Prune() {
	s.prune(time.Now())
}

func (s *Store) prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, session := range s.sessionFiles() {
		if s.ownedElsewhere(session) {
			continue
		}
		path := s.path(session)
		runs := readRuns(path)
		drop := map[string]bool{}
		for id, r := range runs {
			if s.live[id] {
				continue
			}
			switch {
			case !r.Unfinished():
				drop[id] = now.Sub(r.last) > keepResolved
			case r.Worktree != "":
				_, err := os.Stat(r.Worktree)
				drop[id] = errors.Is(err, os.ErrNotExist)
			default:
				drop[id] = now.Sub(r.last) > keepWorktreeless
			}
		}
		n := 0
		for _, d := range drop {
			if d {
				n++
			}
		}
		switch {
		case len(runs) == 0 && s.locks[session] == nil:
			if fi, err := os.Stat(path); err == nil && now.Sub(fi.ModTime()) > keepResolved {
				_ = os.Remove(path)
				_ = os.Remove(s.lockPath(session))
			}
		case n == 0:
			continue
		case n == len(runs) && s.locks[session] == nil:
			_ = os.Remove(path)
			_ = os.Remove(s.lockPath(session))
		default:
			_ = rewrite(path, func(e entry) bool { return !drop[e.Run] })
		}
	}
}

// rewrite keeps only the lines of path that keep accepts, atomically.
func rewrite(path string, keep func(entry) bool) error {
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	for _, line := range bytes.Split(body, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e entry
		if json.Unmarshal(line, &e) != nil || !keep(e) {
			continue
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".prune-*")
	if err != nil {
		return err
	}
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(out.Bytes()); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

var errOwned = errors.New("another running Klaudia owns it")
