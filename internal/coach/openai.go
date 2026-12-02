package coach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"
)

// DefaultModel is the model asked when none is configured: the cheapest
// in its family, which is plenty for summarising one small table.
const DefaultModel = "gpt-6-luna"

// ErrRefused means the model declined the request. Retrying the same input
// will not change that, so the caller should not retry.
var ErrRefused = errors.New("model refused the request")

// Price is USD per million tokens. It is configuration, not code: prices
// change, and a wrong hard-coded price is worse than a cost marked unknown.
type Price struct {
	InputPerM  float64
	OutputPerM float64
}

// OpenAI is a Coach backed by the OpenAI Chat Completions API.
type OpenAI struct {
	client openai.Client
	model  string
	price  Price
}

// NewOpenAI returns a Coach that asks model through client; an empty model
// means DefaultModel. A zero price means the cost of each call is logged
// as unknown.
func NewOpenAI(client openai.Client, model string, price Price) *OpenAI {
	if model == "" {
		model = DefaultModel
	}
	return &OpenAI{client: client, model: model, price: price}
}

// Summarize implements Coach. It makes one request whose answer is held to
// Schema(in) by strict structured output, then decodes it into a Summary.
// Validation is left to the caller, which applies it to every Coach alike.
func (c *OpenAI) Summarize(ctx context.Context, in Input) (Result, error) {
	start := time.Now()
	resp, err := c.client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model: c.model,
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage(SystemPrompt()),
			openai.UserMessage(UserPrompt(in)),
		},
		ResponseFormat: openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{
				JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
					Name:   "coaching_summary",
					Schema: Schema(in),
					Strict: openai.Bool(true),
				},
			},
		},
		// Reasoning models spend completion tokens on reasoning too; leave
		// room so the JSON itself is not cut off.
		MaxCompletionTokens: openai.Int(16000),
	})
	if err != nil {
		return Result{}, fmt.Errorf("openai: %w", err)
	}

	known := c.price != Price{}
	res := Result{
		Model:         resp.Model, // the exact snapshot that answered
		PromptVersion: PromptVersion,
		Usage: Usage{
			InputTokens:  resp.Usage.PromptTokens,
			OutputTokens: resp.Usage.CompletionTokens,
			CostUSD: (float64(resp.Usage.PromptTokens)*c.price.InputPerM +
				float64(resp.Usage.CompletionTokens)*c.price.OutputPerM) / 1e6,
			PriceKnown: known,
			Latency:    time.Since(start),
		},
	}

	if len(resp.Choices) == 0 {
		return res, fmt.Errorf("%w: no choices in the response", ErrInvalid)
	}
	choice := resp.Choices[0]
	switch {
	case choice.Message.Refusal != "":
		return res, fmt.Errorf("%w: %s", ErrRefused, choice.Message.Refusal)
	case choice.FinishReason == "content_filter":
		return res, fmt.Errorf("%w: content filter", ErrRefused)
	case choice.FinishReason != "stop":
		// "length" and the rest: the JSON is probably cut off.
		return res, fmt.Errorf("%w: finished with %q", ErrInvalid, choice.FinishReason)
	}

	dec := json.NewDecoder(bytes.NewReader([]byte(choice.Message.Content)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res.Summary); err != nil {
		return res, fmt.Errorf("%w: decode: %w", ErrInvalid, err)
	}
	return res, nil
}

// PriceFromEnv reads a Price from COACH_PRICE_IN and COACH_PRICE_OUT, in USD
// per million tokens. Unset variables leave that side zero.
func PriceFromEnv(getenv func(string) string) (Price, error) {
	var price Price
	for _, v := range []struct {
		env string
		dst *float64
	}{{"COACH_PRICE_IN", &price.InputPerM}, {"COACH_PRICE_OUT", &price.OutputPerM}} {
		s := getenv(v.env)
		if s == "" {
			continue
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || f < 0 || math.IsInf(f, 0) || math.IsNaN(f) {
			return Price{}, fmt.Errorf("%s: want a non-negative number, got %q", v.env, s)
		}
		*v.dst = f
	}
	return price, nil
}
