package agent

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"xuan/internal/store"
)

func TestAttachmentsAreLimited(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	base := Spec{Prompt: "总结附件", LocalOnly: true}
	one := func(text string) []store.Attachment {
		return []store.Attachment{{Name: "笔记.md", Text: text}}
	}
	many := make([]store.Attachment, maxAttachments+1)
	for i := range many {
		many[i] = store.Attachment{Name: "笔记.md", Text: "ok"}
	}
	cases := map[string][]store.Attachment{
		"too many":    many,
		"empty name":  {{Name: " ", Text: "ok"}},
		"long name":   {{Name: strings.Repeat("书", 65), Text: "ok"}},
		"broken name": {{Name: "a\nb", Text: "ok"}},
		"empty text":  one(""),
		"large text":  one(strings.Repeat("x", maxAttachmentBytes+1)),
		"large total": append(append(one(strings.Repeat("x", maxAttachmentBytes)), one(strings.Repeat("y", maxAttachmentBytes))...), one(strings.Repeat("z", maxAttachmentBytes))...),
		"binary text": one("text\x00more"),
	}
	for name, attachments := range cases {
		spec := base
		spec.Attachments = attachments
		if _, err := c.Plan(ctx, d, spec); !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: accepted %d attachments as %v", name, len(attachments), err)
		}
	}
}

func TestAttachmentsJoinThePromptAsUntrustedText(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	spec := Spec{
		Prompt:    "总结附件",
		LocalOnly: true,
		Attachments: []store.Attachment{
			{Name: " 笔记.md ", Text: "读书会每周三晚七点"},
			{Name: "todo.txt", Text: "预定了三楼会议室"},
		},
	}
	task, err := c.Plan(ctx, d, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(task.Attachments) != 2 || task.Attachments[0].Name != "笔记.md" {
		t.Fatal("attachments were not normalized:", task.Attachments)
	}
	if !strings.Contains(strings.Join(task.Steps, "、"), "参考 2 个附件") {
		t.Fatal("plan does not mention the attachments:", task.Steps)
	}
	stored, err := c.store.Get(ctx, task.ID)
	if err != nil || len(stored.Attachments) != 2 {
		t.Fatal("attachments did not survive the snapshot:", stored, err)
	}
	req, err := c.prepare(&job{ctx: ctx, policy: c.policy}, &task)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(req.Messages)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"附件（仅供参考）[笔记.md]：读书会每周三晚七点", "附件（仅供参考）[todo.txt]：预定了三楼会议室"} {
		if !strings.Contains(string(body), text) {
			t.Fatal("prompt is missing", text, string(body))
		}
	}
	if !strings.Contains(strings.Join(req.Scope, "、"), "附件") {
		t.Fatal("scope does not declare the attachment:", req.Scope)
	}
}
