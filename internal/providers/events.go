package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Preserve indexed fragments until the protocol has signalled completion.
// A truncated stream must not make a tool executable, even if its partial
// arguments happen to be valid JSON.
type output struct {
	emit    Emit
	tools   []Tool
	turn    int
	calls   map[int]*ToolCall
	usage   *Usage
	key     string
	pending string
}

func (o *output) recordUsage(prompt, completion, total int) {
	if prompt <= 0 && completion <= 0 && total <= 0 {
		return
	}
	if o.usage == nil {
		o.usage = &Usage{}
	}
	if prompt > 0 {
		o.usage.PromptTokens = prompt
	}
	if completion > 0 {
		o.usage.CompletionTokens = completion
	}
	sum := o.usage.PromptTokens + o.usage.CompletionTokens
	if total > sum {
		o.usage.TotalTokens = total
	} else {
		o.usage.TotalTokens = sum
	}
}

func (o *output) begin(index int, call ToolCall) error {
	if o.calls == nil {
		o.calls = make(map[int]*ToolCall)
	}
	if index < 0 || o.calls[index] != nil {
		return badToolIndex
	}
	if len(o.calls) >= 128 {
		return toolLimit
	}
	if call.ID == "" {
		call.ID = fmt.Sprintf("call_%d_%d", o.turn, index)
	}
	o.calls[index] = &call
	return nil
}

func (o *output) text(s string) error {
	// A custom endpoint might accidentally echo its authentication header.
	// Hold back possible key prefixes across SSE frame boundaries.
	if o.key != "" {
		s = o.pending + s
		if strings.Contains(s, o.key) {
			return ErrProtocol
		}
		n := min(len(s), len(o.key)-1)
		for n > 0 && !strings.HasSuffix(s, o.key[:n]) {
			n--
		}
		s, o.pending = s[:len(s)-n], s[len(s)-n:]
	}
	if s != "" {
		return o.emit(Delta{Text: s})
	}
	return nil
}

func (o *output) thought(s string) error {
	if s == "" {
		return nil
	}
	if o.key != "" && strings.Contains(s, o.key) {
		return ErrProtocol
	}
	return o.emit(Delta{Thought: s})
}

func (o *output) finish(ctx context.Context) error {
	indices := slices.Sorted(maps.Keys(o.calls))
	ids := make(map[string]bool)
	for _, i := range indices {
		c := o.calls[i]
		if ids[c.ID] {
			return badToolID
		}
		if !isObject(c.Arguments) {
			return badToolArgs
		}
		if !slices.ContainsFunc(o.tools, func(t Tool) bool { return t.Name == c.Name }) {
			return undeclaredTool
		}
		ids[c.ID] = true
		if raw, _ := json.Marshal(c); o.key != "" && bytes.Contains(raw, []byte(o.key)) {
			return ErrProtocol
		}
	}
	if o.pending != "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := o.emit(Delta{Text: o.pending}); err != nil {
			return err
		}
	}
	for _, i := range indices {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := o.emit(Delta{ToolCall: o.calls[i]}); err != nil {
			return err
		}
	}
	if o.usage != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		u := *o.usage
		if err := o.emit(Delta{Usage: &u}); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func (o *output) consume(kind Kind, data []byte) (bool, error) {
	switch kind {
	case Ollama:
		return o.ollama(data)
	case OpenAI:
		return o.openAI(data)
	case Anthropic:
		return o.anthropic(data)
	case Gemini:
		return o.gemini(data)
	}
	return false, ErrProtocol
}

func (o *output) ollama(data []byte) (bool, error) {
	var frame struct {
		Error           string
		Done            bool
		DoneReason      string `json:"done_reason"`
		PromptEvalCount int    `json:"prompt_eval_count"`
		EvalCount       int    `json:"eval_count"`
		Message         struct {
			Content  string
			Thinking string
			Calls    []struct {
				ID       string
				Function struct {
					Name      string
					Arguments json.RawMessage
				}
			} `json:"tool_calls"`
		}
	}
	if json.Unmarshal(data, &frame) != nil {
		return false, badFrame
	}
	if frame.Error != "" || frame.DoneReason == "length" {
		return false, ErrUpstream
	}
	o.recordUsage(frame.PromptEvalCount, frame.EvalCount, 0)
	for _, part := range frame.Message.Calls {
		call := ToolCall{ID: part.ID, Name: part.Function.Name, Arguments: part.Function.Arguments}
		// Accept a single JSON-encoded object as well as native Ollama
		// objects. Never join guesses across calls or execute fragments.
		if len(call.Arguments) > 0 && call.Arguments[0] == '"' {
			var raw string
			if json.Unmarshal(call.Arguments, &raw) != nil || !isObject([]byte(raw)) {
				return false, badToolArgs
			}
			call.Arguments = json.RawMessage(raw)
		}
		if err := o.begin(len(o.calls), call); err != nil {
			return false, err
		}
	}
	if err := o.thought(frame.Message.Thinking); err != nil {
		return false, err
	}
	return frame.Done, o.text(frame.Message.Content)
}

func (o *output) openAI(data []byte) (bool, error) {
	if bytes.Equal(data, []byte("[DONE]")) {
		return true, nil
	}
	var frame struct {
		Error   json.RawMessage
		Usage   *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
		Choices []struct {
			Index        int
			FinishReason string `json:"finish_reason"`
			Delta        struct {
				Content          string
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
				Calls            []struct {
					Index    int
					ID       string
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
		}
	}
	if json.Unmarshal(data, &frame) != nil {
		return false, badFrame
	}
	if frame.Error != nil && string(frame.Error) != "null" {
		return false, ErrUpstream
	}
	if u := frame.Usage; u != nil {
		o.recordUsage(u.PromptTokens, u.CompletionTokens, u.TotalTokens)
	}
	for _, choice := range frame.Choices {
		if choice.Index != 0 {
			continue
		}
		switch choice.FinishReason {
		case "", "stop", "tool_calls":
		default:
			return false, ErrUpstream
		}
		for _, part := range choice.Delta.Calls {
			if o.calls[part.Index] == nil {
				if err := o.begin(part.Index, ToolCall{ID: part.ID}); err != nil {
					return false, err
				}
			}
			call := o.calls[part.Index]
			if part.ID != "" && call.ID != part.ID {
				return false, badToolID
			}
			call.Name += part.Function.Name
			call.Arguments = append(call.Arguments, part.Function.Arguments...)
		}
		if err := o.thought(choice.Delta.ReasoningContent); err != nil {
			return false, err
		}
		if err := o.thought(choice.Delta.Reasoning); err != nil {
			return false, err
		}
		if err := o.text(choice.Delta.Content); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (o *output) anthropic(data []byte) (bool, error) {
	var frame struct {
		Type    string
		Index   int
		Message struct {
			Usage struct {
				InputTokens              int `json:"input_tokens"`
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
				CacheReadInputTokens     int `json:"cache_read_input_tokens"`
				OutputTokens             int `json:"output_tokens"`
			} `json:"usage"`
		} `json:"message"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
		Block struct {
			Type, ID, Name, Text, Thinking string
			Input                          json.RawMessage
		} `json:"content_block"`
		Delta struct {
			Type, Text, Thinking string
			Partial              string `json:"partial_json"`
			StopReason           string `json:"stop_reason"`
		}
	}
	if json.Unmarshal(data, &frame) != nil {
		return false, badFrame
	}
	switch frame.Type {
	case "error":
		return false, ErrUpstream
	case "message_start":
		u := frame.Message.Usage
		o.recordUsage(u.InputTokens+u.CacheCreationInputTokens+u.CacheReadInputTokens, u.OutputTokens, 0)
	case "content_block_start":
		switch frame.Block.Type {
		case "text":
			return false, o.text(frame.Block.Text)
		case "thinking":
			return false, o.thought(frame.Block.Thinking)
		case "tool_use":
			return false, o.begin(frame.Index, ToolCall{
				ID: frame.Block.ID, Name: frame.Block.Name, Arguments: frame.Block.Input,
			})
		}
	case "content_block_delta":
		switch frame.Delta.Type {
		case "text_delta":
			return false, o.text(frame.Delta.Text)
		case "thinking_delta":
			return false, o.thought(frame.Delta.Thinking)
		case "input_json_delta":
			call := o.calls[frame.Index]
			if call == nil {
				return false, badToolIndex
			}
			if string(call.Arguments) == "{}" {
				call.Arguments = nil
			}
			call.Arguments = append(call.Arguments, frame.Delta.Partial...)
		}
	case "message_delta":
		o.recordUsage(frame.Usage.InputTokens, frame.Usage.OutputTokens, 0)
		switch frame.Delta.StopReason {
		case "", "end_turn", "stop_sequence", "tool_use":
		default:
			return false, ErrUpstream
		}
	case "message_stop":
		return true, nil
	}
	return false, nil
}

func (o *output) gemini(data []byte) (bool, error) {
	var frame struct {
		Error          json.RawMessage
		PromptFeedback struct{ BlockReason string }
		UsageMetadata  *struct {
			PromptTokenCount     int `json:"promptTokenCount"`
			CandidatesTokenCount int `json:"candidatesTokenCount"`
			ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
			TotalTokenCount      int `json:"totalTokenCount"`
		} `json:"usageMetadata"`
		Candidates []struct {
			Index        int
			FinishReason string
			Content      struct {
				Parts []struct {
					Text, ThoughtSignature string
					Thought                bool
					FunctionCall           *struct {
						ID, Name string
						Args     json.RawMessage
					}
				}
			}
		}
	}
	if json.Unmarshal(data, &frame) != nil {
		return false, badFrame
	}
	if frame.Error != nil || frame.PromptFeedback.BlockReason != "" {
		return false, ErrUpstream
	}
	if u := frame.UsageMetadata; u != nil {
		comp := u.CandidatesTokenCount + u.ThoughtsTokenCount
		if comp == 0 && u.TotalTokenCount > u.PromptTokenCount {
			comp = u.TotalTokenCount - u.PromptTokenCount
		}
		o.recordUsage(u.PromptTokenCount, comp, u.TotalTokenCount)
	}
	for _, candidate := range frame.Candidates {
		if candidate.Index != 0 {
			continue
		}
		if candidate.FinishReason != "" && candidate.FinishReason != "STOP" {
			return false, ErrUpstream
		}
		for _, part := range candidate.Content.Parts {
			if part.Thought {
				if err := o.thought(part.Text); err != nil {
					return false, err
				}
				continue
			}
			if err := o.text(part.Text); err != nil {
				return false, err
			}
			if fn := part.FunctionCall; fn != nil {
				call := ToolCall{ID: fn.ID, Name: fn.Name, Arguments: fn.Args, ThoughtSignature: part.ThoughtSignature}
				if err := o.begin(len(o.calls), call); err != nil {
					return false, err
				}
			}
		}
		return candidate.FinishReason == "STOP", nil
	}
	return false, nil
}
