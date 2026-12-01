package channels

import "context"

func PlatformFactories() map[string]Factory {
	feishu := func(ctx context.Context, channel Channel, emit Emit) Connector {
		return newFeishu(ctx, channel, emit, platformOptions{})
	}
	return map[string]Factory{
		"slack": func(ctx context.Context, channel Channel, emit Emit) Connector {
			return newSlack(ctx, channel, emit, platformOptions{})
		},
		"feishu": feishu,
		"lark":   feishu,
		"dingtalk": func(ctx context.Context, channel Channel, emit Emit) Connector {
			return newDingtalk(ctx, channel, emit, platformOptions{})
		},
	}
}
