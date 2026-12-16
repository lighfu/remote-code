package host

import (
	"bytes"
	"encoding/json"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	codexContextSystem = iota
	codexContextTools
	codexContextWorld
	codexContextDeveloper
	codexContextSummary
	codexContextMessages
	codexContextToolRuns
	codexContextReasoning
	codexContextImages
	codexContextCount
)

var codexContextLabels = [codexContextCount]contextCategoryLabel{
	codexContextSystem:    {"codex_system", "System prompt (Codex basic instructions)"},
	codexContextTools:     {"codex_tools", "Tool definitions"},
	codexContextWorld:     {"codex_world", "Environment info (AGENTS.md, etc.)"},
	codexContextDeveloper: {"codex_developer", "Developer instructions (permissions, mode, etc.)"},
	codexContextSummary:   {"codex_summary", "Previous conversation summary"},
	codexContextMessages:  {"codex_messages", "Conversation"},
	codexContextToolRuns:  {"codex_toolRuns", "Tool execution (calls and results)"},
	codexContextReasoning: {"codex_reasoning", "Thinking"},
	codexContextImages:    {"codex_images", "Images"},
}

type codexContextWeights struct {
	weights    [codexContextCount]int64
	worldSizes map[string]int64
}

type codexJSONStringSize int64

func (size *codexJSONStringSize) UnmarshalJSON(raw []byte) error {
	*size = 0
	if len(raw) < 2 || raw[0] != '"' {
		return nil
	}
	if bytes.IndexByte(raw, '\\') < 0 && utf8.Valid(raw) {
		*size = codexJSONStringSize(len(raw) - 2)
		return nil
	}
	var value string
	err := json.Unmarshal(raw, &value)
	*size = codexJSONStringSize(len(value))
	return err
}

// Most rollout rows carry message text, tool output or images. Context estimates
// only need the item type, role and image lengths for those rows.
func (s *analyticsState) readCodexContextLine(line []byte) bool {
	var row struct {
		Type    string `json:"type"`
		Payload struct {
			Type               string               `json:"type"`
			Role               string               `json:"role"`
			Message            codexJSONStringSize  `json:"message"`
			ReplacementHistory []codexCompactedItem `json:"replacement_history"`
			Content            []struct {
				Type     string              `json:"type"`
				ImageURL codexJSONStringSize `json:"image_url"`
			} `json:"content"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &row); err != nil {
		return false // Older record shapes still use the general decoder.
	}
	switch row.Payload.Type {
	case "thread_settings_applied", "token_count", "token_usage_record":
		return false
	}
	switch row.Type {
	case "compacted":
		s.codexContext.replaceHistory(int64(row.Payload.Message), func() {
			for _, item := range row.Payload.ReplacementHistory {
				s.codexContext.addItemWeight(item.kind, item.role, item.size, item.images, item.imageBytes)
			}
		})
		return true
	case "session_meta", "world_state", "turn_context", "token_usage_record":
		return false
	}
	if row.Type == "response_item" {
		var images, imageBytes int64
		for _, part := range row.Payload.Content {
			if part.Type == "input_image" {
				images++
				imageBytes += int64(part.ImageURL)
			}
		}
		s.codexContext.addItemWeight(row.Payload.Type, row.Payload.Role, int64(len(line)), images, imageBytes)
	}
	return true
}

type codexCompactedItem struct {
	kind, role               string
	size, images, imageBytes int64
}

// Decode one replacement item at a time so a long transcript does not keep all
// its images and tool outputs resident until the entire record is projected.
func (i *codexCompactedItem) UnmarshalJSON(raw []byte) error {
	*i = codexCompactedItem{}
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var item M
	if err := json.Unmarshal(raw, &item); err != nil {
		return err
	}
	i.kind, i.role = S(item, "type"), S(item, "role")
	if i.kind == "" {
		return nil
	}
	if i.kind == "message" || i.kind == "agent_message" {
		for _, part := range maps(item["content"]) {
			if S(part, "type") != "input_image" {
				continue
			}
			i.images++
			url := S(part, "image_url")
			if url != "" && plainJSONASCII(url) {
				// An unchanged ASCII value contributes exactly its byte length
				// to the encoding, which would be removed by addItemWeight.
				part["image_url"] = ""
			} else {
				i.imageBytes += int64(len(url))
			}
		}
	}
	encoded, err := json.Marshal(item)
	i.size = int64(len(encoded))
	return err
}

func plainJSONASCII(value string) bool {
	for i := range len(value) {
		switch ch := value[i]; {
		case ch < ' ' || ch > '~', ch == '"', ch == '\\', ch == '<', ch == '>', ch == '&':
			return false
		}
	}
	return true
}

func (c *codexContextWeights) replaceHistory(summarySize int64, addItems func()) {
	clear(c.weights[codexContextDeveloper:])
	addItems()
	if c.weights[codexContextSummary] == 0 {
		c.weights[codexContextSummary] = summarySize
	}
}

func (c *codexContextWeights) record(kind string, payload M, size int64) {
	switch kind {
	case "session_meta":
		base := payload["base_instructions"]
		if text, ok := base.(string); ok {
			c.weights[codexContextSystem] = int64(len(text))
		} else if text := S(providerMap(base), "text"); text != "" {
			c.weights[codexContextSystem] = int64(len(text))
		}
	case "response_item":
		c.addItem(payload, size)
	case "world_state":
		state := providerMap(payload["state"])
		if payload["state"] == nil {
			c.weights[codexContextWorld] = size
			return
		}
		if B(payload, "full") || c.worldSizes == nil {
			c.worldSizes = make(map[string]int64, len(state))
		}
		for key, value := range state {
			if value == nil {
				delete(c.worldSizes, key)
			} else if encoded, err := json.Marshal(value); err == nil {
				c.worldSizes[key] = int64(len(key) + len(encoded))
			}
		}
		c.weights[codexContextWorld] = 0
		for _, weight := range c.worldSizes {
			c.weights[codexContextWorld] += weight
		}
	case "compacted":
		// The replacement history supersedes the previous conversation window.
		c.replaceHistory(int64(len(S(payload, "message"))), func() {
			for _, item := range maps(payload["replacement_history"]) {
				if encoded, err := json.Marshal(item); err == nil {
					c.addItem(item, int64(len(encoded)))
				}
			}
		})
	}
}

func (c *codexContextWeights) addItem(item M, size int64) {
	var images, imageBytes int64
	for _, part := range maps(item["content"]) {
		if S(part, "type") == "input_image" {
			images++
			imageBytes += int64(len(S(part, "image_url")))
		}
	}
	c.addItemWeight(S(item, "type"), S(item, "role"), size, images, imageBytes)
}

func (c *codexContextWeights) addItemWeight(kind, role string, size, images, imageBytes int64) {
	switch kind {
	case "":
		return
	case "additional_tools":
		c.weights[codexContextTools] = size
	case "message", "agent_message":
		category := codexContextMessages
		switch role {
		case "developer":
			category = codexContextDeveloper
		case "system":
			// Some rollout formats include the system text in a response item.
			category = codexContextSystem
		}
		// Estimate one image at 1,500 tokens so base64 size cannot dominate.
		c.weights[codexContextImages] += images * 6000
		size -= imageBytes
		if category == codexContextSystem {
			c.weights[category] = max(c.weights[category], size)
		} else {
			c.weights[category] += max(0, size)
		}
	case "reasoning":
		c.weights[codexContextReasoning] += int64(math.Round(float64(size) * 0.4))
	case "compaction", "compaction_summary", "summary":
		c.weights[codexContextSummary] += size
	default:
		if strings.Contains(kind, "call") || strings.Contains(kind, "output") || strings.Contains(kind, "search") || strings.Contains(kind, "shell") {
			c.weights[codexContextToolRuns] += size
		} else {
			c.weights[codexContextMessages] += size
		}
	}
}
