package channels

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"helico/internal/protocol"
)

type Tool struct {
	Name        string
	Description string
	Schema      map[string]any
	ReadOnly    bool
}

type ToolResult struct {
	Text    string `json:"text"`
	IsError bool   `json:"isError"`
	Target  string `json:"-"`
}

func ChannelTools() []Tool {
	text := map[string]string{"type": "string"}
	line := map[string]any{"type": "integer", "minimum": 1}
	shape := func(properties map[string]any, required ...string) map[string]any {
		if required == nil {
			required = []string{}
		}
		return map[string]any{"type": "object", "properties": properties, "required": required}
	}
	return []Tool{
		{"project_list", "列出可读的项目或目录下一层的文件和子目录。path 为项目名/相对路径。", shape(map[string]any{"path": text}), true},
		{"project_search", "搜索项目文本。默认按原文匹配，regex 为 true 时按扩展正则；可用 path 和 glob 缩小范围。", shape(map[string]any{
			"query": text, "regex": map[string]string{"type": "boolean"}, "path": text, "glob": text}, "query"), true},
		{"project_read", "按行号读项目文件。一次最多 400 行，可用 startLine 和 endLine 读取后续内容。", shape(map[string]any{
			"path": text, "startLine": line, "endLine": line}, "path"), true},
		{"task_create", "收集待办任务。仅在所有者已为此渠道允许任务收集时可用。", shape(map[string]any{
			"title": text, "details": text, "projects": map[string]any{"type": "array", "items": text}}, "title", "details", "projects"), false},
	}
}

type project struct{ name, root string }

type projectLocation struct {
	project
	original string
	relative string
	full     string
}

func (p projectLocation) label() string {
	if p.original == "" {
		return p.name
	}
	return p.name + "/" + p.original
}

var secretNames = regexp.MustCompile(`(?i)^(?:\.env(?:\..*)?|.*\.(?:pem|key|p12|pfx|keystore|jks|kdbx)|id_(?:rsa|dsa|ecdsa|ed25519).*|\.(?:npmrc|netrc|pypirc|htpasswd)|(?:credential|secret)s?(?:\..*)?|\.git|\.ssh|\.aws|\.gnupg)$`)

var excludedFromGrep = []string{
	"**/.env", "**/.env.*", "**/*.pem", "**/*.key", "**/*.p12", "**/*.pfx", "**/*.keystore", "**/*.jks", "**/*.kdbx",
	"**/id_rsa*", "**/id_dsa*", "**/id_ecdsa*", "**/id_ed25519*", "**/.npmrc", "**/.netrc", "**/.pypirc", "**/.htpasswd",
	"**/credential", "**/credential.*", "**/credentials", "**/credentials.*", "**/secret", "**/secret.*", "**/secrets", "**/secrets.*",
	"**/.git/**", "**/.ssh/**", "**/.aws/**", "**/.gnupg/**",
}

func holdsSecret(relative string) bool {
	for component := range strings.SplitSeq(relative, "/") {
		if secretNames.MatchString(component) {
			return true
		}
	}
	return false
}

func projectsOf(roots []string) []project {
	projects := make([]project, 0, len(roots))
	used := make(map[string]bool)
	for _, root := range roots {
		base := filepath.Base(root)
		if base == "." || base == string(filepath.Separator) {
			base = "project"
		}
		name := base
		for i := 2; used[name]; i++ {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		used[name] = true
		projects = append(projects, project{name, root})
	}
	return projects
}

func ProjectPath(roots []string, name string) string {
	for _, project := range projectsOf(roots) {
		if project.name == name {
			return project.root
		}
	}
	return ""
}

type projectToolArguments struct {
	Path, Query, Glob  string
	Regex              bool
	StartLine, EndLine *int
}

func RunProjectTool(ctx context.Context, roots []string, name string, raw json.RawMessage) ToolResult {
	args := projectToolArguments{}
	if len(raw) != 0 && (json.Unmarshal(raw, &args) != nil || raw[0] != '{') ||
		protocol.ClipText(args.Path, 2000) != args.Path || protocol.ClipText(args.Query, 500) != args.Query ||
		protocol.ClipText(args.Glob, 200) != args.Glob || args.StartLine != nil && *args.StartLine < 1 ||
		args.EndLine != nil && *args.EndLine < 1 {
		return projectToolError("参数不对")
	}
	projects := projectsOf(roots)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var scope projectLocation
	if strings.TrimSpace(args.Path) != "" {
		location, err := locateProject(ctx, projects, args.Path)
		if err != nil {
			return projectToolError(err.Error())
		}
		scope = location
	}
	switch name {
	case "project_list":
		return projectList(ctx, projects, scope)
	case "project_search":
		return projectSearch(ctx, projects, scope, args)
	case "project_read":
		if scope.full == "" {
			return projectToolError("请提供「项目名/相对路径」")
		}
		return projectRead(ctx, scope, args)
	default:
		return projectToolError("没有工具 " + protocol.ClipText(name, 100))
	}
}

func projectToolError(message string) ToolResult { return ToolResult{Text: message, IsError: true} }

func locateProject(ctx context.Context, projects []project, given string) (projectLocation, error) {
	clean := strings.TrimSuffix(strings.TrimSpace(strings.ReplaceAll(given, "\\", "/")), "/")
	clean = strings.TrimPrefix(clean, "./")
	name, relative, _ := strings.Cut(clean, "/")
	index := slices.IndexFunc(projects, func(p project) bool { return p.name == name })
	if index < 0 {
		names := make([]string, 0, len(projects))
		for _, p := range projects {
			names = append(names, p.name)
		}
		return projectLocation{}, fmt.Errorf("没有项目「%s」。路径要写成「项目名/相对路径」，可用的项目：%s", name, first(strings.Join(names, "、"), "（无）"))
	}
	if relative != "" && (!filepath.IsLocal(filepath.FromSlash(relative)) || strings.ContainsAny(relative, ":\x00") ||
		strings.Contains("/"+relative+"/", "/../") || strings.Contains(relative, "//") || holdsSecret(relative)) {
		return projectLocation{}, errors.New("这个路径不提供")
	}
	p := projects[index]
	root, err := filepath.EvalSymlinks(p.root)
	if err != nil || !filepath.IsAbs(root) {
		return projectLocation{}, errors.New("项目读取失败")
	}
	if repo, ok := projectGit(ctx, root, "rev-parse", "--is-inside-work-tree"); !ok || strings.TrimSpace(repo) != "true" {
		return projectLocation{}, fmt.Errorf("项目「%s」不是 Git 仓库，不能读取", name)
	}
	p.root = root
	target, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(relative)))
	if err != nil {
		return projectLocation{}, fmt.Errorf("没有这个路径：%s", clean)
	}
	inside, err := filepath.Rel(root, target)
	if err != nil || !filepath.IsLocal(inside) || holdsSecret(filepath.ToSlash(inside)) {
		return projectLocation{}, errors.New("这个路径不提供")
	}
	safe := filepath.ToSlash(inside)
	if safe == "." {
		safe = ""
	}
	for _, candidate := range []string{relative, safe} {
		if candidate == "" {
			continue
		}
		_, result := runProjectGit(ctx, root, "check-ignore", "-q", "--", candidate)
		if result == 0 {
			return projectLocation{}, errors.New("这个路径被 .gitignore 忽略了，不提供")
		}
		if result != 1 {
			return projectLocation{}, errors.New("项目读取失败")
		}
	}
	return projectLocation{project: p, original: relative, relative: safe, full: target}, nil
}

func projectGit(ctx context.Context, root string, args ...string) (string, bool) {
	text, code := runProjectGit(ctx, root, args...)
	return text, code == 0
}

func runProjectGit(ctx context.Context, root string, args ...string) (string, int) {
	leading := []string{"--no-pager", "--no-optional-locks", "-C", root, "-c", "core.quotepath=off"}
	cmd := exec.CommandContext(ctx, "git", append(leading, args...)...)
	// A git checkout selected by its path should stay there even when the
	// desktop was launched from a shell with current-repository overrides.
	for _, env := range os.Environ() {
		name, _, _ := strings.Cut(env, "=")
		if !strings.HasPrefix(strings.ToUpper(name), "GIT_") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	var output limitedProjectOutput
	cmd.Stdout = &output
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil || output.overflow {
		return "", -1
	}
	if err == nil {
		return output.String(), 0
	}
	var code *exec.ExitError
	if errors.As(err, &code) {
		return output.String(), code.ExitCode()
	}
	return "", -1
}

type limitedProjectOutput struct {
	bytes.Buffer
	overflow bool
}

func (o *limitedProjectOutput) Write(data []byte) (int, error) {
	const maxOutput = 32 << 20
	if o.Len()+len(data) > maxOutput {
		o.overflow = true
		return 0, errors.New("project output exceeded limit")
	}
	return o.Buffer.Write(data)
}

func projectPaths(ctx context.Context, p projectLocation) (string, bool) {
	match := p.relative
	if match == "" {
		match = "."
	}
	return projectGit(ctx, p.root, "--literal-pathspecs", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", match)
}

func projectList(ctx context.Context, projects []project, scope projectLocation) ToolResult {
	if scope.full == "" {
		names := make([]string, 0, len(projects))
		for _, p := range projects {
			names = append(names, p.name+"/")
		}
		return ToolResult{Text: first(strings.Join(names, "\n"), "（没有可读的项目）")}
	}
	info, err := os.Stat(scope.full)
	if err != nil || !info.IsDir() {
		return projectToolError("这是文件，用 project_read 读它")
	}
	found, ok := projectPaths(ctx, scope)
	if !ok {
		return projectToolError("项目读取失败")
	}
	seen := map[string]bool{}
	var entries []string
	for file := range strings.SplitSeq(found, "\x00") {
		if file == "" || holdsSecret(file) {
			continue
		}
		relative := file
		if scope.relative != "" {
			below, ok := strings.CutPrefix(file, scope.relative+"/")
			if !ok {
				continue
			}
			relative = below
		}
		entry, _, directory := strings.Cut(relative, "/")
		if directory {
			entry += "/"
		}
		if !seen[entry] {
			seen[entry] = true
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b string) int {
		if ad, bd := strings.HasSuffix(a, "/"), strings.HasSuffix(b, "/"); ad != bd {
			if ad {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	text := first(strings.Join(entries[:min(500, len(entries))], "\n"), "（空目录）")
	if len(entries) > 500 {
		text += fmt.Sprintf("\n（还有 %d 项没有列出）", len(entries)-500)
	}
	return ToolResult{Text: text, Target: scope.label()}
}

var globLiteral = strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", "]", "\\]")

func projectSearch(ctx context.Context, projects []project, scope projectLocation, args projectToolArguments) ToolResult {
	if args.Query == "" || strings.ContainsRune(args.Query, 0) {
		return projectToolError("请输入搜索内容")
	}
	if args.Glob != "" && (strings.Contains(args.Glob, "..") || strings.ContainsAny(args.Glob, "/\\:\x00")) {
		return projectToolError("glob 只能是文件名模式，如 *.ts")
	}
	if scope.full != "" {
		projects = []project{scope.project}
	}
	var matches []string
	total := 0
	for _, p := range projects {
		pattern := "."
		if scope.relative != "" {
			pattern = ":(literal)" + scope.relative
		}
		if args.Glob != "" {
			prefix := ""
			if scope.relative != "" {
				info, err := os.Stat(scope.full)
				if err != nil {
					return projectToolError("项目读取失败")
				}
				if !info.IsDir() {
					matches, err := path.Match(args.Glob, path.Base(scope.relative))
					if err != nil {
						return projectToolError("glob 格式不正确")
					}
					if !matches {
						continue
					}
				} else {
					prefix = globLiteral.Replace(scope.relative) + "/"
					pattern = ":(glob)" + prefix + "**/" + args.Glob
				}
			} else {
				pattern = ":(glob)**/" + args.Glob
			}
		}
		mode := "-F"
		if args.Regex {
			mode = "-E"
		}
		gitArgs := []string{"grep", "-z", "-n", "-I", "-i", "--untracked", "--no-color", mode, "-e", args.Query, "--", pattern}
		for _, blocked := range excludedFromGrep {
			gitArgs = append(gitArgs, ":(exclude,glob,icase)"+blocked)
		}
		found, code := runProjectGit(ctx, p.root, gitArgs...)
		if code != 0 && code != 1 {
			if ctx.Err() != nil {
				return projectToolError("用时太长，换个更具体的条件")
			}
			if args.Regex {
				return projectToolError("正则写得不对，或搜索失败")
			}
			return projectToolError("搜索失败")
		}
		for found != "" {
			name, rest, ok := strings.Cut(found, "\x00")
			if !ok {
				break
			}
			number, rest, ok := strings.Cut(rest, "\x00")
			if !ok {
				break
			}
			var line string
			line, found, _ = strings.Cut(rest, "\n")
			if holdsSecret(name) {
				continue
			}
			total++
			if len(matches) < 100 {
				visible := number + ": " + strings.ToValidUTF8(line, "�")
				label := name + ":" + visible
				clipped := protocol.ClipText(label, 300)
				if clipped != label {
					clipped += "…"
				}
				matches = append(matches, p.name+"/"+clipped)
			}
		}
	}
	target := "*"
	if scope.full != "" {
		target = scope.label()
	}
	text := first(strings.Join(matches, "\n"), "没有找到")
	if total > len(matches) {
		text += fmt.Sprintf("\n（共 %d 处，只显示前 %d 处；加上 path 或 glob 缩小范围）", total, len(matches))
	}
	return ToolResult{Text: text, Target: target + ": " + args.Query}
}

func projectRead(ctx context.Context, scope projectLocation, args projectToolArguments) ToolResult {
	inside, err := os.OpenRoot(scope.root)
	if err != nil {
		return projectToolError("项目读取失败")
	}
	defer inside.Close()
	relative := filepath.FromSlash(first(scope.relative, "."))
	info, err := inside.Lstat(relative)
	if err != nil {
		return projectToolError("项目读取失败")
	}
	if info.IsDir() {
		return projectToolError("这是目录，用 project_list 列它")
	}
	if !info.Mode().IsRegular() {
		return projectToolError("这个路径不提供")
	}
	const maxFile = 5 << 20
	if info.Size() > maxFile {
		return projectToolError("文件太大，用 project_search 找要看的部分")
	}
	found, ok := projectPaths(ctx, scope)
	if !ok || !slices.Contains(strings.Split(found, "\x00"), scope.relative) {
		return projectToolError("这个路径不提供")
	}
	file, err := inside.Open(relative)
	if err != nil {
		return projectToolError("项目读取失败")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return projectToolError("项目路径已变化")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFile+1))
	if err != nil || len(data) > maxFile {
		return projectToolError("文件太大或无法读取")
	}
	if bytes.IndexByte(data[:min(8192, len(data))], 0) >= 0 {
		return projectToolError("这是二进制文件，读不了")
	}
	if !utf8.Valid(data) {
		return projectToolError("文件不是 UTF-8 文本，读不了")
	}
	raw := strings.TrimPrefix(string(data), "\ufeff")
	lines := strings.Split(raw, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	from, until := 1, len(lines)
	if args.StartLine != nil {
		from = min(*args.StartLine, max(1, len(lines)))
	}
	if args.EndLine != nil {
		until = min(*args.EndLine, until)
	}
	until = min(until, from+399)
	last := from - 1
	var text strings.Builder
	for i := from; i <= until; i++ {
		if text.Len() >= 64<<10 {
			break
		}
		if text.Len() != 0 {
			text.WriteByte('\n')
		}
		row := fmt.Sprintf("%d\t%s", i, lines[i-1])
		remaining := (64 << 10) - text.Len()
		if len(row) > remaining {
			end := remaining
			for end > 0 && !utf8.RuneStart(row[end]) {
				end--
			}
			text.WriteString(row[:end])
			last = i
			break
		}
		text.WriteString(row)
		last = i
	}
	if last < len(lines) || from > 1 {
		fmt.Fprintf(&text, "\n（%s 共 %d 行，这是第 %d–%d 行）", scope.label(), len(lines), from, last)
	}
	return ToolResult{Text: text.String(), Target: fmt.Sprintf("%s:%d-%d", scope.label(), from, last)}
}
