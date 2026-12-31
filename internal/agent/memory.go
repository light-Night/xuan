package agent

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"
)

// maxMemoryCandidates bounds how many facts a single task may suggest.
const maxMemoryCandidates = 3

// maxCandidateRunes keeps a suggestion short enough to be a fact, not a task.
const maxCandidateRunes = 300

// memoryTriggers mark sentences where the user explicitly asks Xuan to
// remember something or states a lasting preference. Matching is deliberately
// conservative: a suggestion is only a candidate the user still confirms, but
// noisy prompts would be annoying.
var memoryTriggers = []string{
	"记住", "记一下", "以后", "下次", "从现在起", "今后",
	"我一直", "我总是", "我习惯", "我喜欢", "我不喜欢",
	"我偏好", "我倾向", "我更愿意", "我的名字", "我叫", "我是",
	"remember", "from now on", "always", "never",
	"i prefer", "i like", "i don't like", "my name",
}

// memoryCandidates extracts up to limit explicit preferences from the user's
// own prompt. Only the prompt is scanned: answers and tool results are
// untrusted data and must never seed a memory.
func memoryCandidates(prompt string, limit int) []string {
	if limit <= 0 {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, sentence := range splitSentences(prompt) {
		sentence = strings.TrimSpace(sentence)
		if n := utf8.RuneCountInString(sentence); n < 4 || n > maxCandidateRunes {
			continue
		}
		if !hasMemoryTrigger(sentence) {
			continue
		}
		key := strings.ToLower(strings.Join(strings.Fields(sentence), ""))
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, sentence)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func splitSentences(prompt string) []string {
	return strings.FieldsFunc(prompt, func(r rune) bool {
		switch r {
		case '。', '！', '？', '!', '?', '\n', ';', '；':
			return true
		}
		return false
	})
}

func hasMemoryTrigger(sentence string) bool {
	lower := strings.ToLower(sentence)
	for _, trigger := range memoryTriggers {
		if strings.Contains(lower, trigger) {
			return true
		}
	}
	return false
}

// suggestMemories runs after a task completes. It is best-effort: the caller
// uses a short independent context so a finished task's cancellation cannot
// lose the suggestion, and any error is ignored.
func (c *Controller) suggestMemories(taskID, prompt string) {
	candidates := memoryCandidates(prompt, maxMemoryCandidates)
	if len(candidates) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = c.Knowledge.SuggestMemories(ctx, taskID, candidates)
}
