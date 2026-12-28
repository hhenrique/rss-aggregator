package summary

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

type claude struct {
	client anthropic.Client
	model  string
}

func newAnthropic(key, model string, opts ...option.RequestOption) *claude {
	return &claude{anthropic.NewClient(append([]option.RequestOption{option.WithAPIKey(key)}, opts...)...), model}
}

func (c *claude) Name() string { return c.model }

func (c *claude) Complete(ctx context.Context, instructions, text string) (string, error) {
	params := anthropic.BetaMessageNewParams{
		Model:        c.model,
		MaxTokens:    maxOutput,
		System:       []anthropic.BetaTextBlockParam{{Text: instructions}},
		Messages:     []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(text))},
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffortLow},
	}
	// News is full of topics that safety checks can stumble over. Have another
	// model answer then, where that is supported.
	if !strings.Contains(c.model, "haiku") {
		params.Betas = []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01}
		params.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
	}
	res, err := c.client.Beta.Messages.New(ctx, params)
	if err != nil {
		status := 0
		if e, ok := errors.AsType[*anthropic.Error](err); ok {
			status = e.StatusCode
		}
		return "", apiError("Anthropic", status, err)
	}
	switch res.StopReason {
	case anthropic.BetaStopReasonEndTurn:
	case anthropic.BetaStopReasonRefusal:
		return "", &Error{Message: "Claude declined to summarize this story."}
	default:
		return "", &Error{"Claude did not finish the summary. Try again.", fmt.Errorf("stop reason %q", res.StopReason)}
	}
	var b strings.Builder
	for _, block := range res.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String(), nil
}
