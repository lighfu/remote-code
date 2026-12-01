package host

import (
	"encoding/json"
	"math"
	"unicode/utf8"
)

const agyDefaultContextWindow = 1_048_576

const (
	agyContextUser = iota
	agyContextAssistant
	agyContextReasoning
	agyContextToolRuns
	agyContextSystem
	agyContextCount
)

var agyContextLabels = [agyContextCount]contextCategoryLabel{
	agyContextUser:      {"agy_user", "Conversation (You)"},
	agyContextAssistant: {"agy_assistant", "Conversation (Antigravity)"},
	agyContextReasoning: {"agy_reasoning", "Thinking"},
	agyContextToolRuns:  {"agy_toolRuns", "Tool execution (calls and results)"},
	agyContextSystem:    {"agy_system", "System notification"},
}

type agyContextWeights struct {
	weights      [agyContextCount]int64
	firstPrompt  float64
	initialChars int64
	model        string
}

func agyContentSize(value any) int64 {
	switch v := value.(type) {
	case nil:
		return 0
	case string:
		return int64(utf8.RuneCountInString(v))
	default:
		encoded, _ := json.Marshal(v)
		return int64(utf8.RuneCount(encoded))
	}
}

func (c *agyContextWeights) record(kind string, row M) {
	content := agyContentSize(row["content"])
	switch kind {
	case "USER_INPUT", "SYSTEM_MESSAGE":
		category := agyContextUser
		if kind == "SYSTEM_MESSAGE" {
			category = agyContextSystem
		}
		c.weights[category] += content
		if c.firstPrompt == 0 {
			c.initialChars += content
		}
	case "PLANNER_RESPONSE":
		c.weights[agyContextAssistant] += content
		c.weights[agyContextReasoning] += int64(math.Round(float64(agyContentSize(row["thinking"])) * 0.4))
		c.weights[agyContextToolRuns] += agyContentSize(row["tool_calls"])
		if model := S(row, "model"); !agyModelUnset(model) {
			c.model = model
		}
		if prompt := N(row, "input_tokens") + N(row, "cache_read_tokens"); c.firstPrompt == 0 && prompt > 0 {
			c.firstPrompt = prompt
		}
	default:
		c.weights[agyContextToolRuns] += content
	}
}

func (c agyContextWeights) categories(used int64, transcriptUsed float64) []M {
	if used <= 0 {
		return nil
	}
	var categories []M
	// The first prompt includes the system instructions and tool definitions.
	if transcriptUsed <= 0 {
		transcriptUsed = float64(used)
	}
	fixedEstimate := max(0, min(transcriptUsed, c.firstPrompt-math.Round(float64(c.initialChars)/4)))
	fixed := int64(math.Round(float64(used) * fixedEstimate / transcriptUsed))
	if fixed > 0 {
		categories = append(categories, contextCategory(contextCategoryLabel{"agy_base", "System prompt and tool definitions"}, fixed, "estimated"))
	}
	weighted := appendWeightedContext(categories, agyContextLabels[:], c.weights[:], float64(used-fixed))
	if len(weighted) == len(categories) && fixed > 0 && fixed < used {
		weighted = append(weighted, conversationContext(used-fixed))
	}
	return weighted
}
