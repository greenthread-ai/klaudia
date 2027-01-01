package session

import (
	"bytes"
	"encoding/json"
	"os"
)

// SubtypeRequestPrefix records the system prompt and tool definitions a
// conversation is sent with, in Content, as agent.Prefix writes them. A resume
// hands the lines back to it (RequestPrefix), so the conversation goes on
// with the same prefix, which its thinking blocks are bound to.
const SubtypeRequestPrefix = "request_prefix"

// RecordPrefix implements agent.PrefixRecorder.
func (t *Transcript) RecordPrefix(update json.RawMessage) error {
	return t.recordSystem(Entry{Subtype: SubtypeRequestPrefix, Content: string(update)})
}

// RequestPrefix returns every prefix update the transcript at path records, in
// order. Like DroppedThinking, it decodes only lines that name the subtype.
func RequestPrefix(path string) ([]json.RawMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	marker := []byte(`"` + SubtypeRequestPrefix + `"`)
	var out []json.RawMessage
	err = eachLine(f, func(line []byte) bool {
		if !bytes.Contains(line, marker) {
			return true
		}
		var e Entry
		if json.Unmarshal(line, &e) == nil && e.Type == "system" && e.Subtype == SubtypeRequestPrefix {
			out = append(out, json.RawMessage(e.Content))
		}
		return true
	})
	return out, err
}
