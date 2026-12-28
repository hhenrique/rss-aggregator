package summary

import (
	"context"
	"errors"
	"fmt"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
)

// maxOutput is generous, as it includes the model's reasoning.
const maxOutput = 16000

type openAI struct {
	client openai.Client
	model  string
}

func newOpenAI(key, model string, opts ...option.RequestOption) *openAI {
	return &openAI{openai.NewClient(append([]option.RequestOption{option.WithAPIKey(key)}, opts...)...), model}
}

func (o *openAI) Name() string { return o.model }

func (o *openAI) Complete(ctx context.Context, instructions, text string) (string, error) {
	res, err := o.client.Responses.New(ctx, responses.ResponseNewParams{
		Model:           o.model,
		Instructions:    openai.String(instructions),
		Input:           responses.ResponseNewParamsInputUnion{OfString: openai.String(text)},
		MaxOutputTokens: openai.Int(maxOutput),
		Store:           openai.Bool(false),
	})
	if err != nil {
		status := 0
		if e, ok := errors.AsType[*openai.Error](err); ok {
			status = e.StatusCode
		}
		return "", apiError("OpenAI", status, err)
	}
	if res.Status != responses.ResponseStatusCompleted {
		return "", &Error{"OpenAI did not finish the summary. Try again.",
			fmt.Errorf("status %s, reason %q, error %q", res.Status, res.IncompleteDetails.Reason, res.Error.Message)}
	}
	return res.OutputText(), nil
}
