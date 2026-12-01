package usage

import (
	"regexp"
	"slices"
	"time"

	"helico/internal/store"
)

// ModelRate lists prices in USD per million tokens.
type ModelRate struct {
	Input        float64 `json:"input"`
	Output       float64 `json:"output"`
	CacheRead    float64 `json:"cacheRead"`
	CacheWrite   float64 `json:"cacheWrite"`
	CacheWrite1h float64 `json:"cacheWrite1h"`
}

// LongContext applies alternate rates above a model's input token threshold.
type LongContext struct {
	Above int64     `json:"above"`
	Rates ModelRate `json:"rates"`
}

// ModelPrice records one version of a model's rates and their source.
type ModelPrice struct {
	Model       string       `json:"model"`
	UpdatedAt   string       `json:"updatedAt"`
	Source      string       `json:"source"`
	ValidFrom   string       `json:"validFrom"`
	ValidUntil  string       `json:"validUntil,omitempty"`
	Rates       ModelRate    `json:"rates"`
	LongContext *LongContext `json:"longContext,omitempty"`
}

var usageSnapshotSuffix = regexp.MustCompile(`-(?:[0-9]{8}|[0-9]{4}-[0-9]{2}-[0-9]{2})$`)

const (
	usagePriceDate    = "2026-10-14"
	claudePriceSource = "https://platform.claude.com/docs/en/about-claude/pricing"
	codexPriceSource  = "https://developers.openai.com/api/docs/pricing"
	geminiPriceSource = "https://ai.google.dev/gemini-api/docs/pricing"
)

func modelPriceEntry(model, source, date string, rates ModelRate, long *LongContext) ModelPrice {
	return ModelPrice{Model: model, UpdatedAt: date, ValidFrom: date, Source: source, Rates: rates, LongContext: long}
}

func claudeRates(input, output, read float64) ModelRate {
	return ModelRate{input, output, read, input * 1.25, input * 2}
}

func codexRates(input, output, read float64) ModelRate {
	return ModelRate{input, output, read, input * 1.25, input * 1.25}
}

func geminiRates(input, output float64) ModelRate {
	return ModelRate{input, output, input / 10, input, input}
}

// The versioned catalog is used for live estimates and copied into each small-model job.
var claudeUsagePrices = []ModelPrice{
	modelPriceEntry("claude-opus-5-5", claudePriceSource, usagePriceDate, claudeRates(4, 20, 0.2), nil),
	modelPriceEntry("claude-sonnet-5-5", claudePriceSource, usagePriceDate, claudeRates(2, 10, 0.1), nil),
	modelPriceEntry("claude-haiku-5-5", claudePriceSource, usagePriceDate, claudeRates(0.1, 0.5, 0.01), &LongContext{100_000, claudeRates(0.5, 2.5, 0.05)}),
	modelPriceEntry("claude-opus-5", claudePriceSource, usagePriceDate, claudeRates(5, 25, 0.5), nil),
	modelPriceEntry("claude-opus-4-8", claudePriceSource, usagePriceDate, claudeRates(5, 25, 0.5), nil),
	modelPriceEntry("claude-opus-4-7", claudePriceSource, usagePriceDate, claudeRates(5, 25, 0.5), nil),
	modelPriceEntry("claude-opus-4-6", claudePriceSource, usagePriceDate, claudeRates(5, 25, 0.5), nil),
	modelPriceEntry("claude-opus-4-5", claudePriceSource, usagePriceDate, claudeRates(5, 25, 0.5), nil),
	modelPriceEntry("claude-sonnet-5", claudePriceSource, usagePriceDate, claudeRates(2, 10, 0.2), nil),
	modelPriceEntry("claude-sonnet-4-6", claudePriceSource, usagePriceDate, claudeRates(3, 15, 0.3), nil),
	modelPriceEntry("claude-sonnet-4-5", claudePriceSource, usagePriceDate, claudeRates(3, 15, 0.3), &LongContext{200_000, claudeRates(6, 22.5, 0.6)}),
	modelPriceEntry("claude-haiku-4-5", claudePriceSource, usagePriceDate, claudeRates(1, 5, 0.1), nil),
}

var codexUsagePrices = func() []ModelPrice {
	rows := []struct {
		model               string
		input, output, read float64
	}{
		{"gpt-6.1-sol", 2, 10, 0.1}, {"gpt-6-sol", 2, 10, 0.2}, {"gpt-6-astra", 10, 50, 1},
		{"gpt-6-luna", 0.1, 0.5, 0.01}, {"gpt-5.6-sol", 4, 20, 0.4}, {"gpt-5.6-luna", 0.2, 1.2, 0.02},
	}
	prices := make([]ModelPrice, 0, len(rows))
	for _, row := range rows {
		prices = append(prices, modelPriceEntry(row.model, codexPriceSource, usagePriceDate, codexRates(row.input, row.output, row.read),
			&LongContext{272_000, codexRates(row.input*2, row.output*1.5, row.read*2)}))
	}
	return prices
}()

var geminiUsagePrices = func() []ModelPrice {
	original := modelPriceEntry("gemini-3.8-flash", geminiPriceSource, usagePriceDate, geminiRates(0.75, 3.75), nil)
	original.ValidUntil = "2026-12-31"
	updated := modelPriceEntry(original.Model, geminiPriceSource, usagePriceDate, geminiRates(1.5, 7.5), nil)
	updated.ValidFrom = "2027-01-01"
	return []ModelPrice{
		original, updated,
		modelPriceEntry("gemini-2.5-pro", geminiPriceSource, "2026-10-29", geminiRates(1.25, 10), &LongContext{200_000, geminiRates(2.5, 15)}),
		modelPriceEntry("gemini-3.1-pro-preview", geminiPriceSource, "2026-10-29", geminiRates(2, 12), &LongContext{200_000, geminiRates(4, 18)}),
		modelPriceEntry("gemini-3.1-pro-preview-customtools", geminiPriceSource, "2026-10-29", geminiRates(2, 12), &LongContext{200_000, geminiRates(4, 18)}),
	}
}()

var cursorUsagePrices = slices.Concat(claudeUsagePrices, codexUsagePrices, geminiUsagePrices)

// ModelPrices returns the read-only catalog for the given Agent.
func ModelPrices(agent string) []ModelPrice {
	switch agent {
	case "claude":
		return claudeUsagePrices
	case "codex":
		return codexUsagePrices
	case "gemini":
		return geminiUsagePrices
	case "cursor":
		return cursorUsagePrices
	default:
		return nil
	}
}

// FindModelPrice finds the price in effect at the given Unix millisecond timestamp.
func FindModelPrice(prices []ModelPrice, model string, at int64) *ModelPrice {
	name := usageSnapshotSuffix.ReplaceAllString(model, "")
	date := time.UnixMilli(at).UTC().Format("2006-01-02")
	for _, price := range prices {
		if price.Model == name && price.ValidFrom <= date && (price.ValidUntil == "" || date <= price.ValidUntil) {
			return &price
		}
	}
	return nil
}

// RatesAt selects the rates for a request with the given input token count.
func (price ModelPrice) RatesAt(input int64) ModelRate {
	if price.LongContext != nil && input > price.LongContext.Above {
		return price.LongContext.Rates
	}
	return price.Rates
}

// ModelTokenCost estimates USD cost when the counts identify the applicable rates.
func ModelTokenCost(usage store.UsageModelTokens, price ModelPrice, contextTokens int64) *float64 {
	if usage.CacheRead == nil || usage.CacheWrite == nil {
		return nil
	}
	read, write, hour := *usage.CacheRead, *usage.CacheWrite, Counted(usage.CacheWrite1h)
	if hour > write || read+write > usage.Input {
		return nil
	}
	rates := price.RatesAt(contextTokens)
	if tier := price.LongContext; tier != nil {
		if len(usage.RequestInputs) == 0 && contextTokens <= tier.Above && contextTokens+usage.Input > tier.Above {
			return nil
		}
		if len(usage.RequestInputs) > 0 {
			long := contextTokens+usage.RequestInputs[0] > tier.Above
			for _, length := range usage.RequestInputs[1:] {
				if (contextTokens+length > tier.Above) != long {
					return nil
				}
			}
			rates = price.RatesAt(contextTokens + usage.RequestInputs[0])
		}
	}
	if usage.CacheWrite1h == nil && rates.CacheWrite1h != rates.CacheWrite {
		return nil
	}
	cost := (float64(usage.Input-read-write)*rates.Input + float64(usage.Output)*rates.Output +
		float64(read)*rates.CacheRead + float64(write-hour)*rates.CacheWrite + float64(hour)*rates.CacheWrite1h) / 1_000_000
	return &cost
}

// ApplyPrice records a reported cost or estimates it from the model's catalog.
func ApplyPrice(event *store.UsageEvent) {
	if event.CostUSD != nil {
		if event.CostKind == nil {
			event.CostKind = new("reported")
		}
		return
	}
	if event.Model == nil {
		return
	}
	price := FindModelPrice(ModelPrices(event.Agent), *event.Model, event.At)
	if price != nil {
		if cost := ModelTokenCost(event.UsageModelTokens, *price, 0); cost != nil {
			event.CostUSD, event.CostKind = cost, new("estimated")
		}
	}
}
