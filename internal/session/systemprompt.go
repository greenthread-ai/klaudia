package session

import (
	"bytes"
	"encoding/json"
	"os"
)

// SubtypeSystemPrompt records the system prompt a session runs under, in
// Content. Read and ReadForResume skip it; a resume reads it back through
// SystemPrompt.
//
// It exists because a thinking block's signature covers the system prompt.
// The prompt is rebuilt by every process, and it names the git branch and
// today's date and carries project instructions, MEMORY.md and KNOWLEDGE.md,
// all of which an autonomous run changes. A resume that sent a freshly built
// prompt invalidated every thinking block in the history at once. Measured on
// one goal session: three resumes dropped 87, 125 and 147 blocks, each the
// whole history since the one before, after the branch moved from main to two
// goal branches and the date rolled over.
const SubtypeSystemPrompt = "system_prompt"

// RecordSystemPrompt notes the system prompt this session's requests are sent
// with. The last one recorded is the one a resume reuses.
func (t *Transcript) RecordSystemPrompt(prompt string) error {
	return t.recordSystem(Entry{Subtype: SubtypeSystemPrompt, Content: prompt})
}

// SystemPrompt returns the last system prompt the transcript at path records,
// and false when it records none (a session written before the entry
// existed). Like DroppedThinking, it decodes only lines that name the subtype.
func SystemPrompt(path string) (string, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	marker := []byte(`"` + SubtypeSystemPrompt + `"`)
	var prompt string
	var found bool
	err = eachLine(f, func(line []byte) bool {
		if !bytes.Contains(line, marker) {
			return true
		}
		var e Entry
		if json.Unmarshal(line, &e) != nil || e.Type != "system" || e.Subtype != SubtypeSystemPrompt {
			return true
		}
		prompt, found = e.Content, true
		return true
	})
	return prompt, found, err
}
