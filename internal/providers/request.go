package providers

import (
	"bytes"
	"encoding/json"
	"strings"
)

type object = map[string]any

func isObject(raw json.RawMessage) bool {
	return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) && json.Valid(raw)
}

func payload(e Endpoint, req Request) (string, []byte, error) {
	if len(req.Messages) == 0 {
		return "", nil, ErrRequest
	}
	declared := make(map[string]bool)
	var tools []object
	for _, t := range req.Tools {
		if t.Name == "" || declared[t.Name] || !isObject(t.Schema) {
			return "", nil, ErrRequest
		}
		declared[t.Name] = true
		fn := object{"name": t.Name, "description": t.Description, "parameters": t.Schema}
		switch e.Kind {
		case Ollama, OpenAI:
			fn = object{"type": "function", "function": fn}
		case Anthropic:
			delete(fn, "parameters")
			fn["input_schema"] = t.Schema
		}
		tools = append(tools, fn)
	}

	var messages []object
	var system []string
	calls := make(map[string]string)
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			if len(messages) > 0 {
				return "", nil, ErrRequest
			}
			system = append(system, m.Content)
		case "user", "assistant":
		case "tool":
			if calls[m.ToolID] == "" {
				return "", nil, ErrRequest
			}
		default:
			return "", nil, ErrRequest
		}
		for _, call := range m.ToolCalls {
			if m.Role != "assistant" || call.ID == "" || call.Name == "" || !isObject(call.Arguments) {
				return "", nil, ErrRequest
			}
			calls[call.ID] = call.Name
		}
		switch e.Kind {
		case Ollama, OpenAI:
			messages = append(messages, chatMessage(e.Kind, m, calls[m.ToolID]))
		case Anthropic, Gemini:
			if m.Role != "system" {
				messages = appendNative(messages, e.Kind, m, calls[m.ToolID])
			}
		}
	}
	if len(messages) == 0 {
		return "", nil, ErrRequest
	}
	body := object{"model": e.Model, "messages": messages, "stream": true}
	var path string
	switch e.Kind {
	case Ollama:
		path = "/api/chat"
		body["options"] = object{"num_ctx": e.Capabilities.ContextTokens}
	case OpenAI:
		path = "/chat/completions"
		body["stream_options"] = object{"include_usage": true}
	case Anthropic:
		path = "/messages"
		body["max_tokens"] = min(8192, e.Capabilities.ContextTokens)
		if len(system) > 0 {
			body["system"] = strings.Join(system, "\n\n")
		}
	case Gemini:
		path = "/models/" + e.Model + ":streamGenerateContent?alt=sse"
		body = object{"contents": messages}
		if len(system) > 0 {
			body["systemInstruction"] = object{"parts": []object{{"text": strings.Join(system, "\n\n")}}}
		}
		if len(tools) > 0 {
			tools = []object{{"functionDeclarations": tools}}
		}
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	data, err := json.Marshal(body)
	if err != nil {
		return "", nil, ErrRequest
	}
	return e.BaseURL + path, data, nil
}

func chatMessage(kind Kind, m Message, toolName string) object {
	msg := object{"role": m.Role, "content": m.Content}
	if m.Role == "tool" {
		if kind == OpenAI {
			msg["tool_call_id"] = m.ToolID
		} else {
			msg["tool_name"] = toolName
		}
	}
	var calls []object
	for _, call := range m.ToolCalls {
		fn := object{"name": call.Name, "arguments": call.Arguments}
		item := object{"function": fn}
		if kind == OpenAI {
			item["type"], item["id"] = "function", call.ID
			fn["arguments"] = string(call.Arguments)
		}
		calls = append(calls, item)
	}
	if len(calls) > 0 {
		msg["tool_calls"] = calls
	}
	return msg
}

// Both native APIs group parallel results in one user turn.
func appendNative(messages []object, kind Kind, m Message, toolName string) []object {
	role, field := m.Role, "content"
	if kind == Gemini {
		field = "parts"
		if role == "assistant" {
			role = "model"
		}
	}
	var parts []object
	if role == "tool" {
		role = "user"
		part := object{"type": "tool_result", "tool_use_id": m.ToolID, "content": m.Content}
		if kind == Gemini {
			part = object{"functionResponse": object{"id": m.ToolID, "name": toolName, "response": object{"result": m.Content}}}
		}
		parts = append(parts, part)
	} else if m.Content != "" {
		part := object{"text": m.Content}
		if kind == Anthropic {
			part["type"] = "text"
		}
		parts = append(parts, part)
	}
	for _, call := range m.ToolCalls {
		part := object{"type": "tool_use", "id": call.ID, "name": call.Name, "input": call.Arguments}
		if kind == Gemini {
			part = object{"functionCall": object{"id": call.ID, "name": call.Name, "args": call.Arguments}}
			if call.ThoughtSignature != "" {
				part["thoughtSignature"] = call.ThoughtSignature
			}
		}
		parts = append(parts, part)
	}
	if n := len(messages); n > 0 && messages[n-1]["role"] == role {
		prev := messages[n-1]
		prev[field] = append(prev[field].([]object), parts...)
		return messages
	}
	return append(messages, object{"role": role, field: parts})
}
