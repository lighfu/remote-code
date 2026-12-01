package host

import (
	"errors"
	"os"
	"regexp"
	"strings"
)

type claudeRewindPrompt struct{ UUID, Parent string }

var claudeMessageID = regexp.MustCompile(`(?i)^([a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12})(?::\d+)?$`)

func rewindText(text string) string { return strings.Join(strings.Fields(text), " ") }
func (p *nativeProvider) resolveClaudeRewind(rec *Record, index int) (claudeRewindPrompt, error) {
	path := p.transcriptPath(S(rec.Info, "externalId"))
	if path == "" {
		return claudeRewindPrompt{}, errors.New("This message was not found in the PC conversation history")
	}
	file, err := os.Open(path)
	if err != nil {
		return claudeRewindPrompt{}, err
	}
	defer file.Close()
	byID := map[string]M{}
	last := ""
	rows, scanErr := transcriptRows(file, false, nil)
	for _, row := range rows {
		id := S(row, "uuid")
		if id == "" {
			continue
		}
		kind, sidechain := S(row, "type"), B(row, "isSidechain")
		content := providerMap(row["message"])["content"]
		origin := providerMap(row["origin"])
		valid := kind == "user" && !B(row, "isMeta") && !sidechain && (len(origin) == 0 || S(origin, "kind") == "human") &&
			!hasClaudeToolResult(content)
		summary := M{"parentUuid": row["parentUuid"], "logicalParentUuid": row["logicalParentUuid"], "valid": valid}
		if valid {
			summary["text"] = rewindText(providerText(content))
		}
		byID[id] = summary
		if !sidechain && (kind == "user" || kind == "assistant" || kind == "system") {
			last = id
		}
	}
	if err := scanErr(); err != nil {
		return claudeRewindPrompt{}, err
	}
	target := rec.Entries[index]
	want := rewindText(S(target, "text"))
	var matches []string
	seen := claudeTranscriptChain(last, byID, func(id string) {
		if row := byID[id]; B(row, "valid") && S(row, "text") == want {
			matches = append(matches, id)
		}
	})
	if match := claudeMessageID.FindStringSubmatch(S(target, "id")); match != nil && seen[match[1]] && B(byID[match[1]], "valid") {
		return claudeRewindPrompt{match[1], S(byID[match[1]], "parentUuid")}, nil
	}
	occurrence := 0
	for _, entry := range rec.Entries[:index] {
		if S(entry, "kind") == "user" && rewindText(S(entry, "text")) == want {
			occurrence++
		}
	}
	if occurrence < len(matches) {
		id := matches[len(matches)-1-occurrence]
		return claudeRewindPrompt{id, S(byID[id], "parentUuid")}, nil
	}
	return claudeRewindPrompt{}, errors.New("This message was not found in the current PC conversation history")
}
