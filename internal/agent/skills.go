package agent

import (
	"context"
	"crypto/rand"
	"strings"
	"unicode/utf8"

	"xuan/internal/access"
	"xuan/internal/skills"
	"xuan/internal/store"
)

// SkillSpec is the browser-supplied payload for a custom skill.
type SkillSpec struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	Keywords     []string `json:"keywords"`
	Instructions string   `json:"instructions"`
	Scaffold     string   `json:"scaffold"`
}

func builtinSkill(id string) bool {
	for _, s := range skills.Builtins() {
		if s.ID == id {
			return true
		}
	}
	return false
}

func normalizeSkill(in SkillSpec) (store.Skill, error) {
	name := strings.TrimSpace(in.Name)
	instructions := strings.TrimSpace(in.Instructions)
	description := strings.TrimSpace(in.Description)
	scaffold := strings.TrimSpace(in.Scaffold)
	if name == "" || utf8.RuneCountInString(name) > 40 ||
		instructions == "" || len(instructions) > 8<<10 ||
		utf8.RuneCountInString(description) > 200 || len(scaffold) > 4<<10 {
		return store.Skill{}, ErrInvalid
	}
	keywords := []string{}
	for _, k := range in.Keywords {
		k = strings.TrimSpace(k)
		if k == "" || utf8.RuneCountInString(k) > 32 {
			continue
		}
		keywords = append(keywords, k)
		if len(keywords) >= 32 {
			break
		}
	}
	return store.Skill{
		Name: name, Description: description, Keywords: keywords,
		Instructions: instructions, Scaffold: scaffold,
	}, nil
}

// resolveSkill selects the skill for a task. An explicit selection wins;
// otherwise keywords are matched automatically. Skills only add prompt
// guidance and never change the task's permissions.
func (c *Controller) resolveSkill(ctx context.Context, id, prompt string) (*store.Skill, error) {
	custom, err := c.store.Skills(ctx)
	if err != nil {
		return nil, err
	}
	candidates := append(skills.Builtins(), custom...)
	if id != "" {
		for i := range candidates {
			if candidates[i].ID == id {
				skill := candidates[i]
				return &skill, nil
			}
		}
	}
	if match, ok := skills.Match(prompt, candidates); ok {
		return &match, nil
	}
	return nil, nil
}

// Skills returns the built-in skills first, then the user's custom skills.
func (c *Controller) Skills(ctx context.Context, d access.Device) ([]store.Skill, error) {
	if !d.Has("chat") {
		return nil, ErrDenied
	}
	custom, err := c.store.Skills(ctx)
	if err != nil {
		return nil, err
	}
	return append(skills.Builtins(), custom...), nil
}

func (c *Controller) CreateSkill(ctx context.Context, d access.Device, in SkillSpec) (store.Skill, error) {
	if !d.Has("chat") {
		return store.Skill{}, ErrDenied
	}
	skill, err := normalizeSkill(in)
	if err != nil {
		return store.Skill{}, err
	}
	skill.ID = rand.Text()
	if err := c.store.CreateSkill(ctx, skill); err != nil {
		return store.Skill{}, err
	}
	return skill, nil
}

func (c *Controller) UpdateSkill(ctx context.Context, d access.Device, id string, in SkillSpec) (store.Skill, error) {
	if !d.Has("chat") {
		return store.Skill{}, ErrDenied
	}
	if builtinSkill(id) {
		return store.Skill{}, ErrDenied
	}
	skill, err := normalizeSkill(in)
	if err != nil {
		return store.Skill{}, err
	}
	skill.ID = id
	if err := c.store.UpdateSkill(ctx, skill); err != nil {
		return store.Skill{}, err
	}
	return skill, nil
}

func (c *Controller) DeleteSkill(ctx context.Context, d access.Device, id string) error {
	if !d.Has("chat") {
		return ErrDenied
	}
	if builtinSkill(id) {
		return ErrDenied
	}
	return c.store.DeleteSkill(ctx, id)
}
