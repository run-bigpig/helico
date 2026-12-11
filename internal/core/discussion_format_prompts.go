package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"helico/internal/store"
)

func discussionFormatTurnPrompt(d store.Discussion, member store.DiscussionMember, post store.DiscussionPost,
	visible []store.DiscussionPost, assignment string, first bool) string {
	var paths []string
	_ = json.Unmarshal(d.ProjectPaths, &paths)
	var projectLines []string
	for index, path := range paths {
		projectLines = append(projectLines, fmt.Sprintf("%d. %s", index+1, path))
	}
	if len(projectLines) == 0 {
		projectLines = append(projectLines, "（没有关联项目）")
	}
	var projectsNow []string
	if len(paths) != 0 {
		projectsNow = []string{"相关项目：" + strings.Join(paths, "、"), ""}
	}
	name := "「" + member.Name + "」"
	if d.Anonymous {
		name = discussionSpeaker(d, member.ID)
	}
	role := ""
	if member.Role != "" {
		role = "\n你的角度：" + member.Role
	}
	userPosts := []string{}
	if len(visible) != 0 {
		userPosts = append(userPosts, "", "## 用户的补充")
		for _, each := range visible {
			userPosts = append(userPosts, each.Text)
			userPosts = append(userPosts, discussionMediaLines(each.Media, "发言资料")...)
		}
	}
	version := 0
	if post.Version != nil {
		version = *post.Version
	}
	var lines []string
	switch derefText(post.Stage) {
	case "draft":
		lines = []string{
			"你正在参加 helico 的一场起草评审：你是作者，先写出完整的稿件，再由其他几位 AI 各自独立评审；你按评审意见修订，直到评审都通过或修订次数用完。",
			"", "## 要起草的内容", d.Topic, "", "## 你", "你在评审中的名字是" + name + "，作者。" + role, "", "## 评审",
		}
		for _, reviewer := range discussionOtherMembers(d) {
			lines = append(lines, describeDiscussionMember(d, reviewer))
		}
		lines = append(lines, "", "## 相关项目")
		lines = append(lines, projectLines...)
		lines = append(append(lines, ""), discussionRules(d, member)...)
		lines = append(lines, userPosts...)
		lines = append(lines, "", "## 第 1 版", "请写出完整的第 1 版稿件。只写稿件本身，不要加评论或客套话。")
	case "review":
		if first {
			lines = append(lines, "你正在参加 helico 的一场起草评审：作者写稿，你和其他几位 AI 各自独立评审，作者按意见修订。你看不到其他评审的意见，他们也看不到你的。",
				"", "## 要起草的内容", d.Topic, "", "## 你", "你在评审中的名字是"+name+"，评审。"+role,
				"作者："+discussionSpeaker(d, d.ChairID), "", "## 相关项目")
			lines = append(lines, projectLines...)
			lines = append(lines, "")
		} else {
			lines = append(lines, projectsNow...)
		}
		instructions := "下面是作者的稿件"
		if version > 1 {
			instructions += "和修订说明"
		}
		lines = append(lines, fmt.Sprintf("## 评审第 %d 版", version), instructions+"，以及用户的补充（如果有）。", "")
		lines = append(lines, discussionPostLines(d, visible)...)
		lines = append(lines, "", "评审只针对稿件本身：指出具体的问题和改法，不要重写整份稿件。", "")
		lines = append(lines, discussionRules(d, member)...)
		lines = append(lines, "", "最后单独一行写「结论：通过」或「结论：需修改」。还有必须修改的问题时写「需修改」。")
	case "revise":
		lines = []string{fmt.Sprintf("## 修订第 %d 版", version)}
		lines = append(lines, projectsNow...)
		lines = append(lines, fmt.Sprintf("下面是评审对第 %d 版的意见，以及用户的补充（如果有）。", version-1), "")
		lines = append(lines, discussionPostLines(d, visible)...)
		lines = append(lines, "", fmt.Sprintf("请逐条考虑，写出完整的第 %d 版稿件。稿件之后用「## 修订说明」列出每条意见怎么处理：采纳了什么，没采纳的说明理由。", version), "")
		lines = append(lines, discussionRules(d, member)...)
	case "split":
		lines = []string{
			"你正在主持 helico 的一场分工调研：先把问题拆开，分给其他几位 AI 各查一块，他们各自调研、互相看不到；最后由你汇总成报告。",
			"", "## 要调研的问题", d.Topic, "", "## 可以分配的成员",
		}
		for _, other := range discussionOtherMembers(d) {
			lines = append(lines, describeDiscussionMember(d, other))
		}
		lines = append(lines, "", "## 相关项目")
		lines = append(lines, projectLines...)
		lines = append(append(lines, ""), discussionRules(d, member)...)
		lines = append(lines, userPosts...)
		lines = append(lines, "", "## 拆题",
			"先用几句话说明你怎么拆。然后单独写一行「分工：」，下面每位成员一行，格式是「- 名字：要查清的事，以及查到什么程度算完」。每位成员都要分到，名字照上面写。",
			"你自己不领题，最后负责汇总。")
	case "research":
		lines = []string{
			"你正在参加 helico 的一场分工调研：主持人把问题拆开，每人各查一块，最后由主持人汇总。你看不到其他成员的调研，他们也看不到你的。",
			"", "## 整体问题（背景）", d.Topic, "", "## 你负责的部分", assignment, "",
			"你在调研中的名字是" + name + "。" + role, "", "## 相关项目",
		}
		lines = append(lines, projectLines...)
		lines = append(lines, userPosts...)
		lines = append(append(lines, ""), discussionRules(d, member)...)
		lines = append(lines, "", "只查你负责的部分。写清查到的事实和证据（引用代码时注明文件和行号），区分事实和推测，最后列出没查清的问题。")
	case "final":
		lines = []string{"## 汇总"}
		lines = append(lines, projectsNow...)
		intro := "下面是各位成员的调研结果"
		if slices.ContainsFunc(visible, func(post store.DiscussionPost) bool { return post.MemberID == nil }) {
			intro += "和用户的补充"
		}
		lines = append(lines, intro+"。", "")
		lines = append(lines, discussionPostLines(d, visible)...)
		lines = append(lines, "", "请写成一份给用户的调研报告：先给结论，再按问题组织各部分的发现和证据，标出互相矛盾或没查清的地方，最后给出建议的下一步。只用调研里出现过的内容，具体格式遵循用户的讨论要求。", "")
		lines = append(lines, discussionRules(d, member)...)
	}
	if first {
		lines = append(lines, discussionMaterialLines(d.Meeting)...)
	}
	return strings.Join(lines, "\n")
}
