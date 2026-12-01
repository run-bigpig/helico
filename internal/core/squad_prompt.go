package core

import "strings"

func squadRosterText(squad squadRecord) string {
	lines := []string{"团队成员："}
	for _, member := range squad.Members {
		role := member.Capability
		if member.ID == squad.LeaderID {
			role = "队长，只读协调"
		}
		lines = append(lines, strings.Join([]string{member.ID, member.Name, member.Agent, role, member.Role}, " · "))
	}
	if squad.Instructions != "" {
		lines = append(lines, "团队指令：\n"+squad.Instructions)
	}
	return strings.Join(lines, "\n")
}

func squadPlanningPrompt(squad squadRecord) string {
	return "这个任务会交给团队「" + squad.Name + "」执行，你是队长。现在先和我一起规划，这次只读代码、讨论和规划，不要修改任何文件。\n" + squadRosterText(squad)
}

func squadLeaderPrompt(squad squadRecord) string {
	return strings.Join([]string{
		"你是团队「" + squad.Name + "」的队长，只负责协调。不能修改代码或运行会修改工作区的命令。",
		"用户已授权团队开发，现有规划是执行依据，无须再次提交规划。",
		"通过 helico_squad_roster 查看运行，通过 helico_squad_dispatch 给指定成员派活。按实际需要分工。",
		"开发工作串行，只读分析可以并行。需要修改文件或运行测试的工作使用 develop。",
		"派活后结束本回合，成员结果返回后系统会自动唤醒你。成员失败时先处理失败。",
		"整体完成且没有未处理工作时，调用 helico_squad_finish，提交成果摘要与验证结果，由用户最终验收。",
		squadRosterText(squad),
	}, "\n")
}
