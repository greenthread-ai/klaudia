package trust

import "testing"

// The file a mostly read-only program is told to write is judged by the host
// gate like a redirection's.
func TestHostGateSeesFilesReadersWrite(t *testing.T) {
	roots := Roots{Home: "/Users/u", Project: []string{"/Users/u/proj"}}
	for _, cmd := range []string{
		"echo x >&/Users/u/.zshrc",
		"git log -1 --output=/Users/u/.zshrc",
		"git -C sub log --output ~/.zshrc",
		"sed -I '' s/a/b/ /Users/u/.zshrc",
		"sed -n '1w /Users/u/.zshrc' f",
		"uniq in /Users/u/.zshrc",
		"xxd in ~/.zshrc",
	} {
		asked := false
		for _, e := range ClassifyCommandIn(cmd, "/Users/u/proj", roots).Effects {
			asked = asked || e.Zone == ZoneHost && e.Kind == KindWrite
		}
		if !asked {
			t.Errorf("%q: no write outside the project seen", cmd)
		}
	}
	for _, cmd := range []string{"uniq /Users/u/.zshrc", "git log --oneline 2>&1", "sed -n 1,5p /Users/u/.zshrc"} {
		if as := ClassifyCommandIn(cmd, "/Users/u/proj", roots); len(as.Effects) != 0 {
			t.Errorf("%q: %+v", cmd, as.Effects)
		}
	}
}
