package coach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// DefaultModel is the model the coach asks first.
const DefaultModel = "claude-opus-5-5"

// ErrRefused means the model declined the request. Retrying the same input
// will not change that, so the caller should not retry.
var ErrRefused = errors.New("model refused the request")

// price is USD per million tokens. Thinking tokens are billed as output.
type price struct{ in, out float64 }

// prices covers the default model and the ones a server-side fallback may
// route to. An unknown model costs 0 and is reported by PriceKnown.
var prices = map[string]price{
	"claude-opus-5-5":   {4, 20},
	"claude-opus-5":     {5, 25},
	"claude-opus-4-8":   {5, 25},
	"claude-sonnet-5-5": {2, 10},
	"claude-sonnet-5":   {2, 10},
	"claude-haiku-5-5":  {0.10, 0.50},
}

// PriceKnown reports whether the cost of a model's calls can be computed.
func PriceKnown(model string) bool {
	_, ok := prices[model]
	return ok
}

// Claude is a Coach backed by the Claude API.
type Claude struct {
	client anthropic.Client
	model  string
}

// NewClaude returns a Coach that uses client. An empty model means
// DefaultModel.
func NewClaude(client anthropic.Client, model string) *Claude {
	if model == "" {
		model = DefaultModel
	}
	return &Claude{client: client, model: model}
}

// Summarize implements Coach. It makes one request: the answer is
// constrained to Schema(in) and decoded into a Summary. Validation is left
// to the caller, which applies it to every Coach alike.
func (c *Claude) Summarize(ctx context.Context, in Input) (Result, error) {
	start := time.Now()
	resp, err := c.client.Beta.Messages.New(ctx, anthropic.BetaMessageNewParams{
		Model:     c.model,
		MaxTokens: 16000,
		System:    []anthropic.BetaTextBlockParam{{Text: SystemPrompt()}},
		Messages: []anthropic.BetaMessageParam{
			anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(UserPrompt(in))),
		},
		OutputConfig: anthropic.BetaOutputConfigParam{
			// A short summary of a small table; medium is this model's
			// default, set explicitly so a change is a visible decision.
			Effort: anthropic.BetaOutputConfigEffortMedium,
			Format: anthropic.BetaJSONOutputFormatParam{Schema: Schema(in)},
		},
		// If a safety classifier declines the request, the API answers with
		// a fallback model in the same call. resp.Model says which one did.
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	})
	if err != nil {
		return Result{}, fmt.Errorf("claude: %w", err)
	}

	model := resp.Model
	p := prices[model]
	res := Result{
		Model:         model,
		PromptVersion: PromptVersion,
		Usage: Usage{
			InputTokens:  resp.Usage.InputTokens,
			OutputTokens: resp.Usage.OutputTokens,
			CostUSD: (float64(resp.Usage.InputTokens)*p.in +
				float64(resp.Usage.OutputTokens)*p.out) / 1e6,
			Latency: time.Since(start),
		},
	}

	switch resp.StopReason {
	case anthropic.BetaStopReasonEndTurn:
	case anthropic.BetaStopReasonRefusal:
		return res, fmt.Errorf("%w (%s)", ErrRefused, resp.StopDetails.Category)
	default:
		// max_tokens and the rest: the JSON is probably cut off.
		return res, fmt.Errorf("%w: stopped with %q", ErrInvalid, resp.StopReason)
	}

	var text strings.Builder
	for _, block := range resp.Content {
		if b, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(b.Text)
		}
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(text.String())))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&res.Summary); err != nil {
		return res, fmt.Errorf("%w: decode: %w", ErrInvalid, err)
	}
	return res, nil
}
