// Package skills defines reusable instruction templates that sharpen the
// agent for a class of tasks. Tools decide what the agent can operate; skills
// decide how well it gets there. A skill only adds guidance to the prompt and
// never widens the task's permissions.
package skills

import (
	"strings"
	"unicode/utf8"

	"xuan/internal/store"
)

// Threshold is the minimum keyword weight needed for automatic matching. A
// two-character Chinese keyword alone (weight 4) is enough; a single shared
// character is not.
const Threshold = 4

// Builtins are the skills shipped with Xuan. They are read-only and always
// available; users can add their own alongside them.
func Builtins() []store.Skill {
	return []store.Skill{
		{
			ID: "doc-writer", Name: "文档撰写", BuiltIn: true,
			Description: "生成结构清晰、可直接使用的 Markdown 文档，含创建日期与示例。",
			Keywords:    []string{"文档", "写文档", "生成文档", "撰写", "起草", "说明书", "使用手册", "手册", "readme", "教程"},
			Instructions: "以产出可直接使用的 Markdown 文档为目标：先确定主题与读者，再给出标题、一句话摘要和创建日期（使用当前日期）" +
				"；正文用清晰的层级标题与要点列表，涉及操作时给出代码块或命令示例；结尾按需附「参考来源」「后续待办」。" +
				"不要编造未提供的事实，引用资料时标注相对路径。",
			Scaffold: "请生成一份结构化的 Markdown 文档，包含标题、创建日期、分节内容与示例：\n- 主题：\n- 读者：\n- 需要包含的章节：\n",
		},
		{
			ID: "note-organizer", Name: "笔记整理", BuiltIn: true,
			Description: "把零散内容整理成要点、结论与待办清单。",
			Keywords:    []string{"整理笔记", "笔记", "会议纪要", "纪要", "待办", "要点", "归纳", "整理一下"},
			Instructions: "把零散内容整理为结构化笔记：先用一句话概括主题，再按「核心要点 / 关键结论 / 待办事项 / 待确认问题」分组；" +
				"每条要点保持简短并保留原文关键信息，待办标注负责人或时间（若原文有），不要臆造结论。",
			Scaffold: "请把以下内容整理成结构化笔记（要点 + 结论 + 待办）：\n",
		},
		{
			ID: "research-summary", Name: "资料综述", BuiltIn: true,
			Description: "检索并汇总多份资料，标注来源、共识与分歧。",
			Keywords:    []string{"综述", "调研", "文献", "资料汇总", "研究资料", "调查报告", "对比分析"},
			Instructions: "先列出检索到的资料与来源（相对路径或链接），再按主题归纳共识与分歧，最后给出结论与不确定性说明。" +
				"所有结论必须能追溯到具体来源；资料不足时明确说明缺少什么，不要用推测补全。",
			Scaffold: "请检索并综述以下主题的资料，标注来源并给出结论与不确定性：\n",
		},
		{
			ID: "goal-planner", Name: "目标拆解", BuiltIn: true,
			Description: "把目标拆成分阶段、可验证的执行计划。",
			Keywords:    []string{"拆解", "学习计划", "制定计划", "规划一下", "路线图", "里程碑", "阶段目标", "排期", "执行步骤"},
			Instructions: "把目标拆解为可执行计划：先明确成功标准与约束，再按阶段列出步骤（每步可验证、有交付物），标注依赖、产出与风险点。" +
				"阶段数量控制在 3-7 个，避免空泛口号。",
			Scaffold: "请把以下目标拆解为分阶段的可执行计划：\n",
		},
		{
			ID: "content-polish", Name: "内容润色", BuiltIn: true,
			Description: "在保持原意的前提下改写、精简与统一语气。",
			Keywords:    []string{"润色", "改写", "优化措辞", "校对", "语气", "精简", "重写", "通顺"},
			Instructions: "在保持原意与事实不变的前提下润色文本：改进结构与衔接，精简冗余表达，统一语气与术语。" +
				"先给出润色后的完整文本，再用一句话说明主要改动；不要添加原文没有的信息。",
			Scaffold: "请润色以下文本（保持原意），并简述主要改动：\n",
		},
	}
}

// Match returns the best-matching skill for a prompt, or false when no
// candidate clears Threshold. It is deterministic and never sends a request.
func Match(prompt string, candidates []store.Skill) (store.Skill, bool) {
	text := strings.ToLower(prompt)
	if strings.TrimSpace(text) == "" {
		return store.Skill{}, false
	}
	best, bestScore := -1, 0
	for i, skill := range candidates {
		score := 0
		if name := strings.ToLower(strings.TrimSpace(skill.Name)); name != "" && strings.Contains(text, name) {
			score += 10
		}
		for _, keyword := range skill.Keywords {
			keyword = strings.ToLower(strings.TrimSpace(keyword))
			if keyword == "" || !strings.Contains(text, keyword) {
				continue
			}
			score += utf8.RuneCountInString(keyword) + 2
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 || bestScore < Threshold {
		return store.Skill{}, false
	}
	return candidates[best], true
}
