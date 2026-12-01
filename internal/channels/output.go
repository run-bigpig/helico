package channels

import (
	"regexp"
	"slices"
	"strings"

	"helico/internal/protocol"
)

var channelSecrets = []*regexp.Regexp{
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`),
	regexp.MustCompile(`\b(?:xox[abeoprs]|xapp)-[A-Za-z0-9-]{10,}`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`\b(?:AKIA|ASIA)[A-Z0-9]{16}\b`),
	regexp.MustCompile(`\bAIza[A-Za-z0-9_-]{30,}`),
	regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`),
}

func Redact(text string, additional []string) (string, bool) {
	safe := text
	for _, pattern := range channelSecrets {
		safe = pattern.ReplaceAllString(safe, "[已隐藏]")
	}
	for _, value := range additional {
		if len(value) >= 4 {
			safe = regexp.MustCompile("(?i)"+regexp.QuoteMeta(value)).ReplaceAllString(safe, "[已隐藏]")
		}
	}
	return safe, safe != text
}

func AnswerMessages(platform, answer, home string, roots, hide []string) ([]string, bool) {
	// Redact the full answer so truncation cannot cut a token before detection.
	safe, redacted := Redact(answer, hide)
	projects := projectsOf(roots)
	slices.SortStableFunc(projects, func(a, b project) int { return len(b.root) - len(a.root) })
	for _, project := range projects {
		if len(project.root) > 1 {
			safe = strings.ReplaceAll(safe, project.root, project.name)
		}
	}
	if len(home) > 1 {
		safe = strings.ReplaceAll(safe, home, "~")
	}
	clipped := protocol.ClipText(safe, 12_000)
	if clipped != safe {
		safe = clipped + "\n\n（回答过长，已截断）"
	}
	limit := 3500
	if platform == "feishu" || platform == "lark" {
		limit = 4000
	}
	return answerPieces(FormatNotice(platform, safe), limit), redacted
}

var (
	channelLinks      = regexp.MustCompile(`!?\[([^\]\n]*)\]\(([^)\s]+)\)`)
	channelBold       = regexp.MustCompile(`\*\*([^*\n]+)\*\*|__([^_\n]+)__`)
	channelStrike     = regexp.MustCompile(`~~([^~\n]+)~~`)
	channelInlineCode = regexp.MustCompile("`[^`\\n]*`")
	channelHeading    = regexp.MustCompile(`^\s{0,3}#{1,6}\s+(.*)$`)
	channelBullet     = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	channelRow        = regexp.MustCompile(`^\s*\|.*\|\s*$`)
	channelRule       = regexp.MustCompile(`^\s*\|[\s|:-]+\|\s*$`)
	channelHTML       = regexp.MustCompile(`(?i)<(?:https?://|/?[a-z])`)
	slackSafe         = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)

func FormatNotice(platform, markdown string) string {
	if platform == "slack" {
		markdown = slackSafe.Replace(markdown)
	}
	out := []string{}
	table := []string{}
	flushTable := func() {
		if len(table) > 0 {
			out = append(out, "```")
			out = append(out, table...)
			out = append(out, "```")
			table = table[:0]
		}
	}
	fenced, inTable := false, false
	for raw := range strings.SplitSeq(markdown, "\n") {
		if strings.HasPrefix(strings.TrimSpace(raw), "```") {
			flushTable()
			fenced = !fenced
			switch platform {
			case "slack":
				out = append(out, "```")
			case "feishu", "lark":
				out = append(out, raw)
			}
			continue
		}
		if fenced {
			if platform == "dingtalk" {
				raw = strings.TrimSuffix("> "+raw, " ")
			}
			out = append(out, raw)
			continue
		}
		row := channelRow.MatchString(raw)
		switch platform {
		case "slack":
			if row {
				table = append(table, strings.TrimSpace(raw))
				continue
			}
			flushTable()
			if heading := channelHeading.FindStringSubmatch(raw); heading != nil {
				raw = "*" + strings.ReplaceAll(formatChannelInline(platform, heading[1]), "*", "") + "*"
				out = append(out, raw)
				continue
			}
			raw = channelBullet.ReplaceAllString(raw, "${1}• ${2}")
		case "dingtalk":
			if row {
				if channelRule.MatchString(raw) {
					continue
				}
				cells := strings.Split(strings.Trim(strings.TrimSpace(raw), "|"), "|")
				for i := range cells {
					cells[i] = strings.TrimSpace(cells[i])
				}
				raw = strings.Join(cells, " · ")
			}
		case "feishu", "lark":
			if inTable != row && strings.TrimSpace(raw) != "" && len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
				out = append(out, "")
			}
			inTable = row
		}
		out = append(out, formatChannelInline(platform, raw))
	}
	if fenced && platform != "dingtalk" {
		out = append(out, "```")
	}
	flushTable()
	return strings.Join(out, "\n")
}

func formatChannelInline(platform, text string) string {
	var out strings.Builder
	offset := 0
	for _, code := range channelInlineCode.FindAllStringIndex(text, -1) {
		out.WriteString(formatChannelText(platform, text[offset:code[0]]))
		out.WriteString(text[code[0]:code[1]])
		offset = code[1]
	}
	out.WriteString(formatChannelText(platform, text[offset:]))
	return out.String()
}

func formatChannelText(platform, text string) string {
	text = channelLinks.ReplaceAllStringFunc(text, func(match string) string {
		parts := channelLinks.FindStringSubmatch(match)
		label, link := parts[1], parts[2]
		address := strings.ToLower(link)
		web := strings.HasPrefix(address, "https://") || strings.HasPrefix(address, "http://")
		if !web {
			if strings.HasPrefix(match, "!") {
				return label
			}
			return label + " (" + link + ")"
		}
		if platform == "slack" {
			return "<" + strings.ReplaceAll(link, "|", "%7C") + "|" + label + ">"
		}
		return "[" + first(label, link) + "](" + link + ")"
	})
	switch platform {
	case "slack":
		text = channelBold.ReplaceAllString(text, "*${1}${2}*")
		return channelStrike.ReplaceAllString(text, "~$1~")
	case "dingtalk":
		return channelStrike.ReplaceAllString(text, "$1")
	default:
		return channelHTML.ReplaceAllStringFunc(text, func(tag string) string {
			if strings.HasSuffix(tag, "://") {
				return tag
			}
			return "<\u200b" + tag[1:]
		})
	}
}

func answerPieces(text string, limit int) []string {
	var pieces []string
	for protocol.ClipText(text, limit) != text {
		window := protocol.ClipText(text, limit-8)
		cut := len(window)
		for _, separator := range []string{"\n\n", "\n"} {
			if at := strings.LastIndex(window, separator); at > len(window)/2 {
				cut = at
				break
			}
		}
		piece := text[:cut]
		text = strings.TrimLeft(text[cut:], "\n")
		if strings.Count(piece, "```")%2 == 1 {
			piece += "\n```"
			text = "```\n" + text
		}
		pieces = append(pieces, piece)
	}
	if strings.TrimSpace(text) != "" {
		pieces = append(pieces, text)
	}
	return pieces
}
