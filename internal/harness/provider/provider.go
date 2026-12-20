// Package provider turns a routine's provider/model id into a model the loop
// can call. It is the only package that knows one provider from another:
// where the API key comes from, how effort is expressed, whether prompt
// caching must be asked for, and whether the provider reports cost.
package provider

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"charm.land/fantasy/providers/openrouter"

	"github.com/steadyspacecorp/openroutines/internal/harness/contract"
)

type Model struct {
	fantasy.LanguageModel
	// Options are sent with every call.
	Options fantasy.ProviderOptions
	// MaxOutputTokens is nil where the provider's own default is right.
	MaxOutputTokens *int64
	// CacheMarker, when set, is attached to the messages the loop wants cached;
	// nil where the provider caches without being asked.
	CacheMarker fantasy.ProviderOptions

	cost func(fantasy.ProviderMetadata) float64
}

// Cost is what the provider reported charging for one response, or zero.
func (m *Model) Cost(metadata fantasy.ProviderMetadata) float64 {
	if m.cost == nil {
		return 0
	}
	return m.cost(metadata)
}

// The Anthropic API requires a ceiling and the library's default of 4096
// truncates ordinary tool-heavy turns.
const anthropicMaxOutputTokens = 32_000

// KeyVariable names the environment variable holding a provider's API key.
func KeyVariable(providerName string) string {
	return strings.ToUpper(strings.ReplaceAll(providerName, "-", "_")) + "_API_KEY"
}

func Open(ctx context.Context, spec contract.Spec, getenv func(string) string) (*Model, error) {
	providerName, modelID, ok := strings.Cut(spec.Model, "/")
	if !ok || providerName == "" || modelID == "" {
		return nil, fmt.Errorf("model %q must be provider/model", spec.Model)
	}
	key := getenv(KeyVariable(providerName))

	var backend fantasy.Provider
	var err error
	model := &Model{}
	switch {
	case providerName == anthropic.Name:
		opts := []anthropic.Option{anthropic.WithAPIKey(key)}
		if spec.BaseURL != "" {
			opts = append(opts, anthropic.WithBaseURL(spec.BaseURL))
		}
		backend, err = anthropic.New(opts...)
		model.MaxOutputTokens = new(int64(anthropicMaxOutputTokens))
		model.CacheMarker = ephemeralCache()
		if spec.Effort != "" {
			model.Options = anthropic.NewProviderOptions(&anthropic.ProviderOptions{
				Effort: new(anthropic.Effort(spec.Effort)),
			})
		}
	case providerName == openai.Name:
		opts := []openai.Option{openai.WithAPIKey(key), openai.WithUseResponsesAPI()}
		if spec.BaseURL != "" {
			opts = append(opts, openai.WithBaseURL(spec.BaseURL))
		}
		backend, err = openai.New(opts...)
		model.Options = openaiEffort(modelID, spec.Effort)
	case providerName == openrouter.Name:
		backend, err = openrouter.New(openrouter.WithAPIKey(key))
		options := &openrouter.ProviderOptions{IncludeUsage: new(true)}
		if spec.Effort != "" {
			options.Reasoning = &openrouter.ReasoningOptions{
				Effort: new(openrouter.ReasoningEffort(spec.Effort)),
			}
		}
		model.Options = openrouter.NewProviderOptions(options)
		model.cost = openrouterCost
		if strings.HasPrefix(modelID, anthropic.Name+"/") {
			model.CacheMarker = ephemeralCache()
		}
	case spec.BaseURL != "":
		backend, err = openaicompat.New(
			openaicompat.WithName(providerName),
			openaicompat.WithBaseURL(spec.BaseURL),
			openaicompat.WithAPIKey(key),
		)
		if spec.Effort != "" {
			model.Options = openaicompat.NewProviderOptions(&openaicompat.ProviderOptions{
				ReasoningEffort: new(openai.ReasoningEffort(spec.Effort)),
			})
		}
	default:
		return nil, &UnknownProviderError{Provider: providerName}
	}
	if err != nil {
		return nil, fmt.Errorf("provider %s: %w", providerName, err)
	}
	if model.LanguageModel, err = backend.LanguageModel(ctx, modelID); err != nil {
		return nil, fmt.Errorf("model %s: %w", spec.Model, err)
	}
	return model, nil
}

type UnknownProviderError struct{ Provider string }

func (e *UnknownProviderError) Error() string {
	return fmt.Sprintf("provider %q is not built in (anthropic, openai, openrouter) and has no base_url configured for an OpenAI-compatible endpoint", e.Provider)
}

// OpenAI's two APIs take effort under different option types, and the library
// routes a model to one or the other by its id.
func openaiEffort(modelID, effort string) fantasy.ProviderOptions {
	if effort == "" {
		return nil
	}
	level := new(openai.ReasoningEffort(effort))
	if openai.IsResponsesModel(modelID) {
		return openai.NewResponsesProviderOptions(&openai.ResponsesProviderOptions{ReasoningEffort: level})
	}
	return openai.NewProviderOptions(&openai.ProviderOptions{ReasoningEffort: level})
}

func ephemeralCache() fantasy.ProviderOptions {
	return anthropic.NewProviderCacheControlOptions(&anthropic.ProviderCacheControlOptions{
		CacheControl: anthropic.CacheControl{Type: "ephemeral"},
	})
}

func openrouterCost(metadata fantasy.ProviderMetadata) float64 {
	if reported, ok := metadata[openrouter.Name].(*openrouter.ProviderMetadata); ok {
		return reported.Usage.Cost
	}
	return 0
}

// Classify sorts a failed run by what an operator would do about it.
func Classify(err error) contract.Failure {
	failure := contract.Failure{Kind: contract.FailureProvider, Message: err.Error()}
	if _, ok := errors.AsType[*UnknownProviderError](err); ok {
		failure.Kind = contract.FailureModelNotFound
		return failure
	}
	providerErr, ok := errors.AsType[*fantasy.ProviderError](err)
	if !ok {
		return failure
	}
	switch {
	case providerErr.AuthError || providerErr.StatusCode == 401 || providerErr.StatusCode == 403:
		failure.Kind = contract.FailureAuth
	case providerErr.StatusCode == 404:
		failure.Kind = contract.FailureModelNotFound
	}
	return failure
}
