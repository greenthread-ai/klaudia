package agentrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/greenthread-ai/klaudia/internal/worktree"
)

// Projects that are not the plain top of a repository: each layout's
// sub-agent checkout must merge into, discard from and resume against the
// project itself — the directory worktree.New was given — never the main
// checkout git's common dir points at, and a checkout of another repository
// must still be refused.

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git -C %s %v: %s", dir, args, out)
	}
}

// commitIn makes a first commit, with one tracked file, in a fresh repository.
func commitIn(t *testing.T, dir string) {
	t.Helper()
	gitIn(t, dir, "config", "user.name", "T")
	gitIn(t, dir, "config", "user.email", "t@e")
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "sub", "tracked.txt"), []byte("t\n"), 0o644)
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "x")
}

// layouts returns, for each layout, the project directory and the
// directories that must never receive the project's work.
func layouts(t *testing.T) map[string]struct{ project, main string } {
	root := gitRepo(t) // sets the config root once
	os.MkdirAll(filepath.Join(root, "sub"), 0o755)
	os.WriteFile(filepath.Join(root, "sub", "tracked.txt"), []byte("t\n"), 0o644)
	gitIn(t, root, "add", ".")
	gitIn(t, root, "commit", "-q", "-m", "sub")

	nested := filepath.Join(root, ".klaudia", "wt", "x")
	gitIn(t, root, "worktree", "add", "-q", "--detach", nested)
	sibling := filepath.Join(t.TempDir(), "sibling")
	gitIn(t, root, "worktree", "add", "-q", "--detach", sibling)

	// A bare repository with a linked worktree as the project.
	src := t.TempDir()
	gitIn(t, src, "init", "-q")
	commitIn(t, src)
	bare := filepath.Join(t.TempDir(), "bare.git")
	if out, err := exec.Command("git", "clone", "-q", "--bare", src, bare).CombinedOutput(); err != nil {
		t.Fatalf("clone --bare: %s", out)
	}
	bareWT := filepath.Join(t.TempDir(), "bare-wt")
	gitIn(t, bare, "worktree", "add", "-q", "--detach", bareWT)
	gitIn(t, bareWT, "config", "user.name", "T")
	gitIn(t, bareWT, "config", "user.email", "t@e")

	// A separate git dir, with a linked worktree as the project.
	sepMain := filepath.Join(t.TempDir(), "sep")
	if out, err := exec.Command("git", "init", "-q", "--separate-git-dir="+filepath.Join(t.TempDir(), "sep.git"), sepMain).CombinedOutput(); err != nil {
		t.Fatalf("init --separate-git-dir: %s", out)
	}
	commitIn(t, sepMain)
	sepWT := filepath.Join(t.TempDir(), "sep-wt")
	gitIn(t, sepMain, "worktree", "add", "-q", "--detach", sepWT)

	return map[string]struct{ project, main string }{
		"nested linked worktree":          {nested, root},
		"linked worktree beside the main": {sibling, root},
		"subdirectory of the repository":  {filepath.Join(root, "sub"), ""},
		"bare repository's worktree":      {bareWT, ""},
		"separate git dir's worktree":     {sepWT, sepMain},
	}
}

func TestMergeDiscardResumeLandInTheProject(t *testing.T) {
	ctx := context.Background()
	for name, l := range layouts(t) {
		t.Run(name, func(t *testing.T) {
			agents := t.TempDir()
			s := open(t, agents, "now")

			// Merge: the work lands in the project, and only there.
			m := crashedRun(t, agents, l.project, "run_m")
			if _, err := s.Merge(ctx, m); err != nil {
				t.Fatalf("merge: %v", err)
			}
			if b, err := os.ReadFile(filepath.Join(l.project, "run_m.txt")); err != nil || string(b) != "run_m" {
				t.Errorf("merge did not reach the project %s: %v", l.project, err)
			}
			if l.main != "" {
				if _, err := os.Stat(filepath.Join(l.main, "run_m.txt")); err == nil {
					t.Errorf("merge wrote into the main checkout %s", l.main)
				}
			}

			// Discard: the checkout goes, the project is untouched.
			d := crashedRun(t, agents, l.project, "run_d")
			if err := s.Discard(ctx, d); err != nil {
				t.Fatalf("discard: %v", err)
			}
			if _, err := os.Stat(d.Worktree); !os.IsNotExist(err) {
				t.Errorf("discard left %s", d.Worktree)
			}

			// Resume: claimed, and reopened with the project as its root.
			r := crashedRun(t, agents, l.project, "run_r")
			prev, err := s.ClaimRun("run_r")
			if err != nil {
				t.Fatalf("claim: %v", err)
			}
			tr, err := worktree.Open(ctx, prev.Dir, prev.Worktree, prev.Baseline)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			if tr.Root != l.project {
				t.Errorf("reopened with root %s, want the project %s", tr.Root, l.project)
			}
			if _, err := tr.Adopt(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(l.project, "run_r.txt")); err != nil {
				t.Errorf("a resumed run's work did not reach the project: %v", err)
			}
			_ = r
		})
	}
}

// A checkout of another repository, sitting where the project's checkouts
// live, is still refused by merge, discard and resume, and left in place.
func TestACheckoutOfAnotherRepositoryIsRefused(t *testing.T) {
	ctx := context.Background()
	project := gitRepo(t)
	other := t.TempDir()
	gitIn(t, other, "init", "-q")
	commitIn(t, other)

	// Cut a real checkout for the project to learn where they live, then
	// put the other repository's worktree beside it.
	own, err := worktree.New(ctx, project, "general-purpose")
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(filepath.Dir(own.Dir), "general-purpose-foreign")
	gitIn(t, other, "worktree", "add", "-q", "--detach", foreign)
	base := strings.TrimSpace(run(t, foreign, "rev-parse", "HEAD"))

	agents := t.TempDir()
	s := open(t, agents, "now")
	for _, id := range []string{"run_fm", "run_fd", "run_fr"} {
		st := start(id, project)
		st.Worktree, st.Baseline = foreign, base
		s.Started(st)
		s.mu.Lock()
		delete(s.live, id)
		s.mu.Unlock()
	}
	r, _ := s.Find("run_fm")
	if _, err := s.Merge(ctx, r); err == nil {
		t.Error("merged another repository's checkout")
	}
	r, _ = s.Find("run_fd")
	if err := s.Discard(ctx, r); err == nil {
		t.Error("discarded another repository's checkout")
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("the other repository's checkout was deleted: %v", err)
	}
	if _, err := worktree.Open(ctx, project, foreign, base); err == nil {
		t.Error("reopened another repository's checkout for a resume")
	}
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return string(out)
}
