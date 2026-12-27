package agent

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"xuan/internal/access"
)

func TestResolveSkillPrefersExplicitThenAutoMatch(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()
	custom, err := c.CreateSkill(ctx, d, SkillSpec{Name: "竞品分析", Keywords: []string{"竞品"}, Instructions: "对比竞品"})
	if err != nil {
		t.Fatal(err)
	}

	// An explicit selection always wins, even when the prompt would auto-match another skill.
	got, err := c.resolveSkill(ctx, custom.ID, "帮我整理一下会议纪要")
	if err != nil || got == nil || got.ID != custom.ID {
		t.Fatalf("explicit skill = %+v, %v", got, err)
	}
	got, err = c.resolveSkill(ctx, "content-polish", "")
	if err != nil || got == nil || got.ID != "content-polish" {
		t.Fatalf("explicit builtin = %+v, %v", got, err)
	}

	// Without a selection, keywords drive the match; built-ins and custom skills share the pool.
	got, err = c.resolveSkill(ctx, "", "帮我做竞品分析")
	if err != nil || got == nil || got.ID != custom.ID {
		t.Fatalf("auto custom match = %+v, %v", got, err)
	}
	got, err = c.resolveSkill(ctx, "", "帮我整理一下会议纪要")
	if err != nil || got == nil || got.ID != "note-organizer" {
		t.Fatalf("auto builtin match = %+v, %v", got, err)
	}

	if got, err := c.resolveSkill(ctx, "", "你好呀"); err != nil || got != nil {
		t.Fatalf("expected no skill, got %+v, %v", got, err)
	}
}

func TestSkillCRUDValidatesInputAndProtectsBuiltins(t *testing.T) {
	c, d := controller(t)
	ctx := t.Context()

	list, err := c.Skills(ctx, d)
	if err != nil || len(list) != 5 || !list[0].BuiltIn {
		t.Fatalf("builtin list = %d, %v", len(list), err)
	}

	created, err := c.CreateSkill(ctx, d, SkillSpec{
		Name: "  竞品分析  ", Description: " 对比 ", Keywords: []string{"竞品", " ", ""}, Instructions: "分析竞品",
	})
	if err != nil || created.ID == "" || created.BuiltIn {
		t.Fatalf("create = %+v, %v", created, err)
	}
	if created.Name != "竞品分析" || len(created.Keywords) != 1 || created.Keywords[0] != "竞品" {
		t.Fatalf("not normalized: %+v", created)
	}

	for _, bad := range []SkillSpec{
		{Name: "缺指令", Instructions: "  "},
		{Name: strings.Repeat("长", 41), Instructions: "x"},
		{Name: "", Instructions: "x"},
	} {
		if _, err := c.CreateSkill(ctx, d, bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted invalid skill %+v: %v", bad, err)
		}
	}

	for _, id := range []string{"doc-writer", "content-polish"} {
		if _, err := c.UpdateSkill(ctx, d, id, SkillSpec{Name: "覆盖", Instructions: "x"}); !errors.Is(err, ErrDenied) {
			t.Errorf("updated builtin %s: %v", id, err)
		}
		if err := c.DeleteSkill(ctx, d, id); !errors.Is(err, ErrDenied) {
			t.Errorf("deleted builtin %s: %v", id, err)
		}
	}

	updated, err := c.UpdateSkill(ctx, d, created.ID, SkillSpec{Name: "竞品对比", Instructions: "对比分析"})
	if err != nil || updated.ID != created.ID || updated.Name != "竞品对比" {
		t.Fatalf("update = %+v, %v", updated, err)
	}
	if after, err := c.Skills(ctx, d); err != nil || len(after) != 6 {
		t.Fatalf("skills after create = %d, %v", len(after), err)
	}

	if err := c.DeleteSkill(ctx, d, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteSkill(ctx, d, created.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("double delete: %v", err)
	}
}

func TestSkillAPIsRequireChatPermission(t *testing.T) {
	c, _ := controller(t)
	ctx := t.Context()
	limited := access.Device{ID: "reader", Permissions: []string{"read"}}

	if _, err := c.Skills(ctx, limited); !errors.Is(err, ErrDenied) {
		t.Fatal("chat-less device listed skills")
	}
	if _, err := c.CreateSkill(ctx, limited, SkillSpec{Name: "a", Instructions: "b"}); !errors.Is(err, ErrDenied) {
		t.Fatal("chat-less device created a skill")
	}
	if _, err := c.UpdateSkill(ctx, limited, "c1", SkillSpec{Name: "a", Instructions: "b"}); !errors.Is(err, ErrDenied) {
		t.Fatal("chat-less device updated a skill")
	}
	if err := c.DeleteSkill(ctx, limited, "c1"); !errors.Is(err, ErrDenied) {
		t.Fatal("chat-less device deleted a skill")
	}
}
